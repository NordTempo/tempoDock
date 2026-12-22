package core

import (
	"context"
	"fmt"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/backuprun"
	"github.com/NordTempo/tempoDock/internal/core/dbtemplates"
	"github.com/NordTempo/tempoDock/internal/core/restore"
	"github.com/NordTempo/tempoDock/internal/core/scope"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/restic"
	"github.com/NordTempo/tempoDock/internal/store"
)

// RestoreBackup restores a backup. A service that isn't a template
// database restores its volume backup in place (ADR 0095,
// restoreVolumeBackup). A template database's snapshot restores into a NEW
// service from the same template (ADR 0011, 0019): new credentials, the
// snapshot's data, nothing referencing it yet. With req.ToTime it
// restores a Postgres database as it was then instead (ADR 0093,
// restoreToTime), into a new service or, with req.InPlace, itself. Into a
// new service the live one is never touched; switch references to the
// new one when it checks out. The
// answer comes at once with the new service; the restore finishes in the
// background (a restore row on the source service, and audit events).
func (c *Core) RestoreBackup(ctx context.Context, a Actor, ref ServiceRef, req apitypes.RestoreBackupRequest) (apitypes.RestoreResult, error) {
	res, _, err := c.restoreBackup(ctx, a, ref, req)
	return res, err
}

func (c *Core) restoreBackup(ctx context.Context, a Actor, ref ServiceRef, req apitypes.RestoreBackupRequest) (res apitypes.RestoreResult, done <-chan error, err error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeDeploy, "restoring a backup")
	if err != nil {
		return apitypes.RestoreResult{}, nil, err
	}
	if err := notArchived(ss.project); err != nil {
		return apitypes.RestoreResult{}, nil, err
	}
	t, ok := dbtemplates.Of(ss.svc)
	if !ok {
		res, err = c.restoreVolumeBackup(ctx, a, ss, req)
		return res, nil, err
	}
	if req.ToTime != nil {
		res, err = c.restoreToTime(ctx, a, ss, t, req)
		return res, nil, err
	}
	if req.InPlace {
		return apitypes.RestoreResult{}, nil, invalid("a backup restores into a new service; only a restore to a time (to_time) goes in place")
	}
	from, err := c.restores.Backup(ctx, ss.public(), req.Snapshot)
	if err != nil {
		return apitypes.RestoreResult{}, nil, err
	}
	name := req.As
	if name == "" {
		name = ss.svc.Name + "-restored"
	}
	if err := validName("service", name); err != nil {
		return apitypes.RestoreResult{}, nil, err
	}
	if _, err := c.runtimeFor(ss.env.ServerID); err != nil {
		return apitypes.RestoreResult{}, nil, err
	}
	if c.claims.Moving() {
		return apitypes.RestoreResult{}, nil, conflict("the backups are moving to other storage; restore once the move finishes")
	}
	if err := c.notMoving(ctx, ss.envScope, "restore"); err != nil {
		return apitypes.RestoreResult{}, nil, err
	}
	opts := templateOptions{noDeploy: true, from: &ss.svc, templateCmd: t.Backup == apitypes.BackupRedis}
	if !opts.templateCmd {
		if opts.built, err = c.builtImage(ctx, ss, name); err != nil {
			return apitypes.RestoreResult{}, nil, err
		}
	}
	if err := c.claimWhere(ctx, ss, 0, conflict("a backup or restore of %s is already running; wait for it to finish", ss), "restore"); err != nil {
		return apitypes.RestoreResult{}, nil, err
	}
	to, err := c.createFromTemplate(ctx, a, ss.envScope, name, t, opts)
	if err != nil {
		c.claims.Release(ss.svc.ID)
		return apitypes.RestoreResult{}, nil, err
	}
	run, err := c.restores.Start(ctx, ss.public(), to.public(), from, a.Name)
	if err != nil {
		return apitypes.RestoreResult{}, nil, err
	}
	c.audit(ctx, a, "backup.restore", &ss.project, &ss.env, ss.String(),
		fmt.Sprintf("restoring snapshot %s into new service %s", short(from.SnapshotID), name))
	done = run.IntoNew(func(done func(ok bool)) error { return c.deployTemplate(c.ctx, a, to, opts.built, done) })
	svc, err := c.toService(ctx, a, to, apitypes.PendingChanges{})
	return apitypes.RestoreResult{Service: svc, Restore: backuprun.ToRun(run.Row, ss.svc.Name, map[int64]string{to.svc.ID: name})}, done, err
}

// restoreHost is core as the restores' restore.Host.
type restoreHost struct{ c *Core }

var _ restore.Host = restoreHost{}

func (h restoreHost) Runtime(serverID int64) (node.Runtime, error) { return h.c.runtimeFor(serverID) }

func (h restoreHost) NodeErr(serverID int64, err error) error { return h.c.nodeErr(serverID, err) }

func (h restoreHost) Settings(ctx context.Context) (store.BackupSetting, error) {
	return h.c.backupSettings(ctx)
}

func (h restoreHost) Repo(ctx context.Context, set store.BackupSetting) (restic.Repo, error) {
	return h.c.repoOf(ctx, set)
}

func (h restoreHost) Service(ctx context.Context, id int64) (scope.Service, error) {
	ss, err := h.c.scopeOf(ctx, id)
	return ss.public(), err
}

func (h restoreHost) Env(ctx context.Context, svc scope.Service) (map[string]string, error) {
	return h.c.activeEnv(ctx, privateScope(svc))
}

func (h restoreHost) Postgres(ctx context.Context, svc scope.Service) (restic.Source, error) {
	return h.c.postgresSource(ctx, privateScope(svc))
}

func (h restoreHost) Archive(ctx context.Context, svc scope.Service, name string) (archived bool, err error) {
	return h.c.archiveAs(ctx, privateScope(svc), name)
}

func (h restoreHost) DataAccess(ctx context.Context, serviceID int64) {
	if ss, err := h.c.scopeOf(ctx, serviceID); err == nil {
		_ = h.c.ensureDataAccess(ctx, ss)
	}
}

func (h restoreHost) Forget(serviceID int64) { h.c.panel.Forget(serviceID) }

func (h restoreHost) Audit(ctx context.Context, action string, svc scope.Service, summary string) {
	h.c.audit(ctx, System, action, &svc.Project, &svc.Env, svc.String(), summary)
}

// archiveAs renames ss to name and archives it. One that is deploying is
// only renamed, not archived.
func (c *Core) archiveAs(ctx context.Context, ss svcScope, name string) (archived bool, err error) {
	var done []archivedService
	err = c.store.Tx(ctx, func(q *store.Queries) error {
		archived = true
		if err := q.RenameService(ctx, store.RenameServiceParams{Name: name, ID: ss.svc.ID}); err != nil {
			return err
		}
		as, ok, err := archiveTx(ctx, q, ss)
		if CodeOf(err) == apitypes.CodeDeployInProgress {
			c.log.Warn("a failed restore's target is deploying and stays unarchived", "service", ss.String())
			archived = false
			return nil
		}
		if ok {
			done = append(done, as)
		}
		return err
	})
	if err == nil && len(done) > 0 {
		c.finishArchive(ctx, done)
	}
	return archived, err
}
