// Package restore restores a service's backups (ADR 0019, 0095): one run is
// a job container that loads a database's dump, or fills volumes, from the
// restic repository, and a row that records it. A backup, or a database as
// it was at a time (StartToTime), goes into a new
// service (IntoNew, IntoCopy) or into the service itself (InPlace).
//
// Core authorizes, makes the service to restore into and starts it; a
// Service never sees an Actor.
package restore

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/alerts"
	"github.com/NordTempo/tempoDock/internal/core/backuprun"
	"github.com/NordTempo/tempoDock/internal/core/claims"
	"github.com/NordTempo/tempoDock/internal/core/dbtemplates"
	"github.com/NordTempo/tempoDock/internal/core/jobrun"
	"github.com/NordTempo/tempoDock/internal/core/scope"
	"github.com/NordTempo/tempoDock/internal/core/volumelocks"
	"github.com/NordTempo/tempoDock/internal/datapanel"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/restic"
	"github.com/NordTempo/tempoDock/internal/store"
)

var now = func() time.Time { return time.Now().UTC() }

// Host is what a Service needs from the rest of Dock.
type Host interface {
	// Runtime is a server's runtime; an error says it is offline. NodeErr is
	// an error of it as Dock reports it.
	Runtime(serverID int64) (node.Runtime, error)
	NodeErr(serverID int64, err error) error
	// Settings are the platform's backup settings, and Repo the
	// repository they name with its keys.
	Settings(ctx context.Context) (store.BackupSetting, error)
	Repo(ctx context.Context, set store.BackupSetting) (restic.Repo, error)
	// Service reads a service as it is now.
	Service(ctx context.Context, id int64) (scope.Service, error)
	// Env are the variables svc runs with, and Postgres the login, port and
	// database of a Postgres; an error says svc isn't running.
	Env(ctx context.Context, svc scope.Service) (map[string]string, error)
	Postgres(ctx context.Context, svc scope.Service) (restic.Source, error)
	// Archive renames svc to name and archives it, unless it is deploying.
	Archive(ctx context.Context, svc scope.Service, name string) (archived bool, err error)
	// DataAccess sets up the data browser's logins in a restored database,
	// and Forget drops what it kept of a service.
	DataAccess(ctx context.Context, serviceID int64)
	Forget(serviceID int64)
	// Audit records what a run did, as the system.
	Audit(ctx context.Context, action string, svc scope.Service, summary string)
}

// Deps is what New needs.
type Deps struct {
	Store  *store.Store
	Log    *slog.Logger
	Host   Host
	Alerts *alerts.Service
	Claims *claims.Set
	Locks  *volumelocks.Locks
	Jobs   *jobrun.Runner
	Runs   *backuprun.Service
	// Install is this control plane's install ID, which labels the jobs.
	Install string
	// ResticImage is the image that fills volumes.
	ResticImage string
	// System is the name the system's own restores are recorded under.
	System string
	// Ctx ends when the daemon stops. Go starts a goroutine the daemon waits
	// for, and Caught runs fn with a panic in it as its error.
	Ctx    context.Context
	Go     func(what string, fn func())
	Caught func(what string, fn func() error) error
}

// Service restores backups. Build it with New.
type Service struct {
	d Deps

	mu  sync.Mutex
	cut []cutRestore
}

// New returns a Service.
func New(d Deps) *Service { return &Service{d: d} }

// Backup is the backup of svc that snapshot, its ID or the first 8
// characters or more, names; an error says why it can't be restored.
func (s *Service) Backup(ctx context.Context, svc scope.Service, snapshot string) (store.Backup, error) {
	snap := strings.TrimSpace(snapshot)
	if len(snap) < 8 {
		return store.Backup{}, invalid("give the snapshot ID or at least its first 8 characters; `dock backup list` shows them")
	}
	from, err := s.d.Store.GetBackupBySnapshot(ctx, store.GetBackupBySnapshotParams{ServiceID: svc.Svc.ID, Prefix: snap})
	if store.IsNotFound(err) {
		return from, datapanel.Errorf(apitypes.CodeNotFound, "%s has no backup with snapshot %s", svc, snap)
	}
	if err != nil {
		return from, err
	}
	if from.Pruned {
		return from, invalid("snapshot %s was removed by retention; pick a newer one", snap)
	}
	if from.Kind == string(apitypes.BackupPITR) {
		return from, invalid("snapshot %s is a base backup of point-in-time restore; restore a time instead (`dock backup restore --to-time`)", snap)
	}
	set, err := s.d.Host.Settings(ctx)
	if err != nil {
		return from, err
	}
	if why := Unreachable(from.Repository, set.Repository); why != "" {
		return from, invalid("backup %s can't be restored here: %s", short(from.SnapshotID), why)
	}
	return from, nil
}

