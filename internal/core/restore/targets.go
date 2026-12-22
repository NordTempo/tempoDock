package restore

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/alerts"
	"github.com/NordTempo/tempoDock/internal/core/scope"
	"github.com/NordTempo/tempoDock/internal/datapanel"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Restore targets (ADR 0095, part 3). A restore into a new service makes
// the service at once and loads it in the background, so until its
// restore succeeded the service doesn't hold the data: nothing may switch
// to it. Whether a service is such a target is read from the restore row
// that names it (a backup's or to a time's restored_to, a snapshot
// restore's to_service_id), never stored on the service. A failed restore
// archives its target under another name, so the name is free for the
// next try, and raises an alert on the service restored from.

// DrillSuffix ends the name of a restore drill's throwaway service.
const DrillSuffix = "-drill"

// Into is a restore into a new service: a backup's or to a time, or with
// Snapshot a volume snapshot's.
type Into struct {
	ID       int64
	Snapshot bool
}

// String names the restore as its list does.
func (r Into) String() string {
	if r.Snapshot {
		return fmt.Sprintf("snapshot restore %d", r.ID)
	}
	return fmt.Sprintf("restore %d", r.ID)
}

func (r Into) watch() string {
	if r.Snapshot {
		return "`dock volume snapshot list`"
	}
	return "`dock backup list`"
}

// FailedName is what the restore's target, name, is called once it failed.
func (r Into) FailedName(name string) string {
	suffix := fmt.Sprintf("-failed-%d", r.ID)
	if r.Snapshot {
		suffix = fmt.Sprintf("-failed-s%d", r.ID)
	}
	const maxName = 32
	if len(name)+len(suffix) > maxName {
		name = strings.TrimRight(name[:maxName-len(suffix)], "-")
	}
	return name + suffix
}

// into is the newest restore that made serviceID; ok is false when none did.
func (s *Service) into(ctx context.Context, serviceID int64) (r Into, status apitypes.BackupStatus, ok bool, err error) {
	b, berr := s.d.Store.GetRestoreInto(ctx, &serviceID)
	if berr != nil && !store.IsNotFound(berr) {
		return Into{}, "", false, berr
	}
	snap, serr := s.d.Store.GetSnapshotRestoreInto(ctx, serviceID)
	if serr != nil && !store.IsNotFound(serr) {
		return Into{}, "", false, serr
	}
	switch {
	case berr != nil && serr != nil:
		return Into{}, "", false, nil
	case serr != nil || (berr == nil && !b.StartedAt.Before(snap.StartedAt)):
		return Into{ID: b.ID}, apitypes.BackupStatus(b.Status), true, nil
	}
	return Into{ID: snap.ID, Snapshot: true}, apitypes.BackupStatus(snap.Status), true, nil
}

// Holds refuses svc when it is the target of a restore that still runs or
// failed: it doesn't hold the data.
func (s *Service) Holds(ctx context.Context, svc scope.Service) error {
	r, status, ok, err := s.into(ctx, svc.Svc.ID)
	if err != nil || !ok {
		return err
	}
	switch status {
	case apitypes.BackupRunning:
		return datapanel.Errorf(apitypes.CodeConflict, "%s is still being restored (%s); switch once it finishes (%s shows it)", svc, r, r.watch())
	case apitypes.BackupFailed:
		return invalid("%s's restore failed (%s), so it doesn't hold the data; restore again and switch to that one", svc, r)
	default:
		return nil
	}
}

