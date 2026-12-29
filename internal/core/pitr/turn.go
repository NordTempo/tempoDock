package pitr

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/alerts"
	"github.com/NordTempo/tempoDock/internal/core/dbtemplates"
	"github.com/NordTempo/tempoDock/internal/core/scope"
	"github.com/NordTempo/tempoDock/internal/store"
)

// finishOff finishes turning a database off, now that nothing archives
// any more: its restart without archiving is live, or its old container
// stopped and the restart failed, or nothing had to restart. Until then
// the old container still archives, and at shutdown Postgres hands over
// its last segment, which holds the commits of the last minute. Only now
// the row says off and the archiver goes (ADR 0093). A row that can't be
// written off is tried again a few times, then the last error is
// returned: the turn-off stays finishing (the page says off, the row and
// the archiver stay) and turning it off again (SetPITR) tries again. A
// no-op for any other database, and when it was turned on again since.
func (s *Service) finishOff(ctx context.Context, svc scope.Service) error {
	delay := OffRetryDelay
	for attempt := 1; ; attempt++ {
		err := s.tryOff(ctx, svc)
		if err == nil {
			return nil
		}
		s.d.Log.Error("turn off point-in-time restore", "service", svc.String(), "attempt", attempt, "err", err)
		if attempt == offAttempts {
			return err
		}
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return err
		}
		delay *= 2
	}
}

const offAttempts = 6

const undoTimeout = time.Minute

// OffRetryDelay is the wait before recording a turn-off is tried again; it
// doubles each time.
var OffRetryDelay = 100 * time.Millisecond

func (s *Service) tryOff(ctx context.Context, svc scope.Service) error {
	defer s.HoldTurn(svc.Svc.ID)()
	if !s.Leaving(svc.Svc.ID) {
		return nil
	}
	if err := s.recordOff(ctx, svc); err != nil {
		s.SetUnrecorded(svc.Svc.ID)
		return err
	}
	s.SetLeaving(svc.Svc.ID, false)
	return nil
}

func (s *Service) recordOff(ctx context.Context, svc scope.Service) error {
	row, err := s.d.Store.GetPITR(ctx, svc.Svc.ID)
	switch {
	case err == nil && row.Enabled:
		if err := s.d.Store.UpsertPITR(ctx, store.UpsertPITRParams{
			ServiceID: row.ServiceID, Enabled: false, Days: row.Days, Generation: row.Generation, ServerID: row.ServerID,
			UpdatedBy: row.UpdatedBy, UpdatedAt: now(),
		}); err != nil {
			return err
		}
	case err != nil && !store.IsNotFound(err):
		return err
	}
	s.removeArchiver(ctx, svc)
	s.d.Alerts.Signal(ctx, alerts.Signal{Key: AlertKey(svc), Resolve: true})
	s.d.Alerts.Signal(ctx, alerts.Signal{Key: TwiceKey(svc), Resolve: true})
	return nil
}

// OffFailed settles a turn-off whose restart release failed
// (ADR 0093), before the failed deploy brings the old release back. With
// the old container stopped, the turn-off stands: Postgres handed over
// its last segment as it stopped, and whatever starts next starts without
// archiving. With the old container still running (the release failed
// before stopping it, or couldn't stop it), it still archives, and
// removing its archiver would leave Postgres keeping every WAL file on
// the database's disk: point-in-time restore stays on, unbroken, and the
// audit log says the turn-off failed.
func (s *Service) OffFailed(ctx context.Context, svc scope.Service, rel store.Release, oldStopped bool) {
	if oldStopped {
		_ = s.finishOff(ctx, svc)
		return
	}
	unlock := s.HoldTurn(svc.Svc.ID)
	if !s.TakeLeaving(svc.Svc.ID) {
		unlock()
		return
	}
	s.SetOn(svc.Svc.ID, true)
	unlock()
	s.d.Host.Audit(ctx, "backup.pitr", svc, fmt.Sprintf(
		"point-in-time restore of %s stays on: release %d, the restart that turns it off, failed before %s stopped, so it still archives; turn it off again once what failed the release is fixed",
		svc.Svc.Name, rel.Number, svc.Svc.Name))
}