// Unreachable says why a snapshot in repository from can't be restored
// while backups go to current; empty when it can.
func Unreachable(from, current string) string {
	if restic.Label(from) == restic.Label(current) {
		return ""
	}
	return fmt.Sprintf("its snapshot is in %s, but Dock restores only from where backups go now, %s; restore it by hand with restic and the repository password (docs/guide/restore.md#restore)",
		RepoWords(from), RepoWords(current))
}

// RepoWords names a backup repository in a sentence.
func RepoWords(repository string) string {
	if restic.Label(repository) == "local" {
		return "the local repository on the service's server"
	}
	return repository
}

// Run is one restore, recorded as running. Exactly one of IntoNew, IntoCopy,
// InPlace and Database runs it.
type Run struct {
	// Row is its record.
	Row store.Backup

	s        *Service
	from, to scope.Service
	// fill fills to's volumes; nil loads a dump into the running to.
	fill func(ctx context.Context) (log string, err error)
}

// Start records the restore of backup, one of from's, into to (from itself
// for one in place) as asked for by by. The caller claimed from, and for
// InPlace and IntoCopy holds to's volumes (volumelocks, Lock): the run lets
// go of both, and so does Start when it fails.
func (s *Service) Start(ctx context.Context, from, to scope.Service, backup store.Backup, by string) (*Run, error) {
	row, err := s.d.Store.CreateBackup(ctx, store.CreateBackupParams{
		ServiceID: from.Svc.ID, Operation: "restore", Kind: backup.Kind, Trigger: "manual",
		Repository: backup.Repository, SnapshotID: backup.SnapshotID, RestoredTo: &to.Svc.ID, CreatedBy: by, StartedAt: now(),
	})
	r := &Run{Row: row, s: s, from: from, to: to}
	if FillsVolumes(apitypes.BackupKind(backup.Kind)) {
		r.fill = func(ctx context.Context) (string, error) { return s.Fill(ctx, to, row) }
	}
	return r.started(err)
}

// StartDatabase is Start for one database of the shared database svc, in
// place: Database runs it.
func (s *Service) StartDatabase(ctx context.Context, svc scope.Service, backup store.Backup, database, by string) (*Run, error) {
	row, err := s.d.Store.CreateDatabaseRestore(ctx, store.CreateDatabaseRestoreParams{
		ServiceID: svc.Svc.ID, Kind: backup.Kind, Repository: backup.Repository, SnapshotID: backup.SnapshotID,
		Database: database, CreatedBy: by, StartedAt: now(),
	})
	r := &Run{Row: row, s: s, from: svc, to: svc}
	return r.started(err)
}

// Database restores one database of a shared one while the others go on.
// replace makes an empty database, has load fill it and puts it in the
// place of the one there was, whose new name it answers with.
func (r *Run) Database(replace func(ctx context.Context, load func(ctx context.Context, into, owner string) error) (kept string, err error)) {
	s := r.s
	what := fmt.Sprintf("restore of %s from backup %s", r.Row.Database, short(r.Row.SnapshotID))
	s.d.Go("restoring one database of a shared one", func() {
		log, kept := "", ""
		err := s.d.Caught("restoring one database of a shared one", func() (err error) {
			kept, err = replace(s.d.Ctx, func(ctx context.Context, into, owner string) (err error) {
				log, err = s.LoadDatabase(ctx, r.to, r.Row, into, owner)
				return err
			})
			return err
		})
		r.finish(log, err, what, fmt.Sprintf("restored %s from backup %s; what it held before is kept as %s", r.Row.Database, short(r.Row.SnapshotID), kept))
	})
}

// Point is a moment a database is restored to: At, from base backup Base.
// Recover fills to's data volume as it was then, as restore runID, and
// returns the job's log.
type Point struct {
	Base    store.Backup
	At      time.Time
	Recover func(ctx context.Context, to scope.Service, runID int64) (log string, err error)
}

