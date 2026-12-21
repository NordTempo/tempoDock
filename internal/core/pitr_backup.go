package core

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/alerts"
	"github.com/NordTempo/tempoDock/internal/core/dbtemplates"
	"github.com/NordTempo/tempoDock/internal/core/jobrun"
	"github.com/NordTempo/tempoDock/internal/core/pitr"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/restic"
	"github.com/NordTempo/tempoDock/internal/s3"
	"github.com/NordTempo/tempoDock/internal/store"
	"github.com/NordTempo/tempoDock/internal/walarchive"
)

// Base backups of point-in-time restore (ADR 0093): a job in the
// template's image copies the data directory between pg_backup_start and
// pg_backup_stop into restic, one right after archiving starts and then
// one with each scheduled backup. Retention runs with them: restic
// forgets the base backups before the window, and Dock deletes the WAL
// no kept base backup needs.

func (c *Core) startBase(ctx context.Context, a Actor, ss svcScope, trigger string) (store.Backup, error) {
	set, err := c.backupSettings(ctx)
	if err != nil {
		return store.Backup{}, err
	}
	if set.StorageID == nil {
		return store.Backup{}, invalid("point-in-time restore needs backups on a storage connection")
	}
	if c.claims.Moving() {
		return store.Backup{}, conflict("the backups are moving to other storage; back up %s once the move finishes", ss)
	}
	if err := c.notMoving(ctx, ss.envScope, "back it up"); err != nil {
		return store.Backup{}, err
	}
	if err := c.claimWhere(ctx, ss, 0, conflict("a backup or restore of %s is already running; wait for it to finish", ss), "back it up"); err != nil {
		return store.Backup{}, err
	}
	row, err := c.store.CreateBackup(ctx, store.CreateBackupParams{
		ServiceID: ss.svc.ID, Operation: "backup", Kind: string(apitypes.BackupPITR), Trigger: trigger,
		Repository: set.Repository, CreatedBy: a.Name, StartedAt: now(),
	})
	if err != nil {
		c.claims.Release(ss.svc.ID)
		return store.Backup{}, err
	}
	return row, nil
}

func snapshotIDs(rows []store.Backup) []string {
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		if r.SnapshotID != "" {
			out = append(out, r.SnapshotID)
		}
	}
	return out
}

func (c *Core) baseForget(ctx context.Context, ss svcScope) ([]store.Backup, store.Pitr) {
	row, err := c.store.GetPITR(ctx, ss.svc.ID)
	if err != nil {
		return nil, store.Pitr{}
	}
	bases, err := c.store.ListPITRBases(ctx, ss.svc.ID)
	if err != nil {
		c.log.Warn("list base backups", "service", ss.String(), "err", err)
		return nil, row
	}
	return pitr.Forget(bases, now(), row.Days, row.Enabled), row
}

func (c *Core) runBase(ctx context.Context, ss svcScope, row store.Backup) {
	defer c.backupSched.Kick()
	forget, pr := c.baseForget(ctx, ss)
	base, res, log, err := c.baseJob(ctx, ss, row, pr, forget)
	c.claims.Release(ss.svc.ID)
	if ctx.Err() != nil {
		return
	}
	c.keepBackupLog(ctx, ss.svc.ID, row.ID, log)
	fin := store.FinishBackupParams{Status: string(apitypes.BackupSucceeded), FinishedAt: new(now()), ID: row.ID}
	if err != nil {
		fin.Status, fin.Error = string(apitypes.BackupFailed), err.Error()
		c.audit(ctx, System, "backup.failed", &ss.project, &ss.env, ss.String(), fmt.Sprintf("base backup %d failed: %v", row.ID, err))
		s := backupFailed(ss.project.Name, ss.env.Name, ss.svc.Name, row.ID, err.Error(), ss.svc.ID)
		s.ProjectID = ss.project.ID
		c.alerting.Signal(ctx, s)
	} else {
		c.alerting.Signal(ctx, alerts.Signal{Key: "backup:" + alertServiceKey(ss.svc.ID, ss.project.Name, ss.env.Name, ss.svc.Name), Resolve: true})
		fin.SnapshotID, fin.SizeBytes = res.SnapshotID, res.Bytes
		if err := c.store.SetBackupBase(ctx, store.SetBackupBaseParams{
			WalGeneration: pr.Generation, WalStart: base.Start, WalSegmentBytes: base.SegmentBytes, ConsistentAt: &base.Consistent, ID: row.ID,
		}); err != nil {
			c.log.Error("record base backup", "backup", row.ID, "err", err)
		}
		c.afterForget(ctx, ss, row.Repository, log, forget, res.Kept)
		c.audit(ctx, System, "backup.succeeded", &ss.project, &ss.env, ss.String(),
			fmt.Sprintf("base backup %d: snapshot %s, %s, restorable from %s", row.ID, res.SnapshotID[:min(8, len(res.SnapshotID))], humanBytes(res.Bytes), base.Consistent.UTC().Format(time.RFC3339)))
	}
	if err := c.store.FinishBackup(ctx, fin); err != nil {
		c.log.Error("record backup", "backup", row.ID, "err", err)
	}
	if err == nil {
		c.pruneWAL(ctx, ss)
	}
}

