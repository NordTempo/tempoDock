package core

import (
	"context"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/backupsched"
	"github.com/NordTempo/tempoDock/internal/store"
)

type backupSchedHost struct{ c *Core }

var _ backupsched.Host = backupSchedHost{}

func (h backupSchedHost) Settings(ctx context.Context) (store.BackupSetting, error) {
	return h.c.backupSettings(ctx)
}

func (h backupSchedHost) Online(serverID int64) bool { return h.c.online(serverID) }

// UpdateBackupSchedule turns a service's scheduled backups on or off or
// moves them to another hour.
func (c *Core) UpdateBackupSchedule(ctx context.Context, a Actor, ref ServiceRef, req apitypes.UpdateBackupScheduleRequest) (apitypes.ServiceBackups, error) {
	// Backups are the platform's (ADR 0027): operators set schedules.
	if err := a.requirePlatform(BackupsManage, "changing a backup schedule"); err != nil {
		return apitypes.ServiceBackups{}, err
	}

	ss, err := c.loadService(ctx, a.OrgID, ref)
	if err != nil {
		return apitypes.ServiceBackups{}, err
	}
	if err := a.checkLock(ss.envScope, "changing a backup schedule"); err != nil {
		return apitypes.ServiceBackups{}, err
	}
	if _, _, err := c.backupRun.Kind(ctx, ss.public()); err != nil {
		return apitypes.ServiceBackups{}, err
	}
	summary, err := c.backupSched.SetSchedule(ctx, ss.svc.ID, req)
	if err != nil {
		return apitypes.ServiceBackups{}, err
	}
	c.audit(ctx, a, "backup.schedule", &ss.project, &ss.env, ss.String(), summary)
	c.backupSched.Kick()
	return c.serviceBackups(ctx, ss)
}

// scheduleBackups runs the backup scheduler (internal/core/backupsched).
// The control plane's own daily backup (ADR 0021) keeps its timer armed
// once a day even with no stateful services. Services on offline servers
// are skipped; their server reconnecting kicks a pass that runs what is
// overdue. The weekly repository checks and restore drills (ADR 0096)
// ride on the same pass. As it starts it finishes the restores into a
// new service that the last daemon left running (restore.Service.FinishCut).
func (c *Core) scheduleBackups() {
	defer c.wg.Done()

	_, _ = caught(c.log, "archiving the targets of restores a restart cut short", func() (struct{}, error) {
		c.restores.FinishCut(c.ctx)
		return struct{}{}, nil
	})
	c.backupSched.Run(c.ctx, func(ctx context.Context) (time.Time, error) {
		return caught(c.log, "a pass of the backup scheduler", func() (time.Time, error) { return c.backupPass(ctx) })
	})
}

// backupPass deletes snapshots past their age, runs every scheduled
// backup that is due, the services' and then the control plane's own
// (ADR 0021), then the weekly repository checks and restore drills that
// are due (ADR 0096), and returns when the next of any of them is due
// (zero: none scheduled). In recovery mode (ADR 0098) it does nothing:
// ending the mode kicks the scheduler.
func (c *Core) backupPass(ctx context.Context) (time.Time, error) {
	if c.Recovering() {
		return time.Time{}, nil
	}
	c.pruneExpiredSnapshots(ctx) // ADR 0047: rides on this pass, at least daily
	next, err := c.backupSched.RunDue(ctx, c.scheduledBackup)
	if err != nil {
		return next, err
	}
	cp, err := c.controlPlaneBackupPass(ctx)
	next = sooner(next, cp)
	if err != nil {
		return next, err
	}
	// The weekly checks and drills (ADR 0096) come last, so they never
	// hold a backup back.
	checks, err := c.verifyPass(ctx)
	return sooner(next, checks), err
}

func sooner(a, b time.Time) time.Time {
	if a.IsZero() || (!b.IsZero() && b.Before(a)) {
		return b
	}
	return a
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func (c *Core) scheduledBackup(ctx context.Context, serviceID int64) {
	ss, err := c.scopeOf(ctx, serviceID)
	if err != nil {
		c.log.Warn("scheduled backup", "service", serviceID, "err", err)
		return
	}
	row, err := c.backupRun.Start(ctx, ss.public(), System.Name, "schedule")
	if err != nil {
		c.log.Warn("scheduled backup", "service", ss.String(), "err", err)
		return
	}
	c.backupRun.Run(ctx, ss.public(), row)
	c.pitr.ScheduledBase(ctx, ss.public())
}
