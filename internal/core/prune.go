package core

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/scans"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/registry"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Pruning a server's disk (ADR 0035, amendment 2): all of what nothing
// needs, or one target at a time (apitypes.PruneTarget). The safe targets
// run by themselves once a disk passes [retention] prune_disk_percent
// (maybePrune) and after archives (pruneArchived); the others only when
// someone asks, since each costs something later.

// PruneServer frees a server's disk now: the given targets, or without
// any the safe ones. Running apps, the rollback images the registry
// doesn't have and volumes are never touched. It runs to the end even if
// the caller goes away. A prune that partly failed answers with what it
// freed and the error in the result. Refused while the server is being
// pruned. Operators only.
func (c *Core) PruneServer(ctx context.Context, a Actor, name string, targets []apitypes.PruneTarget) (apitypes.ServerPruneResult, error) {
	if err := a.requirePlatform(ServersManage, "managing servers"); err != nil {
		return apitypes.ServerPruneResult{}, err
	}
	for _, t := range targets {
		if !slices.Contains(apitypes.PruneTargets, t) {
			return apitypes.ServerPruneResult{}, invalid("there is no prune target %q; pick from %s", t, joinTargets(apitypes.PruneTargets))
		}
	}
	srv, err := c.loadServer(ctx, name)
	if err != nil {
		return apitypes.ServerPruneResult{}, err
	}
	if !c.claimPrune(srv.ID) {
		return apitypes.ServerPruneResult{}, conflict("server %s is being pruned already; wait for it to finish", srv.Name)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), pruneTimeout)
	defer cancel()
	var out apitypes.ServerPruneResult
	func() {
		done := false
		defer func() { c.releasePrune(srv.ID, done) }()
		out, err = c.pruneServer(ctx, srv, targets)

		done = err == nil
	}()

	c.refreshDisk(srv)
	if err != nil && freedBytes(out) == 0 && out.ImagesRemoved == 0 {
		return apitypes.ServerPruneResult{}, err
	}
	parts := make([]string, 0, len(out.Freed))
	for _, f := range out.Freed {
		parts = append(parts, fmt.Sprintf("%s %s", f.Target, humanBytes(f.Bytes)))
	}
	summary := fmt.Sprintf("pruned server %s: %s", srv.Name, strings.Join(parts, ", "))
	if err != nil {
		out.Error = err.Error()
		summary += fmt.Sprintf("; %v", err)
	}
	c.audit(ctx, a.platform(), "server.prune", nil, nil, "server "+srv.Name, summary)
	return out, nil
}

func (c *Core) claimPrune(serverID int64) bool {
	r := c.retention
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.pruning[serverID] {
		return false
	}
	r.pruning[serverID] = true
	return true
}

func (c *Core) releasePrune(serverID int64, done bool) {
	r := c.retention
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pruning[serverID] = false
	if done {
		r.pruned[serverID] = time.Now()
	}
}

func joinTargets(ts []apitypes.PruneTarget) string {
	s := make([]string, len(ts))
	for i, t := range ts {
		s[i] = string(t)
	}
	return strings.Join(s, ", ")
}

func freedBytes(r apitypes.ServerPruneResult) int64 {
	var n int64
	for _, f := range r.Freed {
		n += f.Bytes
	}
	return n
}

func pruneTargets(srv store.Server, asked []apitypes.PruneTarget) []apitypes.PruneTarget {
	want := func(t apitypes.PruneTarget) bool {
		if len(asked) == 0 {
			return t.Safe()
		}
		return slices.Contains(asked, t)
	}
	wider := func(t apitypes.PruneTarget) bool {
		return t == apitypes.PruneCache && want(apitypes.PruneAllCache) || t == apitypes.PruneScanner && want(apitypes.PruneScanDB)
	}

	unused := func(t apitypes.PruneTarget) bool {
		switch t {
		case apitypes.PruneCache, apitypes.PruneAllCache:
			return !srv.Builder
		case apitypes.PruneScanner, apitypes.PruneScanDB:
			return !scans.Any(srv)
		default:
			return false
		}
	}
	var out []apitypes.PruneTarget
	for _, t := range apitypes.PruneTargets {
		switch {
		case unused(t) && (t == apitypes.PruneAllCache || t == apitypes.PruneScanDB):
		case unused(t) && wider(t):
			out = append(out, t)
		case !want(t):
		case wider(t):
		default:
			out = append(out, t)
		}
	}
	return out
}

