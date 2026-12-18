// Package backupsched is the backup scheduler (ADR 0019): one goroutine
// and one timer. Each pass runs what is due, one at a time, then sleeps
// until the next thing is due or until kicked: a schedule or the
// settings changed, a release went active, a server reconnected, a
// backup finished. It decides when each service's daily backup is due;
// core runs the backups and everything else that rides on a pass.
//
// Core authorizes and audits; a Service never sees an Actor.
package backupsched

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/claims"
	"github.com/NordTempo/tempoDock/internal/datapanel"
	"github.com/NordTempo/tempoDock/internal/restic"
	"github.com/NordTempo/tempoDock/internal/store"
)

const retry = 10 * time.Minute

// recentRuns is how many of a service's latest runs are searched for its
// last scheduled backup.
const recentRuns = 50

// Host is what a Service needs from the rest of Dock.
type Host interface {
	// Settings are the platform's backup settings.
	Settings(ctx context.Context) (store.BackupSetting, error)
	// Online reports whether a server is connected.
	Online(serverID int64) bool
}

// Deps is what New needs.
type Deps struct {
	Store  *store.Store
	Log    *slog.Logger
	Host   Host
	Claims *claims.Set
}

// Service schedules the backups. Build it with New.
type Service struct {
	d    Deps
	kick chan struct{}
}

// New returns a Service that is not running yet; Run runs it.
func New(d Deps) *Service { return &Service{d: d, kick: make(chan struct{}, 1)} }

// Kick wakes the scheduler for a pass now. It never blocks.
func (s *Service) Kick() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// Run loops until ctx ends: it calls pass, then sleeps until the time
// pass returns (zero: until kicked), or 10 minutes after an error.
func (s *Service) Run(ctx context.Context, pass func(context.Context) (time.Time, error)) {
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	for {
		next, err := pass(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			s.d.Log.Error("backup scheduler", "err", err)
			next = now().Add(retry)
		}
		var wake <-chan time.Time
		if !next.IsZero() {
			timer.Reset(time.Until(next))
			wake = timer.C
		}
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-s.kick:
			timer.Stop()
		case <-wake:
		}
	}
}

// RunDue calls backUp for each service whose scheduled backup is due,
// one at a time, until none is left that it has not tried in this call,
// and returns when the next falls due (zero: none scheduled).
func (s *Service) RunDue(ctx context.Context, backUp func(ctx context.Context, serviceID int64)) (time.Time, error) {
	tried := map[int64]bool{}
	for ctx.Err() == nil {
		due, next, err := s.Due(ctx)
		due = slices.DeleteFunc(due, func(id int64) bool { return tried[id] })
		if err != nil || len(due) == 0 {
			return next, err
		}
		for _, id := range due {
			if ctx.Err() != nil {
				break
			}
			tried[id] = true
			backUp(ctx, id)
		}
	}
	return time.Time{}, nil
}

// Due lists the services whose scheduled backup is due and that can run
// now (server online, service not claimed), and when the next one not
// yet due falls due.
func (s *Service) Due(ctx context.Context) (due []int64, next time.Time, err error) {
	cands, err := s.d.Store.ListBackupCandidates(ctx)
	if err != nil || len(cands) == 0 {
		return nil, time.Time{}, err
	}
	set, err := s.d.Host.Settings(ctx)
	if err != nil {
		return nil, time.Time{}, err
	}
	latest, err := s.d.Store.ListLatestScheduledBackups(ctx)
	if err != nil {
		return nil, time.Time{}, err
	}
	last := make(map[int64]time.Time, len(latest))
	for _, b := range latest {
		last[b.ServiceID] = b.StartedAt
	}
	n := now()
	for _, cand := range cands {
		if !cand.Enabled {
			continue
		}
		hour := int(set.Hour)
		if cand.Hour != nil {
			hour = int(*cand.Hour)
		}
		at := restic.NextDue(hour, later(cand.CreatedAt, last[cand.ID]), n, time.Local)
		if at.After(n) {
			if next.IsZero() || at.Before(next) {
				next = at
			}
			continue
		}
		if s.d.Host.Online(cand.ServerID) && !s.d.Claims.Busy(cand.ID) {
			due = append(due, cand.ID)
		}
	}
	return due, next, nil
}

// Schedule is svc's backup schedule: on unless turned off, at the
// settings' hour unless it has its own, and when it next runs (nil when
// off or archived).
func (s *Service) Schedule(ctx context.Context, svc store.Service, set store.BackupSetting) (apitypes.BackupSchedule, error) {
	out := apitypes.BackupSchedule{Enabled: true, Hour: int(set.Hour), DefaultHour: true}
	sch, err := s.d.Store.GetBackupSchedule(ctx, svc.ID)
	switch {
	case err == nil:
		out.Enabled = sch.Enabled
		if sch.Hour != nil {
			out.Hour, out.DefaultHour = int(*sch.Hour), false
		}
	case !store.IsNotFound(err):
		return out, err
	}
	if !out.Enabled || svc.ArchivedAt != nil {
		return out, nil
	}
	since := svc.CreatedAt
	rows, err := s.d.Store.ListServiceBackups(ctx, store.ListServiceBackupsParams{ServiceID: svc.ID, Limit: recentRuns})
	if err != nil {
		return out, err
	}
	for _, r := range rows {
		if r.Operation == "backup" && r.Trigger == "schedule" {
			since = later(since, r.StartedAt)
			break
		}
	}
	n := now()
	next := later(restic.NextDue(out.Hour, since, n, time.Local), n).In(time.Local)
	out.NextAt = &next
	return out, nil
}

// SetSchedule applies req to a service's schedule, keeping what req
// leaves out, and returns a summary for the audit log.
func (s *Service) SetSchedule(ctx context.Context, serviceID int64, req apitypes.UpdateBackupScheduleRequest) (string, error) {
	params := store.UpsertBackupScheduleParams{ServiceID: serviceID, Enabled: true}
	if cur, err := s.d.Store.GetBackupSchedule(ctx, serviceID); err == nil {
		params.Enabled, params.Hour = cur.Enabled, cur.Hour
	} else if !store.IsNotFound(err) {
		return "", err
	}
	if req.Enabled != nil {
		params.Enabled = *req.Enabled
	}
	switch {
	case req.DefaultHour && req.Hour != nil:
		return "", datapanel.Errorf(apitypes.CodeValidation, "set hour or default_hour, not both")
	case req.DefaultHour:
		params.Hour = nil
	case req.Hour != nil:
		if *req.Hour < 0 || *req.Hour > 23 {
			return "", datapanel.Errorf(apitypes.CodeValidation, "hour must be between 0 and 23")
		}
		params.Hour = new(int64(*req.Hour))
	}
	if err := s.d.Store.UpsertBackupSchedule(ctx, params); err != nil {
		return "", err
	}
	summary := "turned scheduled backups off"
	if params.Enabled {
		summary = "scheduled daily backups at the install's hour"
		if params.Hour != nil {
			summary = fmt.Sprintf("scheduled daily backups at %02d:00", *params.Hour)
		}
	}
	return summary, nil
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func now() time.Time { return time.Now().UTC() }