// Failed archives toID, the target restore r of from didn't fill, under
// its FailedName and raises an alert on from. It says what became of the
// target, to end a sentence with: empty when it is as it was.
func (s *Service) Failed(ctx context.Context, from scope.Service, toID int64, r Into, cause error) string {
	to, err := s.d.Host.Service(ctx, toID)
	if err != nil {
		s.d.Log.Error("load a failed restore's target", "service", toID, "err", err)
		return ""
	}
	// A restore drill's throwaway service is the drill's (ADR 0096): it
	// removes it for good and raises its own alert.
	if !r.Snapshot && to.Svc.Name == from.Svc.Name+DrillSuffix {
		if run, err := s.d.Store.GetDrillRestore(ctx, store.GetDrillRestoreParams{ServiceID: from.Svc.ID, RestoredTo: &toID}); err == nil && run.CreatedBy == s.d.System {
			return ""
		}
	}
	name := r.FailedName(to.Svc.Name)
	state, kept := "", ""
	switch archived, err := s.d.Host.Archive(ctx, to, name); {
	case err != nil:
		s.d.Log.Error("archive a failed restore's target", "service", to.String(), "err", err)
	case archived:
		state, kept = " and is archived as "+name, "; it is archived as "+name+" for a look, and its name is free to restore again"
	default:
		state, kept = " and is now named "+name, "; it is deploying, so it is now named "+name+", and its old name is free to restore again"
	}
	s.d.Alerts.Signal(ctx, failedAlert(from, r, to.Svc.Name, state, cause.Error()))
	return kept
}

// Succeeded resolves the alert Failed raised on from.
func (s *Service) Succeeded(ctx context.Context, from scope.Service) {
	s.d.Alerts.Signal(ctx, alerts.Signal{Key: alertKey(from), Resolve: true})
}

type cutRestore struct {
	from, to int64
	r        Into
}

// Cut notes that a restart cut short restore r of service from into to;
// FinishCut ends it.
func (s *Service) Cut(from, to int64, r Into) {
	s.mu.Lock()
	s.cut = append(s.cut, cutRestore{from: from, to: to, r: r})
	s.mu.Unlock()
}

// FinishCut ends the restores noted with Cut as failed ones.
func (s *Service) FinishCut(ctx context.Context) {
	s.mu.Lock()
	cut := s.cut
	s.cut = nil
	s.mu.Unlock()
	cause := errors.New("the daemon restarted while it was running")
	for _, cr := range cut {
		if ctx.Err() != nil {
			return
		}
		from, err := s.d.Host.Service(ctx, cr.from)
		if err != nil {
			s.d.Log.Error("load the service a cut-short restore read", "service", cr.from, "err", err)
			continue
		}
		to, err := s.d.Store.GetService(ctx, cr.to)
		if err != nil {
			s.d.Log.Error("load a cut-short restore's target", "service", cr.to, "err", err)
			continue
		}
		kept := s.Failed(ctx, from, cr.to, cr.r, cause)
		if kept == "" {
			continue
		}
		action := "backup.restore_failed"
		if cr.r.Snapshot {
			action = "snapshot.restore_failed"
		}
		s.d.Host.Audit(ctx, action, from, fmt.Sprintf("%s into %s was cut short by a daemon restart%s", upperFirst(cr.r.String()), to.Name, kept))
	}
}

func alertKey(from scope.Service) string {
	return "restore:service:" + strconv.FormatInt(from.Svc.ID, 10)
}

func failedAlert(from scope.Service, r Into, was, state, reason string) alerts.Signal {
	p, e, s := from.Project.Name, from.Env.Name, from.Svc.Name
	out := alerts.Signal{
		Key: alertKey(from), ServiceID: from.Svc.ID, ProjectID: from.Project.ID,
		Kind: apitypes.AlertBackupFailed, Severity: apitypes.SeverityWarning,
		Title: "Restore of " + from.String() + " failed",
		Message: fmt.Sprintf("%s into %s failed: %s. %s doesn't hold the data%s; restore again.",
			upperFirst(r.String()), was, strings.TrimRight(strings.TrimSpace(reason), ".:; "), was, state),
		Command: "dock volume snapshot list " + from.Flags(),
		Project: p, Environment: e, Service: s,
	}
	if !r.Snapshot {
		out.Command = fmt.Sprintf("dock backup log %d %s", r.ID, from.Flags())
		out.Target = &apitypes.AlertTarget{Backup: r.ID}
	}
	return out
}

func upperFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
