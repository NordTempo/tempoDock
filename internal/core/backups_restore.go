package core

import (
	"context"
	"fmt"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/backuprun"
	"github.com/NordTempo/tempoDock/internal/core/dbtemplates"
	"github.com/NordTempo/tempoDock/internal/core/volumelocks"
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
	from, err := c.backupToRestore(ctx, ss, req.Snapshot)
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
	if err := c.claimWhere(ctx, ss, 0, conflict("a backup or restore of %s is already running; wait for it to finish", ss), "restore"); err != nil {
		return apitypes.RestoreResult{}, nil, err
	}
	r := &restore{c: c, from: ss, t: t, snapshot: from.SnapshotID, done: make(chan error, 1)}

	r.to, err = c.createFromTemplate(ctx, a, ss.envScope, name, t, templateOptions{noDeploy: true, marksFrom: ss.svc.ID})
	if err != nil {
		c.claims.Release(ss.svc.ID)
		return apitypes.RestoreResult{}, nil, err
	}
	r.row, err = c.store.CreateBackup(ctx, store.CreateBackupParams{
		ServiceID: ss.svc.ID, Operation: "restore", Kind: string(t.Backup), Trigger: "manual",
		Repository: from.Repository, SnapshotID: from.SnapshotID, RestoredTo: &r.to.svc.ID, CreatedBy: a.Name, StartedAt: now(),
	})
	if err != nil {
		c.claims.Release(ss.svc.ID)
		return apitypes.RestoreResult{}, nil, err
	}
	c.audit(ctx, a, "backup.restore", &ss.project, &ss.env, ss.String(),
		fmt.Sprintf("restoring snapshot %s into new service %s", from.SnapshotID[:8], name))
	if t.Backup == apitypes.BackupRedis {

		if err := c.volumes.LockForRestore(ctx, r.to.public(), volumelocks.Restore{What: "the restore of backup " + from.SnapshotID[:8], Watch: "`dock backup list`"}); err != nil {
			r.finish(c.ctx, err)
		} else {
			c.goCounted("restoring a backup into a new service", func() { r.fillVolume(c.ctx, a) })
		}
	} else if err := c.deployTemplate(ctx, a, r.to, r.deployed); err != nil {
		r.finish(c.ctx, err)
	}
	svc, err := c.toService(ctx, a, r.to, apitypes.PendingChanges{})
	return apitypes.RestoreResult{Service: svc, Restore: backuprun.ToRun(r.row, ss.svc.Name, map[int64]string{r.to.svc.ID: name})}, r.done, err
}

type restore struct {
	c        *Core
	from, to svcScope
	t        dbtemplates.Template
	snapshot string
	row      store.Backup

	log string

	done chan error
}

func (r *restore) deployed(ok bool) {
	ctx := r.c.ctx
	if r.t.Backup == apitypes.BackupRedis {

		if !ok {
			r.finish(ctx, fmt.Errorf("%s failed to start with the restored data; see its release", r.to.svc.Name))
			return
		}
		r.finish(ctx, nil)
		return
	}
	if !ok {
		r.finish(ctx, fmt.Errorf("%s failed to start; see its release", r.to.svc.Name))
		return
	}
	r.finish(ctx, r.load(ctx))
}

func (r *restore) load(ctx context.Context) error {
	switch r.t.Backup {
	case apitypes.BackupMySQL:
		return r.mysqlRestore(ctx)
	case apitypes.BackupMongoDB:
		return r.mongoRestore(ctx)
	case apitypes.BackupClickHouse:
		return r.clickHouseRestore(ctx)
	case apitypes.BackupLibSQL:
		return r.libSQLRestore(ctx)
	default:
		return r.pgRestore(ctx)
	}
}

func (r *restore) mysqlRestore(ctx context.Context) error {
	to, err := r.c.scopeOf(ctx, r.to.svc.ID)
	if err != nil {
		return err
	}
	env, err := r.c.activeEnv(ctx, to)
	if err != nil {
		return notRunningErr(to, err)
	}
	target := restic.Source{Kind: apitypes.BackupMySQL, Host: to.svc.Name, Port: r.t.Port, Password: dbtemplates.MySQLRootPassword(env)}
	return r.run(ctx, to, target, nil)
}

func (r *restore) mongoRestore(ctx context.Context) error {
	to, err := r.c.scopeOf(ctx, r.to.svc.ID)
	if err != nil {
		return err
	}
	env, err := r.c.activeEnv(ctx, to)
	if err != nil {
		return notRunningErr(to, err)
	}
	target := restic.Source{Kind: apitypes.BackupMongoDB, Host: to.svc.Name, Port: r.t.Port}
	target.User, target.Password = dbtemplates.MongoRoot(env)
	return r.run(ctx, to, target, nil)
}

// clickHouseRestore puts the backup's files into the new, running
// ClickHouse's volume and has it RESTORE them, as the user it was created
// with.
func (r *restore) clickHouseRestore(ctx context.Context) error {
	to, err := r.c.scopeOf(ctx, r.to.svc.ID)
	if err != nil {
		return err
	}
	env, err := r.c.activeEnv(ctx, to)
	if err != nil {
		return notRunningErr(to, err)
	}
	target := restic.Source{Kind: apitypes.BackupClickHouse, Host: to.svc.Name}
	target.User, target.Password = dbtemplates.ClickHouseUser(env)
	return r.run(ctx, to, target, []node.Mount{{Volume: to.public().DockerName(dbtemplates.Volume), Path: r.t.MountPath}})
}

