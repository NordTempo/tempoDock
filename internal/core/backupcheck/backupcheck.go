// Package backupcheck runs the weekly backup repository checks (ADR
// 0096): restic reads back each repository's structure and up to 1 GiB
// of its data, on the server that holds it. A failed check raises an
// alert and runs again the next day; a passing one resolves it.
//
// Core authorizes and audits what people ask for; a Service never sees
// an Actor. The backup scheduler runs the checks, one at a time and
// never beside a backup, through Pass and RunQueued.
package backupcheck

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/alerts"
	"github.com/NordTempo/tempoDock/internal/core/jobrun"
	"github.com/NordTempo/tempoDock/internal/datapanel"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/restic"
	"github.com/NordTempo/tempoDock/internal/store"
)

// every is how long after a passing check the next one is due; it is a
// little under a week so the check keeps its backup hour.
const every = 7*24*time.Hour - 12*time.Hour

// Host is what a Service needs from the rest of Dock.
type Host interface {
	// Settings are the platform's backup settings, Repository resolved.
	Settings(ctx context.Context) (store.BackupSetting, error)
	// Repo opens the repository the settings point at.
	Repo(ctx context.Context, set store.BackupSetting) (restic.Repo, error)
	// Runtime is a connected server's runtime, or nil when it is offline.
	Runtime(serverID int64) node.Runtime
	// Audit records what the system did to the backups.
	Audit(ctx context.Context, action, summary string)
}

// Deps is what New needs.
type Deps struct {
	Store  *store.Store
	Log    *slog.Logger
	Host   Host
	Alerts *alerts.Service
	Jobs   *jobrun.Runner
	// LocalID is the control plane's own server, which checks a remote
	// repository and holds the control plane's local backups.
	LocalID int64
	// Install labels the check job as this control plane's.
	Install     string
	ResticImage string
	// Started is when the daemon started: a repository never checked is
	// due at the first backup hour after it.
	Started time.Time
}

// Service runs the checks. Build it with New.
type Service struct {
	d Deps

	mu     sync.Mutex
	queued []store.BackupCheck
}

// New returns a Service with no checks queued.
func New(d Deps) *Service { return &Service{d: d} }

// Target is one repository to check: the remote one, checked from the
// control plane, or a server's local one.
type Target struct {
	ServerID   int64
	Repository string
}

// AlertKey is the key of the alert a failed check of t raises.
func AlertKey(t Target) string {
	return fmt.Sprintf("backup-check:%d:%s", t.ServerID, restic.Label(t.Repository))
}

// Due is when a check (or restore drill) whose last run is last falls
// due at the backup hour in loc: zero while it runs, the next day after
// a failure, a week on after anything else. A target never checked is
// due at the first backup hour after started.
func Due(last *store.BackupCheck, hour int, started time.Time, loc *time.Location) time.Time {
	since := started
	if last != nil {
		switch apitypes.BackupStatus(last.Status) {
		case apitypes.BackupRunning:
			return time.Time{}
		case apitypes.BackupFailed:
			since = last.StartedAt
		default:
			since = last.StartedAt.Add(every)
		}
	}
	s := since.In(loc)
	at := time.Date(s.Year(), s.Month(), s.Day(), hour, 0, 0, 0, loc)
	if !at.After(s) {
		at = at.AddDate(0, 0, 1)
	}
	return at
}

// ToAPI is a check row as the API shows it; server and service name
// where it ran, when known.
func ToAPI(r store.BackupCheck, server, service string) apitypes.BackupCheck {
	return apitypes.BackupCheck{
		ID: r.ID, Kind: r.Kind, Server: server, Service: service, Repository: restic.Label(r.Repository),
		Snapshot: r.SnapshotID, Trigger: r.Trigger, Status: apitypes.BackupStatus(r.Status),
		Error: r.Error, Detail: r.Detail, StartedAt: r.StartedAt, FinishedAt: r.FinishedAt,
	}
}

func (s *Service) due(last *store.BackupCheck, set store.BackupSetting) time.Time {
	return Due(last, int(set.Hour), s.d.Started, time.Local)
}

