package core

import (
	"cmp"
	"context"
	"fmt"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/backuprun"
	"github.com/NordTempo/tempoDock/internal/core/dbtemplates"
	"github.com/NordTempo/tempoDock/internal/core/pitr"
	"github.com/NordTempo/tempoDock/internal/core/restore"
	"github.com/NordTempo/tempoDock/internal/core/volumelocks"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/restic"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Restores to a time (ADR 0093): the newest base backup that ended by
// then, unpacked by a job that runs Postgres itself on it with
// restore_command and recovery_target_time until it is promoted. Into a
// new service like every database restore (ADR 0061), or explicitly in
// place behind a safety snapshot (ADR 0047).

// RestoreLatest is RestoreBackup to the newest moment a Postgres
// database with point-in-time restore restores to (req.ToLatest, ADR
// 0093), without naming a time: a stopped database, or "as it is now",
// which no clock on the caller's side can name exactly. The restore it
// starts records the time it resolved to.
func (c *Core) RestoreLatest(ctx context.Context, a Actor, ref ServiceRef, req apitypes.RestoreBackupRequest) (apitypes.RestoreResult, error) {
	if req.Snapshot != "" || req.ToTime != nil {
		return apitypes.RestoreResult{}, invalid("give a snapshot, a time (to_time) or to_latest, not more than one")
	}
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeDeploy, "restoring a backup")
	if err != nil {
		return apitypes.RestoreResult{}, err
	}
	if t, ok := dbtemplates.Of(ss.svc); !ok || t.Database != apitypes.DatabasePostgres {
		return apitypes.RestoreResult{}, invalid("only a Postgres database with point-in-time restore restores to its latest moment; restore one of %s's backups instead", ss)
	}
	at, err := c.pitr.Latest(ctx, ss.public())
	if err != nil {
		return apitypes.RestoreResult{}, err
	}
	req.ToTime = &at
	return c.RestoreBackup(ctx, a, ref, req)
}

func (c *Core) restoreToTime(ctx context.Context, a Actor, ss svcScope, t dbtemplates.Template, req apitypes.RestoreBackupRequest) (apitypes.RestoreResult, error) {
	if t.Database != apitypes.DatabasePostgres {
		return apitypes.RestoreResult{}, invalid("only Postgres databases restore to a time; restore one of %s's backups instead", ss)
	}
	if req.Snapshot != "" {
		return apitypes.RestoreResult{}, invalid("give a snapshot or a time to restore, not both")
	}
	if req.InPlace && req.As != "" {
		return apitypes.RestoreResult{}, invalid("an in-place restore keeps the service's name; leave out the new name")
	}
	if _, err := c.runtimeFor(ss.env.ServerID); err != nil {
		return apitypes.RestoreResult{}, err
	}
	if c.claims.Moving() {
		return apitypes.RestoreResult{}, conflict("the backups are moving to other storage; restore once the move finishes")
	}
	if err := c.notMoving(ctx, ss.envScope, "restore"); err != nil {
		return apitypes.RestoreResult{}, err
	}
	plan, err := c.pitr.PlanFor(ctx, ss.public(), req.ToTime.UTC())
	if err != nil {
		return apitypes.RestoreResult{}, err
	}
	keep, err := c.templateLiterals(ctx, ss, t)
	if err != nil {
		return apitypes.RestoreResult{}, err
	}
	if req.InPlace {
		return c.restoreToTimeInPlace(ctx, a, ss, t, plan, keep)
	}
	name := cmp.Or(req.As, ss.svc.Name+"-restored")
	if err := validName("service", name); err != nil {
		return apitypes.RestoreResult{}, err
	}
	if err := c.claimWhere(ctx, ss, 0, conflict("a backup or restore of %s is already running; wait for it to finish", ss), "restore"); err != nil {
		return apitypes.RestoreResult{}, err
	}

	to, err := c.createFromTemplate(ctx, a, ss.envScope, name, t, templateOptions{noDeploy: true, image: ss.svc.Image, keep: keep, marksFrom: ss.svc.ID})
	if err != nil {
		c.claims.Release(ss.svc.ID)
		return apitypes.RestoreResult{}, err
	}
	if err := c.volumes.LockForRestore(ctx, to.public(), timeRestore(plan.Target)); err != nil {
		c.claims.Release(ss.svc.ID)
		return apitypes.RestoreResult{}, err
	}
	row, err := c.store.CreatePITRRestore(ctx, store.CreatePITRRestoreParams{
		ServiceID: ss.svc.ID, Repository: plan.Base.Repository, SnapshotID: plan.Base.SnapshotID, RestoredTo: &to.svc.ID,
		CreatedBy: a.Name, StartedAt: now(), WalGeneration: plan.Base.WalGeneration, RestoreToTime: &plan.Target,
	})
	if err != nil {
		c.volumes.Unlock(to.svc.ID)
		c.claims.Release(ss.svc.ID)
		return apitypes.RestoreResult{}, err
	}
	at := plan.Target.UTC().Format(time.RFC3339)
	c.audit(ctx, a, "backup.restore", &ss.project, &ss.env, ss.String(), fmt.Sprintf("restoring %s as it was at %s into new service %s", ss.svc.Name, at, name))
	c.goCounted("restoring to a time into a new service", func() {
		ctx := c.ctx
		vol := to.public().DockerName(dbtemplates.Volume)
		log := ""
		err := caughtErr(c.log, "restoring to a time into a new service", func() error {
			err := c.nodeErr(to.env.ServerID, c.runtime(to.env.ServerID).EnsureVolume(ctx, vol, c.labels(to, 0)))
			if err == nil {
				log, err = c.recoverJob(ctx, to, t, plan, row.ID, vol, keep)
			}
			return err
		})
		c.volumes.Unlock(to.svc.ID)
		if err != nil {
			c.finishToTime(ctx, ss, to.svc.Name, row, log, err)
			return
		}
		if err := c.deployTemplate(ctx, a, to, func(ok bool) {
			var err error
			if !ok {
				err = fmt.Errorf("%s failed to start with the restored data; see its release", name)
			}
			c.finishToTime(ctx, ss, name, row, log, err)
		}); err != nil {
			c.finishToTime(ctx, ss, name, row, log, err)
		}
	})
	svc, err := c.toService(ctx, a, to, apitypes.PendingChanges{})
	return apitypes.RestoreResult{Service: svc, Restore: backuprun.ToRun(row, ss.svc.Name, map[int64]string{to.svc.ID: name})}, err
}

