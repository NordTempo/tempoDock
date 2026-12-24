// Package drill proves a database's backups restore (ADR 0096): a drill
// restores a template database's newest snapshot into a throwaway service,
// queries it and removes it for good.
//
// Core authorizes and audits who asked; a Service never sees an Actor.
package drill

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/alerts"
	"github.com/NordTempo/tempoDock/internal/core/backupcheck"
	"github.com/NordTempo/tempoDock/internal/core/backuprun"
	"github.com/NordTempo/tempoDock/internal/core/claims"
	"github.com/NordTempo/tempoDock/internal/core/dbtemplates"
	"github.com/NordTempo/tempoDock/internal/core/restore"
	"github.com/NordTempo/tempoDock/internal/core/scope"
	"github.com/NordTempo/tempoDock/internal/data"
	"github.com/NordTempo/tempoDock/internal/datapanel"
	"github.com/NordTempo/tempoDock/internal/store"
)

// maxScheduled is the largest snapshot a scheduled drill restores.
const maxScheduled = 2 << 30

var now = func() time.Time { return time.Now().UTC() }

// Host is what a Service needs from the rest of Dock.
type Host interface {
	// Online reports whether a server is connected.
	Online(serverID int64) bool
	// Service reads a service as it is now.
	Service(ctx context.Context, id int64) (scope.Service, error)
	// Restore starts restoring snapshot of svc into a new service called
	// name. id is the restore's and ended says how it went; ended is nil
	// when it never started.
	Restore(ctx context.Context, svc scope.Service, snapshot, name string) (id int64, ended <-chan error, err error)
	// Schema is what svc's database holds, and SetUp makes Dock's logins in
	// it, which Schema needs.
	Schema(ctx context.Context, svc scope.Service) (apitypes.DataSchema, error)
	SetUp(ctx context.Context, svc scope.Service) error
	// Remove takes svc's containers and volumes off its server for good, and
	// Forget drops what Dock keeps of it in memory once its rows are gone.
	Remove(ctx context.Context, svc scope.Service) error
	Forget(serviceID int64)
	// Audit records what a drill did, as the system.
	Audit(ctx context.Context, action string, svc scope.Service, summary string)
}

// Deps is what New needs.
type Deps struct {
	Store  *store.Store
	Log    *slog.Logger
	Host   Host
	Alerts *alerts.Service
	Claims *claims.Set
	// Started is when the daemon started: a database never drilled is due at
	// the first backup hour after it and after the database was created.
	Started time.Time
	// System is the name the system's own restores are recorded under.
	System string
}

// Service runs restore drills. Build it with New.
type Service struct{ d Deps }

// New returns a Service.
func New(d Deps) *Service { return &Service{d: d} }

// Run is one drill, recorded as running. Run it with Service.Run.
type Run struct {
	// Row is its record.
	Row store.BackupCheck

	svc  scope.Service
	size int64
}

// Pass runs the drills that are due, one after the other, or with force
// every database's, and returns when the next is due (zero: none).
func (s *Service) Pass(ctx context.Context, set store.BackupSetting, force bool) (time.Time, error) {
	if !set.Verify && !force {
		return time.Time{}, nil
	}
	cands, err := s.d.Store.ListDrillCandidates(ctx)
	if err != nil || len(cands) == 0 {
		return time.Time{}, err
	}
	latest, err := s.d.Store.ListLatestDrills(ctx)
	if err != nil {
		return time.Time{}, err
	}
	last := make(map[int64]*store.BackupCheck, len(latest))
	for i, d := range latest {
		if d.ServiceID != nil {
			last[*d.ServiceID] = &latest[i]
		}
	}
	var next time.Time
	sooner := func(at time.Time) {
		if !at.IsZero() && (next.IsZero() || at.Before(next)) {
			next = at
		}
	}
	for _, cand := range cands {
		if ctx.Err() != nil {
			break
		}
		at := s.due(last[cand.ID], cand.CreatedAt, set)
		if at.IsZero() {
			continue
		}
		if !force && at.After(now()) {
			sooner(at)
			continue
		}
		if !s.d.Host.Online(cand.ServerID) || s.d.Claims.Busy(cand.ID) {
			continue
		}
		svc, err := s.d.Host.Service(ctx, cand.ID)
		if err != nil {
			s.d.Log.Warn("restore drill", "service", cand.ID, "err", err)
			continue
		}
		run, err := s.record(ctx, svc, store.Backup{SnapshotID: cand.SnapshotID, Repository: cand.Repository, SizeBytes: cand.SizeBytes}, "schedule")
		if err != nil {
			return next, err
		}
		run.Row.Status = string(s.run(ctx, run, set))
		sooner(s.due(&run.Row, cand.CreatedAt, set))
	}
	return next, nil
}

