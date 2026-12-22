package core

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/dbtemplates"
	"github.com/NordTempo/tempoDock/internal/core/volumelocks"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Preview seeds (ADR 0056): a service whose service_previews.data is
// snapshot (ADR 0092; seed in ADR 0077) has its volumes filled from its
// base service's latest ready snapshot (ADR 0047) before its first
// deploy: the snapshot is copied into the preview's own new volumes, the
// base's are never mounted. preview_data.go runs it, with the other
// kinds of data; without a snapshot the service starts empty.

func (c *Core) previewSeeds(ctx context.Context, base envScope, names []string) (string, []string, error) {
	out := make([]string, 0, len(names))
	if len(names) > 0 {
		svcs, err := c.store.ListServices(ctx, base.env.ID)
		if err != nil {
			return "", nil, err
		}
		vols, err := c.store.ListEnvironmentVolumes(ctx, base.env.ID)
		if err != nil {
			return "", nil, err
		}
		for _, name := range names {
			name = strings.TrimSpace(name)
			i := slices.IndexFunc(svcs, func(s store.Service) bool { return s.Name == name && s.ArchivedAt == nil })
			if i < 0 {
				return "", nil, invalid("%s has no service %q to seed previews from; name a service with a volume, e.g. db", base, name)
			}
			if !slices.ContainsFunc(vols, func(v store.Volume) bool { return v.ServiceID == svcs[i].ID && !v.Pending }) {
				return "", nil, invalid("%s has no volume, so there is nothing to seed previews with; seed a database or another service with a volume", svcScope{base, svcs[i]})
			}
			out = append(out, name)
		}
	}
	slices.Sort(out)
	out = slices.Compact(out)
	list, err := json.Marshal(out)
	return string(list), out, err
}

func seedLiterals(svcs []store.Service, seeds []string) func(apitypes.VariableRef) bool {
	keys := map[apitypes.VariableRef]bool{}
	for _, s := range svcs {
		t, ok := dbtemplates.Of(s)
		if !ok || s.ArchivedAt != nil || !slices.Contains(seeds, s.Name) {
			continue
		}
		for k, v := range t.Vars(s.Name, "") {
			if !strings.Contains(v, "${{") {
				keys[apitypes.VariableRef{Service: s.Name, Key: k}] = true
			}
		}
	}
	return func(v apitypes.VariableRef) bool { return keys[v] }
}

func snapshotSeeds(setup previewSetup, fork bool) []string {
	var out []string
	for name, set := range setup.data {
		if set.mode == apitypes.PreviewDataSnapshot && (!fork || set.forks) {
			out = append(out, name)
		}
	}
	return out
}

func (c *Core) fillPreviewSeed(ctx context.Context, from svcScope, dst envScope) (string, error) {
	snap, err := c.store.GetLatestReadySnapshot(ctx, store.GetLatestReadySnapshotParams{ServiceID: from.svc.ID, ServerID: dst.env.ServerID})
	if store.IsNotFound(err) {
		return "", notFound("%s has no snapshot on this preview's server; take one (`dock volume snapshot`) and the next preview is seeded from it", from)
	}
	if err != nil {
		return "", err
	}
	svc, err := c.store.GetServiceByName(ctx, store.GetServiceByNameParams{EnvironmentID: dst.env.ID, Name: from.svc.Name})
	if err != nil {
		return "", err
	}
	to := svcScope{dst, svc}

	vols, err := c.store.ListVolumes(ctx, svc.ID)
	if err != nil {
		return "", err
	}
	mounts, err := snapshotMounts(snap, vols, to.String())
	if err != nil {
		return "", err
	}
	rt, err := c.runtimeFor(dst.env.ServerID)
	if err != nil {
		return "", err
	}

	if !c.claims.Within(ctx, from.svc.ID, snapshotBeforeWait) {
		return "", conflict("a backup, snapshot or restore of %s ran past %s; the next preview is seeded", from, snapshotBeforeWait)
	}
	defer c.claims.Release(from.svc.ID)

	if err := c.volumes.LockForRestore(ctx, to.public(), volumelocks.Restore{What: fmt.Sprintf("the seed from snapshot %d", snap.ID), Watch: "`dock env previews`"}); err != nil {
		return "", err
	}
	defer c.volumes.Unlock(to.svc.ID)
	for _, m := range mounts {
		if err := rt.EnsureVolume(ctx, m.Volume, c.labels(to, 0)); err != nil {
			return "", fmt.Errorf("create volume: %w", c.nodeErr(dst.env.ServerID, err))
		}
	}
	if err := c.copySnapshot(ctx, to, snap, mounts); err != nil {
		return "", fmt.Errorf("copy snapshot %d: %w", snap.ID, err)
	}
	return fmt.Sprintf("%s seeded from snapshot %d of %s", from.svc.Name, snap.ID, from), nil
}
