package core

import (
	"context"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/backupcheck"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/restic"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Checked backups (ADR 0096): the weekly repository checks are in
// internal/core/backupcheck, the restore drills in backups_drill.go.

type backupCheckHost struct{ c *Core }

var _ backupcheck.Host = backupCheckHost{}

func (h backupCheckHost) Settings(ctx context.Context) (store.BackupSetting, error) {
	return h.c.backupSettings(ctx)
}

func (h backupCheckHost) Repo(ctx context.Context, set store.BackupSetting) (restic.Repo, error) {
	return h.c.repoOf(ctx, set)
}

func (h backupCheckHost) Runtime(serverID int64) node.Runtime { return h.c.connected(serverID) }

func (h backupCheckHost) Audit(ctx context.Context, action, summary string) {
	h.c.audit(ctx, System, action, nil, nil, "backups", summary)
}

func (c *Core) verifyDue(last *store.BackupCheck, hour int) time.Time {
	return backupcheck.Due(last, hour, c.backups.started, time.Local)
}

func (c *Core) verifyPass(ctx context.Context) (time.Time, error) {
	moving := c.claims.Moving()
	c.backupChecks.RunQueued(ctx)
	set, err := c.backupSettings(ctx)
	if err != nil || moving || !set.Verify {
		return time.Time{}, err
	}
	next, err := c.backupChecks.Pass(ctx, set)
	if err != nil {
		return time.Time{}, err
	}
	drills, err := c.drillPass(ctx, set, false)
	return sooner(next, drills), err
}

func (c *Core) withBackupChecks(ctx context.Context, a Actor, out *apitypes.BackupSettings, s store.BackupSetting) error {
	if !a.Operator {
		return nil
	}
	checks, next, err := c.backupChecks.Summary(ctx, s)
	out.Checks, out.NextCheckAt = append(out.Checks, checks...), next
	return err
}

func (c *Core) withServiceChecks(ctx context.Context, ss svcScope, set store.BackupSetting, out *apitypes.ServiceBackups) error {
	var err error
	if out.Check, out.NextCheckAt, err = c.backupChecks.OfService(ctx, ss.env.ServerID, set); err != nil {
		return err
	}
	if out.Restorable {
		if out.Drill, err = c.latestDrill(ctx, ss); err != nil {
			return err
		}
	}
	return nil
}

// UpdateBackupChecks turns the weekly repository checks and restore
// drills on or off (operators). Turning them off closes the open alerts
// of failed repository checks, which nothing would resolve otherwise.
func (c *Core) UpdateBackupChecks(ctx context.Context, a Actor, req apitypes.UpdateBackupChecksRequest) (apitypes.BackupSettings, error) {
	if err := a.requirePlatform(BackupsManage, "changing the backup checks"); err != nil {
		return apitypes.BackupSettings{}, err
	}
	if req.Enabled == nil {
		return apitypes.BackupSettings{}, invalid("set enabled to true or false")
	}

	set, err := c.backupSettings(ctx)
	if err != nil {
		return apitypes.BackupSettings{}, err
	}
	if _, err := c.repoOf(ctx, set); err != nil {
		return apitypes.BackupSettings{}, err
	}
	if err := c.store.SetBackupVerify(ctx, store.SetBackupVerifyParams{Verify: *req.Enabled, UpdatedAt: now(), UpdatedBy: a.Name}); err != nil {
		return apitypes.BackupSettings{}, err
	}
	summary := "turned the weekly backup checks and restore drills on"
	if !*req.Enabled {
		summary = "turned the weekly backup checks and restore drills off"
		if err := c.backupChecks.ResolveAlerts(ctx); err != nil {
			return apitypes.BackupSettings{}, err
		}
	}
	c.audit(ctx, a.platform(), "backup.configure", nil, nil, "backups", summary)
	c.backupSched.Kick()
	return c.GetBackupSettings(ctx, a, false)
}

// RunBackupChecks starts a check of every repository now (operators):
// each is recorded as running at once and run by the backup scheduler's
// next pass, which this wakes, so checks run one at a time and never
// beside a scheduled backup. The answer is the settings; their Checks
// show each check running, then finished. Repositories on offline
// servers and ones already being checked are left out.
func (c *Core) RunBackupChecks(ctx context.Context, a Actor) (apitypes.BackupSettings, error) {
	if err := a.requirePlatform(BackupsManage, "checking the backups"); err != nil {
		return apitypes.BackupSettings{}, err
	}
	if c.claims.Moving() {
		return apitypes.BackupSettings{}, conflict("the backups are moving to other storage; check them once the move finishes")
	}
	set, err := c.backupSettings(ctx)
	if err != nil {
		return apitypes.BackupSettings{}, err
	}
	if err := c.backupChecks.Queue(ctx, set); err != nil {
		return apitypes.BackupSettings{}, err
	}
	c.audit(ctx, a.platform(), "backup.check", nil, nil, "backups", "started a check of the backups")
	c.backupSched.Kick()
	return c.GetBackupSettings(ctx, a, false)
}