func (s *Service) due(last *store.BackupCheck, created time.Time, set store.BackupSetting) time.Time {
	since := s.d.Started
	if created.After(since) {
		since = created
	}
	return backupcheck.Due(last, int(set.Hour), since, time.Local)
}

// Next is when a drill of svc next falls due for Pass: nil while the weekly checks are off
// or a drill of it runs, and when Pass leaves it out (it has no backup yet,
// is stopped or belongs to a preview).
func (s *Service) Next(ctx context.Context, svc scope.Service, set store.BackupSetting) (*time.Time, error) {
	cands, err := s.d.Store.ListDrillCandidates(ctx)
	if err != nil || !slices.ContainsFunc(cands, func(c store.ListDrillCandidatesRow) bool { return c.ID == svc.Svc.ID }) {
		return nil, err
	}
	var last *store.BackupCheck
	r, err := s.d.Store.GetLatestDrill(ctx, &svc.Svc.ID)
	if err == nil {
		last = &r
	} else if !store.IsNotFound(err) {
		return nil, err
	}
	return backupcheck.NextAt(set, s.due(last, svc.Svc.CreatedAt, set)), nil
}

func (s *Service) record(ctx context.Context, svc scope.Service, snap store.Backup, trigger string) (*Run, error) {
	row, err := s.d.Store.CreateBackupCheck(ctx, store.CreateBackupCheckParams{
		Kind: "drill", ServiceID: &svc.Svc.ID, Repository: snap.Repository, SnapshotID: snap.SnapshotID, Trigger: trigger, StartedAt: now(),
	})
	return &Run{Row: row, svc: svc, size: snap.SizeBytes}, err
}

// Start records a drill of svc by hand as running, or says why there can be
// none now. Such a drill restores a snapshot of any size.
func (s *Service) Start(ctx context.Context, svc scope.Service) (*Run, error) {
	if _, ok := dbtemplates.Of(svc.Svc); !ok || svc.Svc.ArchivedAt != nil {
		return nil, datapanel.Errorf(apitypes.CodeValidation, "only live template databases have restore drills; the weekly repository check covers %s's volume backups (`dock backup check`)", svc)
	}
	snap, err := s.d.Store.GetDrillSnapshot(ctx, svc.Svc.ID)
	if store.IsNotFound(err) {
		return nil, datapanel.Errorf(apitypes.CodeValidation, "%s has no backup a drill can restore yet; run one first: dock backup run %s", svc, svc.Flags())
	}
	if err != nil {
		return nil, err
	}
	if last, err := s.d.Store.GetLatestDrill(ctx, &svc.Svc.ID); err == nil && last.Status == string(apitypes.BackupRunning) {
		return nil, datapanel.Errorf(apitypes.CodeConflict, "a restore drill of %s is already running; wait for it to finish", svc)
	} else if err != nil && !store.IsNotFound(err) {
		return nil, err
	}
	if s.d.Claims.Busy(svc.Svc.ID) {
		return nil, datapanel.Errorf(apitypes.CodeConflict, "a backup or restore of %s is running, or the backups are moving; run the drill once that finishes", svc)
	}
	return s.record(ctx, svc, snap, "manual")
}