// StartToTime is Start for restoring from as it was at p.
func (s *Service) StartToTime(ctx context.Context, from, to scope.Service, p Point, by string) (*Run, error) {
	row, err := s.d.Store.CreatePITRRestore(ctx, store.CreatePITRRestoreParams{
		ServiceID: from.Svc.ID, Repository: p.Base.Repository, SnapshotID: p.Base.SnapshotID, RestoredTo: &to.Svc.ID,
		CreatedBy: by, StartedAt: now(), WalGeneration: p.Base.WalGeneration, RestoreToTime: &p.At,
	})
	r := &Run{Row: row, s: s, from: from, to: to}
	r.fill = func(ctx context.Context) (string, error) { return p.Recover(ctx, to, row.ID) }
	return r.started(err)
}

func (r *Run) started(err error) (*Run, error) {
	if err == nil {
		return r, nil
	}
	if r.fill != nil {
		r.s.d.Locks.Unlock(r.to.Svc.ID)
	}
	r.s.d.Claims.Release(r.from.Svc.ID)
	return nil, err
}

// Lock is how a restore of row, or to its time, names itself to what waits
// for the volumes it writes.
func Lock(row store.Backup) volumelocks.Restore {
	what := "the restore of backup " + short(row.SnapshotID)
	if row.RestoreToTime != nil {
		what = "the restore to " + row.RestoreToTime.UTC().Format(time.RFC3339)
	}
	return volumelocks.Restore{What: what, Watch: "`dock backup list`"}
}

// IntoNew restores a template database into its new, never deployed
// service: deploy starts that and calls done once it runs or failed. A dump
// loads into the running database; anything else fills the volume before it
// starts. It answers with how the restore ends.
func (r *Run) IntoNew(deploy func(done func(ok bool)) error) <-chan error {
	s, ctx, name := r.s, r.s.d.Ctx, r.to.Svc.Name
	t, _ := dbtemplates.Of(r.from.Svc)
	what := "restore into " + name
	restored := fmt.Sprintf("restored snapshot %s into %s; point references at ${{%s.%s}} when it checks out", short(r.Row.SnapshotID), name, name, t.Exports[0])
	if r.Row.RestoreToTime != nil {
		what, restored = r.toTime()
	}
	log, ended := "", make(chan error, 1)
	end := func(err error) {
		r.finish(log, err, what, restored)
		select {
		case ended <- err:
		default:
		}
	}
	start := func(started func() error, failed string) {
		if err := deploy(func(ok bool) {
			if !ok {
				end(fmt.Errorf("%s failed to start%s; see its release", name, failed))
				return
			}
			end(started())
		}); err != nil {
			end(err)
		}
	}
	if r.fill == nil {
		start(func() (err error) {
			log, err = s.Load(ctx, r.to.Svc.ID, r.Row)
			return err
		}, "")
		return ended
	}
	if err := s.d.Locks.LockForRestore(ctx, r.to, Lock(r.Row)); err != nil {
		end(err)
		return ended
	}
	r.filled(&log, func(err error) {
		if err != nil {
			end(err)
			return
		}
		start(func() error { return nil }, " with the restored data")
	})
	return ended
}

// IntoCopy restores a volume backup into a new, never deployed copy of its
// service: it fills the copy's volumes, then deploy starts it and calls
// done once it runs or failed.
func (r *Run) IntoCopy(deploy func(done func(ok bool)) error) {
	log, name, snap := "", r.to.Svc.Name, short(r.Row.SnapshotID)
	end := func(err error) {
		r.finish(log, err, fmt.Sprintf("restore of backup %s into %s", snap, name),
			fmt.Sprintf("restored backup %s into %s, a copy of %s without its domains; archive it when done", snap, name, r.from.Svc.Name))
	}
	r.filled(&log, func(err error) {
		if err != nil {
			end(fmt.Errorf("%w; %s was never started", err, name))
			return
		}
		if err := deploy(func(ok bool) {
			if !ok {
				// Its name once it is archived.
				kept := Into{ID: r.Row.ID}.FailedName(name)
				end(fmt.Errorf("%s failed to start with the backup's data; see its release (`dock releases -s %s`)", name, kept))
				return
			}
			end(nil)
		}); err != nil {
			end(fmt.Errorf("%s holds the backup's data, but couldn't be deployed: %w", name, err))
		}
	})
}