// onFailed settles a turn-on whose restart release failed, before
// the failed deploy brings the old release back, as OffFailed
// does a turn-off. With the old container stopped, the turn-on stands:
// the old release comes back in a container that archives. With it still
// running, nothing ever archived: point-in-time restore goes back off,
// its row as it was stored before the turn-on (off, or none) and its
// archiver removed, and the audit log says the turn-on failed.
func (s *Service) onFailed(ctx context.Context, svc scope.Service, rel store.Release, oldStopped bool, was store.Pitr, existed bool) {
	if oldStopped {
		return
	}
	unlock := s.HoldTurn(svc.Svc.ID)
	s.SetOn(svc.Svc.ID, false)
	was.Enabled = false
	err := s.undoTurn(ctx, svc, was, existed, true)
	unlock()
	s.d.Alerts.Signal(ctx, alerts.Signal{Key: AlertKey(svc), Resolve: true})
	msg := fmt.Sprintf(
		"point-in-time restore of %s stays off: release %d, the restart that turns it on, failed before %s stopped, so it never archived; turn it on again once what failed the release is fixed",
		svc.Svc.Name, rel.Number, svc.Svc.Name)
	if err != nil {
		msg += "; " + err.Error()
	}
	s.d.Host.Audit(ctx, "backup.pitr", svc, msg)
}

// undoTurn puts back what a turn whose restart couldn't start changed,
// or a turn-on whose restart failed before the old container stopped:
// the row as it was stored (none if there was none) and, turning on, the
// archiver. It runs to the end even when ctx, the request's, ended.
func (s *Service) undoTurn(ctx context.Context, svc scope.Service, was store.Pitr, existed, turnOn bool) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), undoTimeout)
	defer cancel()
	var archiver error
	if turnOn && was.Enabled {
		archiver = s.ensureArchiver(ctx, svc, was)
	} else if turnOn {
		s.removeArchiver(ctx, svc)
	}
	var row error
	if existed {
		row = s.d.Store.UpsertPITR(ctx, store.UpsertPITRParams{
			ServiceID: was.ServiceID, Enabled: was.Enabled, Days: was.Days, Generation: was.Generation, ServerID: was.ServerID,
			UpdatedBy: was.UpdatedBy, UpdatedAt: was.UpdatedAt,
		})
	} else {
		row = s.d.Store.DeletePITR(ctx, svc.Svc.ID)
	}
	if err := errors.Join(archiver, row); err != nil {
		s.d.Log.Error("put point-in-time restore back after a refused turn", "service", svc.String(), "err", err)
		return fmt.Errorf("putting point-in-time restore back as it was failed too: %w", err)
	}
	return nil
}

// Active follows a database's release going live: off when it
// is the restart that turns point-in-time restore off, archives when its
// container archives. One that archives keeps its archiver running and
// gets its archive generation's first base backup; one that doesn't
// takes none, even when it was turned on since: the restart that turns
// it on starts a container that archives, and takes it then.
func (s *Service) Active(ctx context.Context, svc scope.Service, off, archives bool) {
	if !archives || !s.On(svc.Svc.ID) {
		if off {
			_ = s.finishOff(ctx, svc)
		}
		return
	}
	_, on, err := s.KeepArchiver(ctx, svc)
	if err != nil {
		s.d.Log.Warn("start the WAL archiver", "service", svc.String(), "err", err)
		s.d.Alerts.Signal(ctx, alert(svc, "its archiver couldn't start: "+err.Error()))
		return
	}
	if !on {
		return
	}
	if !s.HoldFirstBase(svc.Svc.ID) {
		return
	}
	s.d.Go("the first base backup", func() {
		for {
			s.d.Safely("the first base backup", func() { s.firstBase(s.d.Ctx, svc.Svc.ID) })
			if !s.ReleaseFirstBase(svc.Svc.ID) {
				return
			}
		}
	})
}

// Moved starts a new archive generation for each database with
// point-in-time restore on, once the backups moved. Its first base
// backup comes now when its live container archives, or else from the
// turn-on's restart once that is live in a container that archives.
func (s *Service) Moved(ctx context.Context) {
	if err := s.d.Store.DetachBaseBackupsWAL(ctx); err != nil {
		s.d.Log.Warn("detach base backups from their WAL", "err", err)
	}
	rows, err := s.d.Store.ListPITR(ctx)
	if err != nil {
		s.d.Log.Warn("point-in-time restore after a move", "err", err)
		return
	}
	for _, r := range rows {
		if !r.Enabled {
			continue
		}
		svc, err := s.d.Host.Service(ctx, r.ServiceID)
		if err != nil {
			continue
		}
		if err := s.Renew(ctx, svc); err != nil {
			s.d.Log.Warn("point-in-time restore after a move", "service", svc.String(), "err", err)
			continue
		}
		s.Active(ctx, svc, false, true)
	}
}

