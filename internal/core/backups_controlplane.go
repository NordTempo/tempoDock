package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/alerts"
	"github.com/NordTempo/tempoDock/internal/core/claims"
	"github.com/NordTempo/tempoDock/internal/core/jobrun"
	"github.com/NordTempo/tempoDock/internal/cpbackup"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/restic"
	"github.com/NordTempo/tempoDock/internal/store"
)

// The control plane's own backup (ADR 0021): daily at the install's hour,
// into the backup repository of ADR 0019, with its retention. The daemon
// writes the archive (internal/cpbackup: a consistent SQLite snapshot, the
// keys, build logs and config) straight into the stdin of a restic job on
// its own server, so nothing but the SQLite snapshot touches the disk.
// The scheduler in backups_schedule.go runs it next to service backups.

const controlPlaneAlertKey = "backup:control-plane"

var errJobEnded = errors.New("the backup job ended before the archive was written")

// RunControlPlaneBackup backs up the control plane now, in the
// background; the answer is the running backup. Operators only:
// the archive holds every secret.
func (c *Core) RunControlPlaneBackup(ctx context.Context, a Actor) (apitypes.ControlPlaneBackupRun, error) {
	if err := a.requirePlatform(BackupsManage, "backing up the control plane"); err != nil {
		return apitypes.ControlPlaneBackupRun{}, err
	}
	row, err := c.startControlPlaneBackup(ctx, a, "manual")
	if err != nil {
		return apitypes.ControlPlaneBackupRun{}, err
	}
	c.audit(ctx, a.platform(), "backup.run", nil, nil, "control plane", "started a control plane backup")
	c.wg.Add(1)
	c.goCaught("running a control plane backup", func() {
		defer c.wg.Done()
		c.runControlPlaneBackup(c.ctx, row)
	})
	return toControlPlaneRun(row), nil
}

func (c *Core) startControlPlaneBackup(ctx context.Context, a Actor, trigger string) (store.ControlPlaneBackup, error) {
	set, err := c.backupSettings(ctx)
	if err != nil {
		return store.ControlPlaneBackup{}, err
	}
	if !c.claims.Claim(claims.ControlPlane) {
		if c.claims.Moving() {
			return store.ControlPlaneBackup{}, conflict("the backups are moving to other storage; back up the control plane once the move finishes")
		}
		return store.ControlPlaneBackup{}, conflict("a control plane backup is already running; wait for it to finish")
	}
	t := now()
	params := store.StartControlPlaneBackupParams{Trigger: trigger, Repository: set.Repository, CreatedBy: a.Name, StartedAt: t}
	if trigger == "schedule" {
		params.ScheduledAt = &t
	}
	row, err := c.store.StartControlPlaneBackup(ctx, params)
	if err != nil {
		c.claims.Release(claims.ControlPlane)
		return store.ControlPlaneBackup{}, err
	}
	return row, nil
}

func (c *Core) runControlPlaneBackup(ctx context.Context, row store.ControlPlaneBackup) {
	defer c.backupSched.Kick()
	res, err := c.controlPlaneJob(ctx, row)
	c.claims.Release(claims.ControlPlane)
	if ctx.Err() != nil {
		return
	}
	fin := store.FinishControlPlaneBackupParams{Status: string(apitypes.BackupSucceeded), FinishedAt: new(now())}
	if err != nil {
		fin.Status, fin.Error = string(apitypes.BackupFailed), err.Error()
		c.audit(ctx, System, "backup.failed", nil, nil, "control plane", fmt.Sprintf("control plane backup failed: %v", err))
		c.alerting.Signal(ctx, alerts.Signal{
			Key: controlPlaneAlertKey, Kind: apitypes.AlertBackupFailed, Severity: apitypes.SeverityWarning,
			Title:   "Control plane backup failed",
			Message: fmt.Sprintf("The control plane's backup failed: %s. Without one, losing this server loses the platform's state; run one by hand once the cause is fixed.", err),
			Command: "dock backup run --control-plane",
		})
	} else {
		c.alerting.Signal(ctx, alerts.Signal{Key: controlPlaneAlertKey, Resolve: true})
		fin.SnapshotID, fin.SizeBytes = res.SnapshotID, res.Bytes
		short := res.SnapshotID[:min(8, len(res.SnapshotID))]
		c.audit(ctx, System, "backup.succeeded", nil, nil, "control plane",
			fmt.Sprintf("control plane backup: snapshot %s, %s, to %s", short, humanBytes(res.Bytes), restic.Label(row.Repository)))
	}
	if err := c.store.FinishControlPlaneBackup(ctx, fin); err != nil {
		c.log.Error("record control plane backup", "err", err)
	}
}

