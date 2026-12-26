package core

import (
	"context"
	"errors"
	"fmt"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/backupcheck"
	"github.com/NordTempo/tempoDock/internal/core/drill"
	"github.com/NordTempo/tempoDock/internal/core/scope"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

// RunBackupDrill starts a restore drill of a template database now
// (operators) and answers with its running row; it finishes in the
// background. A drill by hand restores a snapshot of any size.
func (c *Core) RunBackupDrill(ctx context.Context, a Actor, ref ServiceRef) (apitypes.BackupCheck, error) {
	const action = "running a restore drill"
	if err := a.requirePlatform(BackupsManage, action); err != nil {
		return apitypes.BackupCheck{}, err
	}

	ss, err := c.loadService(ctx, a.OrgID, ref)
	if err != nil {
		return apitypes.BackupCheck{}, err
	}
	if err := a.checkLock(ss.envScope, action); err != nil {
		return apitypes.BackupCheck{}, err
	}
	if err := notArchived(ss.project); err != nil {
		return apitypes.BackupCheck{}, err
	}
	set, err := c.backupSettings(ctx)
	if err != nil {
		return apitypes.BackupCheck{}, err
	}
	run, err := c.drills.Start(ctx, ss.public())
	if err != nil {
		return apitypes.BackupCheck{}, err
	}
	c.audit(ctx, a, "backup.drill_start", &ss.project, &ss.env, ss.String(),
		fmt.Sprintf("started a restore drill of snapshot %s", short(run.Row.SnapshotID)))
	c.goCounted("running a restore drill", func() {
		defer c.backupSched.Kick()
		c.drills.Run(c.ctx, run, set)
	})
	return backupcheck.ToAPI(run.Row, "", ss.svc.Name), nil
}

// drillHost is core as the restore drills' drill.Host.
type drillHost struct{ c *Core }

var _ drill.Host = drillHost{}

func (h drillHost) Online(serverID int64) bool { return h.c.online(serverID) }

func (h drillHost) Service(ctx context.Context, id int64) (scope.Service, error) {
	ss, err := h.c.scopeOf(ctx, id)
	return ss.public(), err
}

// ref is what svc is called now: a drill takes long enough for a rename.
func (h drillHost) ref(ctx context.Context, svc scope.Service) (ServiceRef, error) {
	ss, err := h.c.scopeOf(ctx, svc.Svc.ID)
	return refOf(ss.public()), err
}

func (h drillHost) Restore(ctx context.Context, svc scope.Service, snapshot, name string) (int64, <-chan error, error) {
	ref, err := h.ref(ctx, svc)
	if err != nil {
		return 0, nil, err
	}
	res, ended, err := h.c.restoreBackup(ctx, System.InOrg(svc.Project.OrgID), ref, apitypes.RestoreBackupRequest{Snapshot: snapshot, As: name})
	return res.Restore.ID, ended, err
}

func (h drillHost) Schema(ctx context.Context, svc scope.Service) (apitypes.DataSchema, error) {
	ref, err := h.ref(ctx, svc)
	if err != nil {
		return apitypes.DataSchema{}, err
	}
	return h.c.DataSchema(ctx, System.InOrg(svc.Project.OrgID), ref, "")
}

func (h drillHost) SetUp(ctx context.Context, svc scope.Service) error {
	ref, err := h.ref(ctx, svc)
	if err == nil {
		_, err = h.c.SetupData(ctx, System.InOrg(svc.Project.OrgID), ref)
	}
	return err
}

func (h drillHost) Remove(ctx context.Context, svc scope.Service) error {
	return h.c.removeService(ctx, privateScope(svc))
}

func (h drillHost) Forget(serviceID int64) {
	h.c.statusMu.Lock()
	delete(h.c.status, serviceID)
	h.c.statusMu.Unlock()
	h.c.panel.Forget(serviceID)
}

func (h drillHost) Audit(ctx context.Context, action string, svc scope.Service, summary string) {
	h.c.audit(ctx, System, action, &svc.Project, &svc.Env, svc.String(), summary)
}

func refOf(s scope.Service) ServiceRef { return ServiceRef{s.Project.Name, s.Env.Name, s.Svc.Name} }

// removeService archives ds and takes its containers and volumes off its
// server for good. Its rows stay.
func (c *Core) removeService(ctx context.Context, ds svcScope) error {
	var done []archivedService
	err := c.store.Tx(ctx, func(q *store.Queries) error {
		as, ok, err := archiveTx(ctx, q, ds)
		if ok {
			done = append(done, as)
		}
		return err
	})
	if err != nil {
		return err
	}
	if len(done) > 0 {
		_, stopped := c.finishArchive(ctx, done)
		stopped.Wait()
	}
	rt := c.connected(ds.env.ServerID)
	if rt == nil {
		return conflict("the server of %s can't be reached, so its container and volume stay for now", ds)
	}
	ctrs, err := rt.List(ctx)
	if err != nil {
		return fmt.Errorf("list the containers of %s: %w", ds, c.nodeErr(ds.env.ServerID, err))
	}
	want := c.labels(ds, 0)
	var mine []node.Container
	for _, ct := range ctrs {
		if ct.Labels.Service == want.Service && ct.Labels.Project == want.Project && !c.foreign(ct.Labels) {
			mine = append(mine, ct)
		}
	}
	if err := c.removeContainers(ctx, ds.env.ServerID, mine, node.RemoveOptions{}); err != nil {
		return fmt.Errorf("remove the containers of %s: %w", ds, err)
	}
	vols, err := c.store.ListVolumes(ctx, ds.svc.ID)
	if err != nil {
		return err
	}
	for _, v := range vols {

		if err := rt.RemoveVolume(ctx, v.DockerName, want); err != nil && !errors.Is(err, node.ErrNotFound) {
			return fmt.Errorf("remove volume %s of %s: %w", v.Name, ds, c.nodeErr(ds.env.ServerID, err))
		}
	}
	return nil
}