// Renew starts a new archive generation for svc when it has point-in-time
// restore on: what it archives next doesn't follow on what it did before.
// Call it once the database is stopped and before other data is put under
// it, then Active; on an error keep the data as it is. An archiver that
// can't move goes, and the database keeps its WAL until Active starts one.
func (s *Service) Renew(ctx context.Context, svc scope.Service) error {
	if err := s.ArchiveInto(ctx, svc, NewGeneration()); err != nil {
		return err
	}
	s.d.Alerts.Signal(ctx, alerts.Signal{Key: TwiceKey(svc), Resolve: true})
	return nil
}

// ArchiveInto makes generation the one svc archives into when it has
// point-in-time restore on: Renew's, or the one from before it once the
// data that belongs to it is back.
func (s *Service) ArchiveInto(ctx context.Context, svc scope.Service, generation string) error {
	if !s.On(svc.Svc.ID) {
		return nil
	}
	if err := s.d.Store.SetPITRGeneration(ctx, store.SetPITRGenerationParams{Generation: generation, ServiceID: svc.Svc.ID}); err != nil {
		return fmt.Errorf("set the point-in-time archive: %w", err)
	}
	s.SetEnded(svc.Svc.ID, nil)
	if _, _, err := s.KeepArchiver(ctx, svc); err != nil {
		s.d.Log.Warn("move the WAL archiver to another generation", "service", svc.String(), "err", err)
		s.removeArchiver(ctx, svc)
	}
	return nil
}

// Load reads which databases have point-in-time restore on and starts
// their archivers.
func (s *Service) Load(ctx context.Context) error {
	rows, err := s.d.Store.ListPITR(ctx)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if r.Enabled {
			s.SetOn(r.ServiceID, true)
		}
	}
	if len(rows) == 0 {
		return nil
	}
	s.d.Go("starting the WAL archivers", func() {
		for _, r := range rows {
			s.d.Safely("starting a WAL archiver", func() {
				svc, err := s.d.Host.Service(s.d.Ctx, r.ServiceID)
				if err != nil {
					return
				}
				switch {
				case !r.Enabled || svc.Svc.ArchivedAt != nil:
					s.removeArchiver(s.d.Ctx, svc)
				case s.online(svc.Env.ServerID):
					if _, _, err := s.KeepArchiver(s.d.Ctx, svc); err != nil {
						s.d.Log.Warn("start the WAL archiver", "service", svc.String(), "err", err)
					}
				}
			})
		}
	})
	return nil
}

// Archived turns off an archived service's point-in-time restore.
func (s *Service) Archived(ctx context.Context, svc scope.Service) {
	s.SetEnded(svc.Svc.ID, nil)
	unlock := s.HoldTurn(svc.Svc.ID)
	if !s.On(svc.Svc.ID) && !s.Leaving(svc.Svc.ID) {
		unlock()
		return
	}
	s.SetOn(svc.Svc.ID, false)
	s.SetLeaving(svc.Svc.ID, true)
	unlock()
	if err := s.finishOff(ctx, svc); err != nil {
		s.removeArchiver(ctx, svc)
	}
}

func (s *Service) online(serverID int64) bool {
	_, err := s.d.Host.Runtime(serverID)
	return err == nil
}

func unavailable(svc scope.Service, set store.BackupSetting) string {
	t, ok := dbtemplates.Of(svc.Svc)
	switch {
	case !ok || t.Database != apitypes.DatabasePostgres:
		return "point-in-time restore is for Postgres template databases"
	case set.StorageID == nil:
		return "backups are kept on each server, not off-box; move them to a storage connection first (`dock backup move --storage NAME`)"
	case !RunsPostgres(svc.Svc.StartCommand):
		return "the start command doesn't run docker-entrypoint.sh postgres, so Dock can't add the archive settings to it"
	}
	return ""
}