func (c *Core) pruneServer(ctx context.Context, srv store.Server, asked []apitypes.PruneTarget) (apitypes.ServerPruneResult, error) {
	out := apitypes.ServerPruneResult{Server: srv.Name, Freed: []apitypes.PruneFreed{}}
	rt := c.connected(srv.ID)
	if rt == nil {
		return out, errf(apitypes.CodeServerOffline, "server %s is offline; prune it once it is back", srv.Name)
	}
	targets := pruneTargets(srv, asked)
	started := time.Now()
	var req node.PruneImagesRequest
	if slices.ContainsFunc(targets, func(t apitypes.PruneTarget) bool { return t == apitypes.PruneImages || t == apitypes.PruneRollbacks }) {
		var err error
		if req, err = c.imagePrune(ctx, srv); err != nil {
			return out, err
		}
	}
	var errs []error
	for _, t := range targets {
		var res node.PruneResult
		var err error
		switch t {
		case apitypes.PruneImages:
			r := req
			r.Rollbacks, r.Tool = nil, ""
			if res, err = rt.PruneImages(ctx, r); err != nil {
				break
			}
			err = c.forgetLeftImages(ctx, srv.ID, rt, started)
		case apitypes.PruneRollbacks:
			if len(req.Rollbacks) == 0 {
				break
			}
			r := req
			r.OnlyRollbacks, r.Tool = true, ""
			res, err = rt.PruneImages(ctx, r)
		case apitypes.PruneCache:
			keep := c.buildCacheKeep()
			if !srv.Builder {
				keep = 0
			}
			res, err = rt.PruneBuildCache(ctx, keep)
		case apitypes.PruneAllCache:
			res, err = rt.PruneBuildCache(ctx, 0)
		case apitypes.PruneScanner, apitypes.PruneScanDB:
			res, err = c.scans.Prune(ctx, srv, rt, t == apitypes.PruneScanDB || !scans.Any(srv))
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("prune %s: %w", t, c.nodeErr(srv.ID, err)))
		}
		out.Freed = append(out.Freed, apitypes.PruneFreed{Target: t, Removed: res.Removed, Bytes: res.ReclaimedBytes})
		switch t {
		case apitypes.PruneImages, apitypes.PruneRollbacks:
			out.ImagesRemoved += res.Removed
			out.ImageBytes += res.ReclaimedBytes
		case apitypes.PruneCache, apitypes.PruneAllCache:
			out.CacheBytes += res.ReclaimedBytes
		default:
		}
	}
	return out, errors.Join(errs...)
}

func (c *Core) imagePrune(ctx context.Context, srv store.Server) (node.PruneImagesRequest, error) {
	rows, err := c.store.ListServerReleaseImages(ctx, srv.ID)
	if err != nil {
		return node.PruneImagesRequest{}, fmt.Errorf("list release images: %w", err)
	}
	req := node.PruneImagesRequest{Pinned: c.pinnedImages(srv), Protect: c.cfg.Retention.KeepImages, Tool: c.cfg.Backup.ResticImage}
	if c.reg != nil {
		req.Repos = []string{c.reg.Host() + "/" + buildTagPrefix}
	}
	bySvc := map[int64][]store.ListServerReleaseImagesRow{}
	for _, r := range rows {
		bySvc[r.ServiceID] = append(bySvc[r.ServiceID], r)
	}
	keepN := int64(c.keepReleases())
	keep, hard, candidates, all := map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, rels := range bySvc {
		for _, r := range rels {
			all[r.ImageID] = true
		}
		if rels[0].Archived != 0 {
			continue
		}

		slices.SortFunc(rels, func(a, b store.ListServerReleaseImagesRow) int { return int(b.Number - a.Number) })
		var active int64 = -1
		for _, r := range rels {
			if apitypes.ReleaseStatus(r.Status) == apitypes.ReleaseActive {
				active = r.Number
				break
			}
		}
		before := false
		for _, r := range rels {
			st := apitypes.ReleaseStatus(r.Status)
			inWindow := r.Number > rels[0].Number-keepN
			switch {
			case !st.Done() || st == apitypes.ReleaseActive:
				keep[r.ImageID], hard[r.ImageID] = true, true
			case !before && st == apitypes.ReleaseSuperseded && (active < 0 || r.Number < active):
				before = true
				keep[r.ImageID], hard[r.ImageID] = true, true
			case inWindow:
				keep[r.ImageID] = true
				if c.reg != nil && r.ImageDigest != "" {
					candidates[r.ImageID] = true
				} else {
					hard[r.ImageID] = true
				}
			}
		}
	}
	left, err := c.store.ListLeftImages(ctx, srv.ID)
	if err != nil {
		return node.PruneImagesRequest{}, fmt.Errorf("list images left by deleted and moved environments: %w", err)
	}
	for _, id := range left {
		all[id] = true
	}
	arriving, err := c.store.ListArrivingImages(ctx, srv.ID)
	if err != nil {
		return node.PruneImagesRequest{}, fmt.Errorf("list images of environments moving here: %w", err)
	}
	for _, id := range arriving {
		keep[id], hard[id] = true, true
	}
	for id := range all {
		if !keep[id] {
			req.Unneeded = append(req.Unneeded, id)
		}
	}
	for id := range keep {
		req.Keep = append(req.Keep, id)
	}
	for id := range candidates {
		if !hard[id] {
			req.Rollbacks = append(req.Rollbacks, id)
		}
	}
	slices.Sort(req.Keep)
	slices.Sort(req.Unneeded)
	slices.Sort(req.Rollbacks)
	return req, nil
}