func (c *Core) controlPlaneJob(ctx context.Context, row store.ControlPlaneBackup) (restic.Result, error) {
	set, err := c.backupSettings(ctx)
	if err != nil {
		return restic.Result{}, err
	}
	if set.Repository != row.Repository {
		return restic.Result{}, errors.New("the backup repository changed after this backup started; run it again")
	}
	repo, err := c.repoOf(ctx, set)
	if err != nil {
		return restic.Result{}, err
	}
	pr, pw := io.Pipe()
	written := make(chan error, 1)
	go func() {
		_, err := cpbackup.Write(ctx, pw, cpbackup.Source{
			DataDir: c.cfg.DataDir, ConfigPath: c.configPath,
			Snapshot: func(ctx context.Context, dst string) (store.SnapshotInfo, error) {
				return store.Snapshot(ctx, c.store.DB, dst)
			},
			Analytics: c.analyticsSnapshot,
			Warn: func(msg string, err error) {
				c.log.Warn("control plane backup: "+msg, "err", err)
			},
		})
		_ = pw.CloseWithError(err)
		written <- err
	}()
	spec := node.JobSpec{
		Name: fmt.Sprintf("dock_control_plane_backup_%d", now().UnixNano()), Image: c.cfg.Backup.ResticImage,
		Labels: node.Labels{ControlPlane: c.install},
		Env:    restic.ControlPlaneEnv(repo, restic.Retention{Daily: int(set.KeepDaily), Weekly: int(set.KeepWeekly), Monthly: int(set.KeepMonthly)}),
		Script: restic.ControlPlaneScript(), Stdin: pr,
	}
	out, jobErr := c.jobrun.Backup(ctx, c.localID, c.rt, repo, spec)
	_ = pr.CloseWithError(errJobEnded)
	if werr := <-written; werr != nil && !errors.Is(werr, errJobEnded) {
		return restic.Result{}, fmt.Errorf("write the control plane archive: %w", werr)
	}
	if jobErr != nil {
		return restic.Result{}, jobErr
	}
	res, err := restic.ParseBackup(out)
	if err != nil {
		return res, fmt.Errorf("%w%s", err, jobrun.WithOutput(jobrun.Mask(spec.Env, out)))
	}
	return res, nil
}

func (c *Core) controlPlaneBackupDue(ctx context.Context) (time.Time, error) {
	set, err := c.backupSettings(ctx)
	if err != nil {
		return time.Time{}, err
	}
	local, err := c.store.GetServer(ctx, c.localID)
	if err != nil {
		return time.Time{}, err
	}
	since := local.CreatedAt
	row, err := c.store.GetControlPlaneBackup(ctx)
	switch {
	case err == nil && row.ScheduledAt != nil:
		since = later(since, *row.ScheduledAt)
	case err != nil && !store.IsNotFound(err):
		return time.Time{}, err
	}
	return restic.NextDue(int(set.Hour), since, now(), time.Local), nil
}