func (c *Core) afterForget(ctx context.Context, ss svcScope, repository, log string, forget []store.Backup, kept []string) {
	if len(forget) > 0 && !strings.Contains(log, restic.ForgetFailed) {
		for _, b := range forget {
			if err := c.store.PruneBackup(ctx, b.ID); err != nil {
				c.log.Warn("mark base backup pruned", "backup", b.ID, "err", err)
			}
		}
	}
	if kept != nil {
		c.markPruned(ctx, ss.svc.ID, string(apitypes.BackupPITR), repository, kept)
	}
}

func (c *Core) baseJob(ctx context.Context, ss svcScope, row store.Backup, pr store.Pitr, forget []store.Backup) (walarchive.Base, restic.Result, string, error) {
	rt, err := c.runtimeFor(ss.env.ServerID)
	if err != nil {
		return walarchive.Base{}, restic.Result{}, "", err
	}
	set, err := c.backupSettings(ctx)
	if err != nil {
		return walarchive.Base{}, restic.Result{}, "", err
	}
	if set.Repository != row.Repository {
		return walarchive.Base{}, restic.Result{}, "", fmt.Errorf("the backup repository changed after this backup started; run it again")
	}
	if !pr.Enabled {
		return walarchive.Base{}, restic.Result{}, "", invalid("point-in-time restore is off for %s", ss)
	}
	repo, err := c.repoOf(ctx, set)
	if err != nil {
		return walarchive.Base{}, restic.Result{}, "", err
	}
	conn, err := c.dbConnection(ctx, ss)
	if err != nil {
		return walarchive.Base{}, restic.Result{}, "", notRunningErr(ss, err)
	}
	vol, err := c.dataVolume(ctx, ss)
	if err != nil {
		return walarchive.Base{}, restic.Result{}, "", err
	}
	src := restic.Source{
		Kind: apitypes.BackupPostgres, ServiceID: ss.svc.ID, Host: ss.svc.Name, Port: conn.port,
		User: conn.owner.User, Password: conn.owner.Password, Database: conn.database,
	}
	spec := node.JobSpec{
		Name:   ss.public().DockerName(fmt.Sprintf("base%d", row.ID)),
		Image:  dbtemplates.JobImage(ss.svc),
		Labels: c.labels(ss, 0),
		Env:    restic.BaseEnv(src, repo, snapshotIDs(forget)),
		Script: restic.BaseScript(), Network: ss.public().Network(), Dock: true,
		Mounts: []node.Mount{{Volume: vol.DockerName, Path: restic.BaseDir, ReadOnly: true}},
	}
	out, err := c.jobrun.Restic(ctx, ss.env.ServerID, rt, repo, spec)
	log := jobLog(spec.Env, out)
	if err != nil {
		return walarchive.Base{}, restic.Result{}, log, err
	}
	res, err := restic.ParseBackup(out)
	if err != nil {
		return walarchive.Base{}, res, log, fmt.Errorf("%w%s", err, jobrun.WithOutput(out))
	}
	base, err := walarchive.ParseBase(out)
	if err != nil {
		return base, res, log, fmt.Errorf("%w%s", err, jobrun.WithOutput(out))
	}
	return base, res, log, nil
}

func (c *Core) pruneWAL(ctx context.Context, ss svcScope) {
	if err := c.pruneWALErr(ctx, ss); err != nil {
		c.log.Warn("prune the WAL archive", "service", ss.String(), "err", err)
	}
}

func (c *Core) pruneWALErr(ctx context.Context, ss svcScope) error {
	pr, err := c.store.GetPITR(ctx, ss.svc.ID)
	if err != nil {
		return err
	}
	bases, err := c.store.ListPITRBases(ctx, ss.svc.ID)
	if err != nil {
		return err
	}
	set, err := c.backupSettings(ctx)
	if err != nil || set.StorageID == nil {
		return err
	}
	conn, err := c.storageByID(ctx, *set.StorageID)
	if err != nil || conn.Kind != string(apitypes.StorageS3) {
		return err
	}
	b, err := c.bucketOf(conn)
	if err != nil {
		return err
	}
	from := map[string]string{}
	for _, base := range bases {
		if base.WalGeneration == "" || base.WalStart == "" || base.Repository != set.Repository {
			continue
		}
		if cur, ok := from[base.WalGeneration]; !ok || base.WalStart < cur {
			from[base.WalGeneration] = base.WalStart
		}
	}
	prefix := walarchive.ServicePrefix(set.StoragePath, ss.svc.ID)
	cl := &s3.Client{Bucket: b}
	var drop []string
	var kept int64
	err = cl.List(ctx, prefix, func(objs []s3.Object) error {
		for _, o := range objs {
			if pitr.Droppable(prefix, o.Key, from, pr.Enabled, pr.Generation) {
				drop = append(drop, o.Key)
			} else {
				kept += o.Size
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err := c.store.SetPITRWALBytes(ctx, store.SetPITRWALBytesParams{WalBytes: kept, ServiceID: ss.svc.ID}); err != nil {
		return err
	}
	if len(drop) == 0 {
		return nil
	}
	return cl.Delete(ctx, drop)
}

func (c *Core) scheduledBase(ctx context.Context, ss svcScope) {
	if !c.pitr.On(ss.svc.ID) {
		return
	}
	row, err := c.startBase(ctx, System, ss, "schedule")
	if err != nil {
		c.log.Warn("scheduled base backup", "service", ss.String(), "err", err)
		return
	}
	c.runBase(ctx, ss, row)
}