func (d deletion) leaveImages(ctx context.Context, q *store.Queries) error {
	for _, e := range d.envs {
		if err := q.LeaveEnvironmentImages(ctx, e.ID); err != nil {
			return err
		}
	}
	return nil
}

func (c *Core) forgetLeftImages(ctx context.Context, serverID int64, rt node.Runtime, before time.Time) error {
	ids, err := c.store.ListLeftImages(ctx, serverID)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if there, err := rt.HasImage(ctx, id); err != nil {
			return err
		} else if there {
			continue
		}
		if err := c.store.ForgetLeftImage(ctx, store.ForgetLeftImageParams{ServerID: serverID, ImageID: id, Before: before.Unix()}); err != nil {
			return err
		}
	}
	return nil
}

func switchServer(ctx context.Context, q *store.Queries, envID, to int64) error {
	if err := q.LeaveEnvironmentImages(ctx, envID); err != nil {
		return err
	}
	return q.SetEnvironmentServer(ctx, store.SetEnvironmentServerParams{ServerID: to, ID: envID})
}

func (c *Core) pinnedImages(srv store.Server) []string {
	pins := []string{c.cfg.Scan.SyftImage, c.cfg.Scan.GrypeImage, c.cfg.Backup.ResticImage, c.cfg.Backup.RcloneImage, registry.Image, node.AnalyticsBaseImage}
	if srv.ID == c.localID {
		pins = append(pins, c.cfg.BuildKit.Image, c.cfg.Ingress.CloudflaredImage)
	}
	return slices.DeleteFunc(pins, func(p string) bool { return p == "" })
}

func (c *Core) pruneArchived(servers []int64, stopped *sync.WaitGroup) {
	if len(servers) == 0 {
		return
	}
	c.wg.Add(1)
	c.goCaught("pruning archived services' images", func() {
		defer c.wg.Done()
		if stopped != nil {
			stopped.Wait()
		}
		for _, id := range slices.Compact(slices.Sorted(slices.Values(servers))) {

			c.safely("pruning an archived service's server", func() { c.pruneArchivedOn(id) })
		}
	})
}

func (c *Core) pruneArchivedOn(id int64) {
	srv, err := c.store.GetServer(c.ctx, id)
	if err != nil || !c.claimPrune(id) {
		return
	}
	defer c.releasePrune(id, false)
	res, err := c.pruneServer(c.ctx, srv, []apitypes.PruneTarget{apitypes.PruneImages})
	if err != nil {
		c.log.Warn("prune archived services' images", "server", srv.Name, "err", err)
	} else if res.ImagesRemoved > 0 {
		c.log.Info("pruned archived services' images", "server", srv.Name, "images", res.ImagesRemoved, "bytes", res.ImageBytes)
	}
}