func timeRestore(t time.Time) volumelocks.Restore {
	return volumelocks.Restore{What: "the restore to " + t.UTC().Format(time.RFC3339), Watch: "`dock backup list`"}
}

func (c *Core) recoverJob(ctx context.Context, to svcScope, t dbtemplates.Template, plan pitr.Plan, rowID int64, vol string, keep map[string]string) (string, error) {
	rt, err := c.runtimeFor(to.env.ServerID)
	if err != nil {
		return "", err
	}
	set, err := c.backupSettings(ctx)
	if err != nil {
		return "", err
	}
	repo, err := c.repoOf(ctx, set)
	if err != nil {
		return "", err
	}
	user := cmp.Or(keep["POSTGRES_USER"], "postgres")
	env := restic.PITRRestoreEnv(repo, plan.Archive.Env(nil), plan.Base.SnapshotID, plan.Base.WalStart, plan.Base.WalSegmentBytes, plan.Target, user)
	env["PGPASSWORD"] = keep["POSTGRES_PASSWORD"]
	spec := node.JobSpec{
		Name:  to.public().DockerName(fmt.Sprintf("pitr%d", rowID)),
		Image: t.Image, Labels: c.labels(to, 0), Env: env, Script: restic.PITRRestoreScript,
		Network: to.public().Network(), Dock: true,
		Mounts: []node.Mount{{Volume: vol, Path: t.MountPath}},
	}
	out, err := c.jobrun.Restic(ctx, to.env.ServerID, rt, repo, spec)
	return backuprun.JobLog(spec.Env, out), err
}