// Run runs the drill Start recorded and records how it ended.
func (s *Service) Run(ctx context.Context, r *Run, set store.BackupSetting) { s.run(ctx, r, set) }

// Latest is svc's newest drill, nil when it had none.
func (s *Service) Latest(ctx context.Context, svc scope.Service) (*apitypes.BackupCheck, error) {
	r, err := s.d.Store.GetLatestDrill(ctx, &svc.Svc.ID)
	if store.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return new(backupcheck.ToAPI(r, "", svc.Svc.Name)), nil
}

// AlertKey is the key of the alert that svc's newest drill failed.
func AlertKey(svc scope.Service) string {
	return "backup-drill:service:" + strconv.FormatInt(svc.Svc.ID, 10)
}

func (s *Service) run(ctx context.Context, r *Run, set store.BackupSetting) apitypes.BackupStatus {
	svc := r.svc
	status, detail, err := s.drill(ctx, r, set)
	if ctx.Err() != nil {
		return apitypes.BackupRunning
	}
	fin := store.FinishBackupCheckParams{Status: string(status), Detail: detail, FinishedAt: new(now()), ID: r.Row.ID}
	short := r.Row.SnapshotID[:min(8, len(r.Row.SnapshotID))]
	if err != nil {
		fin.Status, fin.Error = string(apitypes.BackupFailed), err.Error()
		s.d.Host.Audit(ctx, "backup.drill_failed", svc, fmt.Sprintf("restore drill of snapshot %s failed: %v", short, err))
		s.d.Alerts.Signal(ctx, alerts.Signal{
			Key: AlertKey(svc), ServiceID: svc.Svc.ID, ProjectID: svc.Project.ID,
			Kind: apitypes.AlertBackupFailed, Severity: apitypes.SeverityWarning,
			Title: "Restore drill of " + svc.String() + " failed",
			Message: fmt.Sprintf("Restoring snapshot %s into a throwaway service failed: %s. Until a drill passes, don't count on this database's backups: run a backup, then the drill again.",
				short, strings.TrimRight(strings.TrimSpace(err.Error()), ".:; ")),
			Command: "dock backup drill " + svc.Flags(),
			Project: svc.Project.Name, Environment: svc.Env.Name, Service: svc.Svc.Name,
		})
	} else {
		s.d.Alerts.Signal(ctx, alerts.Signal{Key: AlertKey(svc), Resolve: true})
		summary := fmt.Sprintf("restore drill of snapshot %s passed: %s", short, detail)
		if status == apitypes.BackupSkipped {
			summary = fmt.Sprintf("restore drill of snapshot %s skipped: %s", short, detail)
		}
		s.d.Host.Audit(ctx, "backup.drill", svc, summary)
	}
	if err := s.d.Store.FinishBackupCheck(ctx, fin); err != nil {
		s.d.Log.Error("record restore drill", "drill", r.Row.ID, "err", err)
	}
	if err := s.d.Store.TrimDrillChecks(ctx, &svc.Svc.ID); err != nil {
		s.d.Log.Warn("trim restore drills", "service", svc.Svc.ID, "err", err)
	}
	return apitypes.BackupStatus(fin.Status)
}