// libSQLRestore loads the dump into the new, running libSQL server with
// its own token.
func (r *restore) libSQLRestore(ctx context.Context) error {
	to, err := r.c.scopeOf(ctx, r.to.svc.ID)
	if err != nil {
		return err
	}
	env, err := r.c.activeEnv(ctx, to)
	if err != nil {
		return notRunningErr(to, err)
	}
	target := restic.Source{Kind: apitypes.BackupLibSQL, Host: to.svc.Name, Port: r.t.Port, Password: env["LIBSQL_AUTH_TOKEN"]}
	return r.run(ctx, to, target, nil)
}

func (r *restore) pgRestore(ctx context.Context) error {
	c := r.c
	to, err := c.scopeOf(ctx, r.to.svc.ID)
	if err != nil {
		return err
	}
	conn, err := c.dbConnection(ctx, to)
	if err != nil {
		return notRunningErr(to, err)
	}
	target := restic.Source{
		Kind: apitypes.BackupPostgres, Host: to.svc.Name, Port: conn.port,
		User: conn.owner.User, Password: conn.owner.Password, Database: conn.database,
	}
	return r.run(ctx, to, target, nil)
}

func (r *restore) fillVolume(ctx context.Context, a Actor) {
	c := r.c
	err := caughtErr(c.log, "restoring a backup into a new service", func() error { return r.fill(ctx) })
	c.volumes.Unlock(r.to.svc.ID)
	if err != nil {
		r.finish(ctx, err)
		return
	}
	if err := c.deployTemplate(ctx, a, r.to, r.deployed); err != nil {
		r.finish(ctx, err)
	}
}

func (r *restore) fill(ctx context.Context) error {
	c := r.c
	rt, err := c.runtimeFor(r.to.env.ServerID)
	if err != nil {
		return err
	}
	vol := r.to.public().DockerName(dbtemplates.Volume)
	if err := rt.EnsureVolume(ctx, vol, c.labels(r.to, 0)); err != nil {
		return fmt.Errorf("create volume: %w", c.nodeErr(r.to.env.ServerID, err))
	}
	return r.run(ctx, r.to, restic.Source{}, []node.Mount{{Volume: vol, Path: r.t.MountPath}})
}

func (r *restore) run(ctx context.Context, to svcScope, target restic.Source, mounts []node.Mount) error {
	c := r.c
	rt, err := c.runtimeFor(to.env.ServerID)
	if err != nil {
		return err
	}
	set, err := c.backupSettings(ctx)
	if err != nil {
		return err
	}
	repo, err := c.repoOf(ctx, set)
	if err != nil {
		return err
	}
	script, err := restic.RestoreScript(r.t.Backup, r.t.MountPath)
	if err != nil {
		return err
	}
	spec := node.JobSpec{
		Name:  to.public().DockerName(fmt.Sprintf("restore%d", r.row.ID)),
		Image: dbtemplates.JobImage(to.svc), Labels: c.labels(to, 0), Env: restic.RestoreEnv(r.snapshot, target, repo), Script: script,
		Network: to.public().Network(), Mounts: mounts,
	}
	out, err := c.jobrun.Restic(ctx, to.env.ServerID, rt, repo, spec)
	r.log = backuprun.JobLog(spec.Env, out)
	return err
}

func (r *restore) finish(ctx context.Context, err error) {
	c := r.c
	c.claims.Release(r.from.svc.ID)

	c.panel.Forget(r.to.svc.ID)
	if ctx.Err() != nil {
		return
	}
	c.backupRun.KeepLog(ctx, r.from.svc.ID, r.row.ID, r.log)
	if err == nil {
		_ = c.ensureDataAccess(ctx, r.to)
	}

	fin := store.FinishBackupParams{Status: string(apitypes.BackupSucceeded), SnapshotID: r.snapshot, FinishedAt: new(now()), ID: r.row.ID}
	if err != nil {
		fin.Status, fin.Error = string(apitypes.BackupFailed), err.Error()
		kept := c.restoreTargetFailed(ctx, r.from, r.to.svc.ID, restoreInto{id: r.row.ID}, err)
		c.audit(ctx, System, "backup.restore_failed", &r.from.project, &r.from.env, r.from.String(),
			fmt.Sprintf("restore into %s failed: %v%s", r.to.svc.Name, err, keptText(r.to.svc.Name, kept)))
	} else {
		c.restoreSucceeded(ctx, r.from)
		c.audit(ctx, System, "backup.restored", &r.from.project, &r.from.env, r.from.String(),
			fmt.Sprintf("restored snapshot %s into %s; point references at ${{%s.%s}} when it checks out", r.snapshot[:8], r.to.svc.Name, r.to.svc.Name, r.t.Exports[0]))
	}
	if ferr := c.store.FinishBackup(ctx, fin); ferr != nil {
		c.log.Error("record restore", "restore", r.row.ID, "err", ferr)
	}
	select {
	case r.done <- err:
	default:
	}
}