func (c *Core) restoreToTimeInPlace(ctx context.Context, a Actor, ss svcScope, t dbtemplates.Template, plan pitr.Plan, keep map[string]string) (apitypes.RestoreResult, error) {
	at := plan.Target.UTC().Format(time.RFC3339)
	safety, safetyVols, err := c.startSnapshot(ctx, a, ss, apitypes.SnapshotBeforeRestore, safetyNote(store.Backup{RestoreToTime: &plan.Target}), 0)
	if err != nil {
		return apitypes.RestoreResult{}, err
	}
	fail := func(why string, err error) (apitypes.RestoreResult, error) {
		c.failSafety(ctx, safety, why)
		c.claims.Release(ss.svc.ID)
		return apitypes.RestoreResult{}, err
	}
	mounts, err := snapshotMounts(safety, safetyVols, ss.String())
	if err != nil {
		return fail("nothing was restored", err)
	}
	vol, err := c.pitr.DataVolume(ctx, ss.public())
	if err != nil {
		return fail("nothing was restored", err)
	}
	if err := c.volumes.LockForRestore(ctx, ss.public(), timeRestore(plan.Target)); err != nil {
		return fail("something else writes the volumes, so nothing was restored", err)
	}
	svc, err := c.store.GetService(ctx, ss.svc.ID)
	if err != nil {
		c.volumes.Unlock(ss.svc.ID)
		return fail("the service couldn't be read", err)
	}
	ss.svc = svc
	row, err := c.store.CreatePITRRestore(ctx, store.CreatePITRRestoreParams{
		ServiceID: ss.svc.ID, Repository: plan.Base.Repository, SnapshotID: plan.Base.SnapshotID, RestoredTo: &ss.svc.ID,
		CreatedBy: a.Name, StartedAt: now(), WalGeneration: plan.Base.WalGeneration, RestoreToTime: &plan.Target,
	})
	if err != nil {
		c.volumes.Unlock(ss.svc.ID)
		return fail("nothing was restored", err)
	}
	c.audit(ctx, a, "backup.restore", &ss.project, &ss.env, ss.String(),
		fmt.Sprintf("restoring %s in place to %s; it stops, and snapshot %d keeps the data it holds now", ss.svc.Name, at, safety.ID))
	c.goCounted("restoring to a time in place", func() {
		ctx := c.ctx
		var log string
		err := caughtErr(c.log, "restoring to a time in place", func() error {
			return c.restoreInPlaceWith(ctx, ss, safety, safetyVols, mounts, "restore to "+at, func(ctx context.Context) error {
				var err error
				log, err = c.recoverJob(ctx, ss, t, plan, row.ID, vol.DockerName, keep)
				return err
			}, func(ctx context.Context) {
				c.pitr.Renew(ctx, ss.public())
			})
		})
		if ctx.Err() == nil {
			c.pruneSnapshots(ctx, ss, 0)
		}
		c.volumes.Unlock(ss.svc.ID)
		c.finishToTime(ctx, ss, ss.svc.Name, row, log, err)
		if err == nil {
			c.pitr.Active(ctx, ss.public(), false, true)
		}
	})
	out, err := c.toService(ctx, a, ss, apitypes.PendingChanges{})
	return apitypes.RestoreResult{Service: out, Restore: backuprun.ToRun(row, ss.svc.Name, map[int64]string{ss.svc.ID: ss.svc.Name})}, err
}

func (c *Core) finishToTime(ctx context.Context, from svcScope, to string, row store.Backup, log string, err error) {
	c.claims.Release(from.svc.ID)
	c.panel.Forget(from.svc.ID)
	if row.RestoredTo != nil {
		c.panel.Forget(*row.RestoredTo)
	}
	if ctx.Err() != nil {
		return
	}
	c.backupRun.KeepLog(ctx, from.svc.ID, row.ID, log)
	at := "the time"
	if row.RestoreToTime != nil {
		at = row.RestoreToTime.UTC().Format(time.RFC3339)
	}
	fin := store.FinishBackupParams{Status: string(apitypes.BackupSucceeded), SnapshotID: row.SnapshotID, FinishedAt: new(now()), ID: row.ID}
	if err != nil {
		fin.Status, fin.Error = string(apitypes.BackupFailed), err.Error()
		msg := fmt.Sprintf("restore to %s into %s failed: %v", at, to, err)
		if row.RestoredTo != nil && *row.RestoredTo != from.svc.ID {
			kept := c.restores.Failed(ctx, from.public(), *row.RestoredTo, restore.Into{ID: row.ID}, err)
			msg += fmt.Sprintf("; it is archived as %s for a look, and its name is free to restore again", kept)
		}
		c.audit(ctx, System, "backup.restore_failed", &from.project, &from.env, from.String(), msg)
	} else {
		c.restores.Succeeded(ctx, from.public())
		if row.RestoredTo != nil {
			restoreHost{c}.DataAccess(ctx, *row.RestoredTo)
		}
		c.audit(ctx, System, "backup.restored", &from.project, &from.env, from.String(), fmt.Sprintf("restored %s as it was at %s into %s", from.svc.Name, at, to))
	}
	if ferr := c.store.FinishBackup(ctx, fin); ferr != nil {
		c.log.Error("record restore", "restore", row.ID, "err", ferr)
	}
}
