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
	"github.com/NordTempo/tempoDock/internal/core/scope"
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
		return c.restoreToTimeInPlace(ctx, a, ss, plan, keep)
	}
	name := cmp.Or(req.As, ss.svc.Name+"-restored")
	if err := validName("service", name); err != nil {
		return apitypes.RestoreResult{}, err
	}
	built, err := c.builtImage(ctx, ss, name)
	if err != nil {
		return apitypes.RestoreResult{}, err
	}
	if err := c.claimWhere(ctx, ss, 0, conflict("a backup or restore of %s is already running; wait for it to finish", ss), "restore"); err != nil {
		return apitypes.RestoreResult{}, err
	}

	to, err := c.createFromTemplate(ctx, a, ss.envScope, name, t, templateOptions{noDeploy: true, keep: keep, from: &ss.svc, built: built})
	if err != nil {
		c.claims.Release(ss.svc.ID)
		return apitypes.RestoreResult{}, err
	}
	run, err := c.restores.StartToTime(ctx, ss.public(), to.public(), c.pointOf(plan, keep), a.Name)
	if err != nil {
		return apitypes.RestoreResult{}, err
	}
	c.audit(ctx, a, "backup.restore", &ss.project, &ss.env, ss.String(),
		fmt.Sprintf("restoring %s as it was at %s into new service %s", ss.svc.Name, plan.Target.UTC().Format(time.RFC3339), name))
	run.IntoNew(func(done func(ok bool)) error { return c.deployTemplate(c.ctx, a, to, built, done) })
	svc, err := c.toService(ctx, a, to, apitypes.PendingChanges{})
	return apitypes.RestoreResult{Service: svc, Restore: backuprun.ToRun(run.Row, ss.svc.Name, map[int64]string{to.svc.ID: name})}, err
}

// pointOf is plan as a restore runs it. login are the variables of the
// database restored, which holds its own user and password.
func (c *Core) pointOf(plan pitr.Plan, login map[string]string) restore.Point {
	return restore.Point{Base: plan.Base, At: plan.Target, Recover: func(ctx context.Context, to scope.Service, runID int64) (string, error) {
		return c.pitr.Recover(ctx, to, plan, cmp.Or(login["POSTGRES_USER"], "postgres"), login["POSTGRES_PASSWORD"], runID)
	}}
}

func (c *Core) restoreToTimeInPlace(ctx context.Context, a Actor, ss svcScope, plan pitr.Plan, keep map[string]string) (apitypes.RestoreResult, error) {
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
	if _, err := c.pitr.DataVolume(ctx, ss.public()); err != nil {
		return fail("nothing was restored", err)
	}
	if err := c.volumes.LockForRestore(ctx, ss.public(), restore.Lock(store.Backup{RestoreToTime: &plan.Target})); err != nil {
		return fail("something else writes the volumes, so nothing was restored", err)
	}
	svc, err := c.store.GetService(ctx, ss.svc.ID)
	if err != nil {
		c.volumes.Unlock(ss.svc.ID)
		return fail("the service couldn't be read", err)
	}
	ss.svc = svc
	run, err := c.restores.StartToTime(ctx, ss.public(), ss.public(), c.pointOf(plan, keep), a.Name)
	if err != nil {
		c.failSafety(ctx, safety, "nothing was restored")
		return apitypes.RestoreResult{}, err
	}
	c.audit(ctx, a, "backup.restore", &ss.project, &ss.env, ss.String(),
		fmt.Sprintf("restoring %s in place to %s; it stops, and snapshot %d keeps the data it holds now", ss.svc.Name, at, safety.ID))
	run.InPlace(safety.ID, func(ctx context.Context, fill func(context.Context) error) error {
		defer func() {
			if ctx.Err() == nil {
				c.pruneSnapshots(ctx, ss, 0)
			}
		}()
		return c.restoreInPlaceWith(ctx, ss, safety, safetyVols, mounts, "restore to "+at, fill, func(ctx context.Context) {
			c.pitr.Renew(ctx, ss.public())
		})
	}, func(ctx context.Context) { c.pitr.Active(ctx, ss.public(), false, true) })
	out, err := c.toService(ctx, a, ss, apitypes.PendingChanges{})
	return apitypes.RestoreResult{Service: out, Restore: backuprun.ToRun(run.Row, ss.svc.Name, map[int64]string{ss.svc.ID: ss.svc.Name})}, err
}