// filled fills the new service's volumes in the background and lets go of them, then
// calls then with how that went.
func (r *Run) filled(log *string, then func(error)) {
	s := r.s
	s.d.Go("restoring a backup into a new service", func() {
		err := s.d.Caught("restoring a backup into a new service", func() (err error) {
			*log, err = r.fill(s.d.Ctx)
			return err
		})
		s.d.Locks.Unlock(r.to.Svc.ID)
		then(err)
	})
}

// InPlace restores into the service itself. replace stops the service,
// keeps its data in snapshot safetyID, calls fill, which returns the volumes
// it replaced, and starts the service again. ended, unless nil, is called
// once the service is free for its next backup, whether that worked or not.
func (r *Run) InPlace(safetyID int64, replace func(ctx context.Context, fill func(context.Context) ([]string, error)) error, ended func(ctx context.Context)) {
	s, ctx, snap := r.s, r.s.d.Ctx, short(r.Row.SnapshotID)
	what := fmt.Sprintf("restore of backup %s in place", snap)
	restored := fmt.Sprintf("restored backup %s into %s's volumes; restore snapshot %d in place to undo", snap, r.to.Svc.Name, safetyID)
	if r.Row.RestoreToTime != nil {
		what, restored = r.toTime()
	}
	s.d.Go("restoring a backup in place", func() {
		log := ""
		err := s.d.Caught("restoring a backup in place", func() error {
			return replace(ctx, func(ctx context.Context) (volumes []string, err error) {
				log, err = r.fill(ctx)
				if _, ok := dbtemplates.Of(r.to.Svc); ok {
					return []string{dbtemplates.Volume}, err
				}
				return restic.RestoredVolumes(log), err
			})
		})
		s.d.Locks.Unlock(r.to.Svc.ID)
		r.finish(log, err, what, restored)
		if ended != nil {
			ended(ctx)
		}
	})
}

// toTime names a restore to a time, and says it worked.
func (r *Run) toTime() (what, restored string) {
	at := r.Row.RestoreToTime.UTC().Format(time.RFC3339)
	return fmt.Sprintf("restore to %s into %s", at, r.to.Svc.Name),
		fmt.Sprintf("restored %s as it was at %s into %s", r.from.Svc.Name, at, r.to.Svc.Name)
}

// finish records how the run ended: what names it, and restored says it
// worked. A new service that didn't get the data is archived; one that got
// some of its databases stays.
func (r *Run) finish(log string, err error, what, restored string) {
	s, ctx := r.s, r.s.d.Ctx
	s.d.Claims.Release(r.from.Svc.ID)
	_, isDatabase := dbtemplates.Of(r.to.Svc)
	if isDatabase {
		s.d.Host.Forget(r.to.Svc.ID)
	}
	if ctx.Err() != nil {
		return
	}
	s.d.Runs.KeepLog(ctx, r.from.Svc.ID, r.Row.ID, log)
	fin := store.FinishBackupParams{Status: string(apitypes.BackupSucceeded), SnapshotID: r.Row.SnapshotID, FinishedAt: new(now()), ID: r.Row.ID}
	if err != nil {
		fin.Status, fin.Error = string(apitypes.BackupFailed), err.Error()
		summary := fmt.Sprintf("%s failed: %v", what, err)
		_, partial := errors.AsType[*PartialError](err)
		if partial {
			s.d.Host.DataAccess(ctx, r.to.Svc.ID)
		} else if r.to.Svc.ID != r.from.Svc.ID {
			summary += s.Failed(ctx, r.from, r.to.Svc.ID, Into{ID: r.Row.ID}, err)
		}
		s.d.Host.Audit(ctx, "backup.restore_failed", r.from, summary)
	} else {
		s.Succeeded(ctx, r.from)
		if isDatabase {
			s.d.Host.DataAccess(ctx, r.to.Svc.ID)
		}
		s.d.Host.Audit(ctx, "backup.restored", r.from, restored)
	}
	if ferr := s.d.Store.FinishBackup(ctx, fin); ferr != nil {
		s.d.Log.Error("record restore", "restore", r.Row.ID, "err", ferr)
	}
}

func invalid(format string, args ...any) error {
	return datapanel.Errorf(apitypes.CodeValidation, format, args...)
}

func short(snapshot string) string { return snapshot[:min(8, len(snapshot))] }