func (s *Service) drill(ctx context.Context, r *Run, set store.BackupSetting) (apitypes.BackupStatus, string, error) {
	svc := r.svc
	if r.Row.Trigger == "schedule" && r.size > maxScheduled {
		return apitypes.BackupSkipped, fmt.Sprintf("the snapshot is over 2 GB (%s), more than a scheduled drill restores on a shared server; run it by hand: dock backup drill %s",
			backuprun.HumanBytes(r.size), svc.Flags()), nil
	}
	if why := restore.Unreachable(r.Row.Repository, set.Repository); why != "" {
		return apitypes.BackupSkipped, why, nil
	}
	name := svc.Svc.Name + restore.DrillSuffix
	if err := s.removeLeft(ctx, svc, name); err != nil {
		return "", "", err
	}
	id, ended, rerr := s.d.Host.Restore(ctx, svc, r.Row.SnapshotID, name)
	var restoreErr error
	if ended != nil {
		select {
		case restoreErr = <-ended:
		case <-ctx.Done():
			return "", "", ctx.Err()
		}
	}
	// No backup or restore of the database starts while its copy is queried
	// and removed.
	if !s.d.Claims.Wait(ctx, svc.Svc.ID) {
		return "", "", ctx.Err()
	}
	defer s.d.Claims.Release(svc.Svc.ID)
	if rerr != nil {
		return "", "", errors.Join(rerr, s.removeLeft(ctx, svc, name))
	}
	left, err := s.d.Store.GetServiceByName(ctx, store.GetServiceByNameParams{EnvironmentID: svc.Env.ID, Name: name})
	if err != nil {
		return "", "", fmt.Errorf("find the drill's service %s: %w", name, err)
	}
	to := scope.Service{Project: svc.Project, Env: svc.Env, Svc: left}
	detail, err := s.result(ctx, svc, to, restoreErr, r.Row.StartedAt)
	if ctx.Err() != nil {
		return "", "", ctx.Err()
	}
	if rmErr := s.remove(ctx, to, id); rmErr != nil && ctx.Err() == nil {
		s.d.Log.Error("remove a restore drill's service", "service", to.String(), "err", rmErr)
		if err == nil {
			err = fmt.Errorf("the restore worked (%s), but its service %s couldn't be removed: %w; the next drill removes it, or archive it by hand", detail, name, rmErr)
		}
	}
	if err != nil {
		return "", "", err
	}
	return apitypes.BackupSucceeded, detail, nil
}

func (s *Service) result(ctx context.Context, from, to scope.Service, restoreErr error, started time.Time) (string, error) {
	if restoreErr != nil {
		return "", fmt.Errorf("restoring the snapshot failed: %w", restoreErr)
	}
	found, err := s.query(ctx, from, to)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s in %d s", found, int(now().Sub(started).Round(time.Second).Seconds())), nil
}

func (s *Service) query(ctx context.Context, from, to scope.Service) (string, error) {
	sc, err := s.d.Host.Schema(ctx, to)
	if err != nil && s.d.Host.SetUp(ctx, to) == nil {
		sc, err = s.d.Host.Schema(ctx, to)
	}
	if err != nil {
		return "", fmt.Errorf("the restore finished, but the restored copy couldn't be queried: %w", err)
	}
	t, _ := dbtemplates.Of(to.Svc)
	if t.Backup == apitypes.BackupRedis {
		var keys int64
		for _, db := range sc.Keyspace {
			keys += db.Keys
		}
		return count(keys, "key"), nil
	}
	word := "table"
	if t.Database == apitypes.DatabaseMongoDB {
		word = "collection"
	}
	n := UserTables(sc)
	if n == 0 {
		// An empty copy of a database with tables is a failed restore.
		if live, err := s.d.Host.Schema(ctx, from); err == nil && UserTables(live) > 0 {
			return "", fmt.Errorf("the restored copy has no %ss, but %s has %d: the snapshot doesn't hold its data", word, from.Svc.Name, UserTables(live))
		}
	}
	return count(n, word), nil
}

// UserTables is how many tables, or collections, a database holds.
func UserTables(s apitypes.DataSchema) int64 {
	var n int64
	for _, t := range s.Tables {
		if t.Kind == apitypes.TableKindTable || t.Kind == apitypes.TableKindPartitioned || t.Kind == "" {
			n++
		}
	}
	return n
}

func count(n int64, word string) string {
	if n != 1 {
		word += "s"
	}
	return data.Count(n) + " " + word
}