func (c *Core) controlPlaneBackupPass(ctx context.Context) (time.Time, error) {
	at, err := c.controlPlaneBackupDue(ctx)
	if err != nil || at.After(now()) {
		return at, err
	}
	if c.claims.Busy(claims.ControlPlane) {
		return time.Time{}, nil
	}
	row, err := c.startControlPlaneBackup(ctx, System, "schedule")
	if err != nil {
		return time.Time{}, err
	}
	c.runControlPlaneBackup(ctx, row)
	return c.controlPlaneBackupDue(ctx)
}

func (c *Core) controlPlaneBackups(ctx context.Context) (apitypes.ControlPlaneBackup, error) {
	var out apitypes.ControlPlaneBackup
	row, err := c.store.GetControlPlaneBackup(ctx)
	switch {
	case err == nil:
		run := toControlPlaneRun(row)
		out.Latest = &run
	case !store.IsNotFound(err):
		return out, err
	}
	at, err := c.controlPlaneBackupDue(ctx)
	if err != nil {
		return out, err
	}
	at = later(at, now()).In(time.Local)
	out.NextAt = &at
	return out, nil
}

// Restored is how a control plane was restored on this server (`dock admin
// restore`), for AfterRestore.
type Restored struct {
	// From describes the archive, for the audit log.
	From string
	// OldServerBecomesNode: the old server keeps its environments and
	// waits to join again as a node under its name.
	OldServerBecomesNode bool
	// NodeKey is the key fingerprint this server had as a node of this
	// control plane; "" for a fresh server. Its server becomes the local
	// one with the environments on it, and the old server becomes a node.
	NodeKey string
}

// AfterRestore prepares a database just restored on a new server (`dock
// admin restore`, ADR 0021), before its first start. The control plane
// backup that was running when the archive was taken never finished
// here, so it is dropped. Unless this server takes the old one's place,
// the old server stops being the local one: `dock server add <name>`
// joins it again, and this server is the node it was, or registers at the
// next start. It returns that old server's name ("" when replaced).
func AfterRestore(ctx context.Context, st *store.Store, r Restored) (string, error) {
	var old string
	err := st.Tx(ctx, func(q *store.Queries) error {
		if err := q.ForgetRunningControlPlaneBackup(ctx); err != nil {
			return err
		}
		summary := "restored the control plane from " + r.From + "; this server took the old one's place"
		if r.OldServerBecomesNode || r.NodeKey != "" {
			srv, err := q.DetachLocalServer(ctx, new(now()))
			if err != nil {
				return fmt.Errorf("detach the old server: %w", err)
			}
			old = srv.Name
			summary = "restored the control plane from " + r.From + "; server " + old + " waits to join as a node"
		}
		if r.NodeKey != "" {
			node, err := q.GetServerByFingerprint(ctx, r.NodeKey)
			if store.IsNotFound(err) {
				return errors.New("this server is a node, but not one the backup knows; take a new backup of the control plane it belongs to, or remove Dock here first (install.sh --uninstall)")
			}
			if err != nil {
				return err
			}
			if _, err := q.AdoptNodeAsLocal(ctx, node.ID); err != nil {
				return fmt.Errorf("make node %s the control plane's server: %w", node.Name, err)
			}
			summary += "; node " + node.Name + " runs it"
		}
		_, err := q.AddAuditEvent(ctx, store.AddAuditEventParams{
			Actor: System.Name, ActorKind: System.Kind, Action: "control_plane.restore", Target: "control plane",
			Summary: summary, CreatedAt: now(),
		})
		return err
	})
	return old, err
}

func toControlPlaneRun(r store.ControlPlaneBackup) apitypes.ControlPlaneBackupRun {
	return apitypes.ControlPlaneBackupRun{
		Trigger: r.Trigger, Status: apitypes.BackupStatus(r.Status), Snapshot: r.SnapshotID, SizeBytes: r.SizeBytes,
		Repository: restic.Label(r.Repository), OffBox: r.Repository != "", Error: r.Error, CreatedBy: r.CreatedBy,
		StartedAt: r.StartedAt, FinishedAt: r.FinishedAt,
	}
}