// targets are the repositories the settings back up to: the remote one,
// or each server's local one that holds backups.
func (s *Service) targets(ctx context.Context, set store.BackupSetting) ([]Target, error) {
	if set.Repository != "" {
		return []Target{{ServerID: s.d.LocalID, Repository: set.Repository}}, nil
	}
	ids, err := s.d.Store.ListLocalBackupServers(ctx)
	if err != nil {
		return nil, err
	}
	if cp, err := s.d.Store.GetControlPlaneBackup(ctx); err == nil && cp.Repository == "" && cp.SnapshotID != "" {
		ids = append(ids, s.d.LocalID)
	} else if err != nil && !store.IsNotFound(err) {
		return nil, err
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	out := make([]Target, len(ids))
	for i, id := range ids {
		out[i] = Target{ServerID: id}
	}
	return out, nil
}

// latest is each repository's latest check.
func (s *Service) latest(ctx context.Context) (map[Target]*store.BackupCheck, error) {
	rows, err := s.d.Store.ListLatestRepositoryChecks(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[Target]*store.BackupCheck, len(rows))
	for i := range rows {
		out[Target{ServerID: rows[i].ServerID, Repository: rows[i].Repository}] = &rows[i]
	}
	return out, nil
}

// RunQueued runs the checks Queue recorded, one after another.
func (s *Service) RunQueued(ctx context.Context) {
	s.mu.Lock()
	queued := s.queued
	s.queued = nil
	s.mu.Unlock()
	for _, row := range queued {
		s.run(ctx, Target{ServerID: row.ServerID, Repository: row.Repository}, row)
	}
}

// Pass runs every check that is due on an online server and returns
// when the next one falls due (zero for none).
func (s *Service) Pass(ctx context.Context, set store.BackupSetting) (time.Time, error) {
	targets, err := s.targets(ctx, set)
	if err != nil || len(targets) == 0 {
		return time.Time{}, err
	}
	latest, err := s.latest(ctx)
	if err != nil {
		return time.Time{}, err
	}
	var next time.Time
	for _, t := range targets {
		if ctx.Err() != nil {
			return time.Time{}, nil
		}
		at := s.due(latest[t], set)
		if at.IsZero() {
			continue
		}
		if !at.After(now()) && s.d.Host.Runtime(t.ServerID) != nil {
			row, err := s.start(ctx, t, "schedule")
			if err != nil {
				return time.Time{}, err
			}
			at = s.due(s.run(ctx, t, row), set)
		}
		if at.After(now()) && (next.IsZero() || at.Before(next)) {
			next = at
		}
	}
	return next, nil
}

// Queue records a check of every repository as running and queues it
// for RunQueued; repositories on offline servers and ones being checked
// already are left out. It fails when nothing is left to check.
func (s *Service) Queue(ctx context.Context, set store.BackupSetting) error {
	targets, err := s.targets(ctx, set)
	if err != nil {
		return err
	}
	if len(targets) == 0 {
		return datapanel.Errorf(apitypes.CodeValidation, "there are no backups to check yet; `dock backup run` makes one")
	}
	latest, err := s.latest(ctx)
	if err != nil {
		return err
	}
	var queued []store.BackupCheck
	for _, t := range targets {
		if last := latest[t]; (last != nil && last.Status == string(apitypes.BackupRunning)) || s.d.Host.Runtime(t.ServerID) == nil {
			continue
		}
		row, err := s.start(ctx, t, "manual")
		if err != nil {
			return err
		}
		queued = append(queued, row)
	}
	if len(queued) == 0 {
		return datapanel.Errorf(apitypes.CodeConflict, "every repository is being checked already or its server is offline; `dock backup status` shows them")
	}
	s.mu.Lock()
	s.queued = append(s.queued, queued...)
	s.mu.Unlock()
	return nil
}

// Summary is each repository's latest check for the backup settings,
// and when the next falls due (nil while checks are off or running).
func (s *Service) Summary(ctx context.Context, set store.BackupSetting) ([]apitypes.BackupCheck, *time.Time, error) {
	targets, err := s.targets(ctx, set)
	if err != nil || len(targets) == 0 {
		return nil, nil, err
	}
	latest, err := s.latest(ctx)
	if err != nil {
		return nil, nil, err
	}
	servers, err := s.d.Store.ListServers(ctx)
	if err != nil {
		return nil, nil, err
	}
	names := make(map[int64]string, len(servers))
	for _, srv := range servers {
		names[srv.ID] = srv.Name
	}
	var (
		checks []apitypes.BackupCheck
		next   time.Time
	)
	for _, t := range targets {
		if last := latest[t]; last != nil {
			checks = append(checks, ToAPI(*last, names[t.ServerID], ""))
		}
		if at := s.due(latest[t], set); !at.IsZero() && (next.IsZero() || at.Before(next)) {
			next = at
		}
	}
	return checks, NextAt(set, next), nil
}

// OfService is the latest check of the repository a service on serverID
// backs up to, and when the next falls due (nil while checks are off or
// running).
func (s *Service) OfService(ctx context.Context, serverID int64, set store.BackupSetting) (*apitypes.BackupCheck, *time.Time, error) {
	t := Target{ServerID: serverID}
	if set.Repository != "" {
		t = Target{ServerID: s.d.LocalID, Repository: set.Repository}
	}
	latest, err := s.latest(ctx)
	if err != nil {
		return nil, nil, err
	}
	var check *apitypes.BackupCheck
	if last := latest[t]; last != nil {
		check = new(ToAPI(*last, "", ""))
	}
	return check, NextAt(set, s.due(latest[t], set)), nil
}

// NextAt is at, when a check or drill falls due, as the API answers it: now
// when it is overdue, nil when nothing is due or the weekly checks are off.
func NextAt(set store.BackupSetting, at time.Time) *time.Time {
	if !set.Verify || at.IsZero() {
		return nil
	}
	if n := now(); n.After(at) {
		at = n
	}
	return new(at.In(time.Local))
}

// ResolveAlerts closes the alerts of failed checks; nothing else would
// once the checks are off.
func (s *Service) ResolveAlerts(ctx context.Context) error {
	latest, err := s.latest(ctx)
	if err != nil {
		return err
	}
	for t := range latest {
		s.d.Alerts.Signal(ctx, alerts.Signal{Key: AlertKey(t), Resolve: true})
	}
	return nil
}

func (s *Service) start(ctx context.Context, t Target, trigger string) (store.BackupCheck, error) {
	return s.d.Store.CreateBackupCheck(ctx, store.CreateBackupCheckParams{
		Kind: "repository", ServerID: t.ServerID, Repository: t.Repository, Trigger: trigger, StartedAt: now(),
	})
}

func (s *Service) run(ctx context.Context, t Target, row store.BackupCheck) *store.BackupCheck {
	server := "a server"
	if srv, err := s.d.Store.GetServer(ctx, t.ServerID); err == nil {
		server = srv.Name
	}
	where := restic.Label(t.Repository)
	if t.Repository == "" {
		where = "local on " + server
	}
	err := s.job(ctx, t)
	if ctx.Err() != nil {
		return &row
	}
	row.Status, row.FinishedAt = string(apitypes.BackupSucceeded), new(now())
	if err != nil {
		row.Status, row.Error = string(apitypes.BackupFailed), err.Error()
		s.d.Host.Audit(ctx, "backup.check_failed", fmt.Sprintf("check of the backups (%s) failed: %v", where, err))
		s.d.Alerts.Signal(ctx, alerts.Signal{
			Key: AlertKey(t), Kind: apitypes.AlertBackupFailed, Severity: apitypes.SeverityWarning, Server: server,
			Title:   "Backups in " + where + " failed their check",
			Message: fmt.Sprintf("The weekly check of the backup repository (%s) failed: %s. Backups there may not restore. Run a backup of what matters now and see the guide's checked backups section for what to repair; the check runs again tomorrow.", where, strings.TrimRight(strings.TrimSpace(err.Error()), ".:; ")),
			Command: "dock backup check",
		})
	} else {
		row.Detail = "structure checked, up to 1 GiB of data read back"
		s.d.Host.Audit(ctx, "backup.checked", fmt.Sprintf("checked the backups (%s): %s", where, row.Detail))
		s.d.Alerts.Signal(ctx, alerts.Signal{Key: AlertKey(t), Resolve: true})
	}
	if ferr := s.d.Store.FinishBackupCheck(ctx, store.FinishBackupCheckParams{Status: row.Status, Error: row.Error, Detail: row.Detail, FinishedAt: row.FinishedAt, ID: row.ID}); ferr != nil {
		s.d.Log.Error("record backup check", "check", row.ID, "err", ferr)
	}
	if terr := s.d.Store.TrimRepositoryChecks(ctx, store.TrimRepositoryChecksParams{Repository: t.Repository, ServerID: t.ServerID}); terr != nil {
		s.d.Log.Warn("trim backup checks", "err", terr)
	}
	return &row
}

func (s *Service) job(ctx context.Context, t Target) error {
	rt := s.d.Host.Runtime(t.ServerID)
	if rt == nil {
		return errors.New("the server went offline")
	}
	set, err := s.d.Host.Settings(ctx)
	if err != nil {
		return err
	}
	repo, err := s.d.Host.Repo(ctx, set)
	if err != nil {
		return err
	}
	if restic.Label(set.Repository) != restic.Label(t.Repository) {
		return errors.New("the backups moved to other storage meanwhile")
	}
	_, err = s.d.Jobs.Restic(ctx, t.ServerID, rt, repo, node.JobSpec{
		Name: fmt.Sprintf("dock_backup_check_%d", now().UnixNano()), Image: s.d.ResticImage,
		Labels: node.Labels{ControlPlane: s.d.Install}, Script: restic.VerifyScript, Env: repo.Env(),
	})
	return err
}

func now() time.Time { return time.Now().UTC() }
