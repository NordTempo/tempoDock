package pitr

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/alerts"
	"github.com/NordTempo/tempoDock/internal/core/backuprun"
	"github.com/NordTempo/tempoDock/internal/core/claims"
	"github.com/NordTempo/tempoDock/internal/core/jobrun"
	"github.com/NordTempo/tempoDock/internal/core/scope"
	"github.com/NordTempo/tempoDock/internal/datapanel"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/restic"
	"github.com/NordTempo/tempoDock/internal/s3"
	"github.com/NordTempo/tempoDock/internal/store"
)

var now = func() time.Time { return time.Now().UTC() }

// Host is what a Service needs from the rest of Dock.
type Host interface {
	// Runtime is a server's runtime; an error says it is offline. NodeErr is
	// an error of it as Dock reports it.
	Runtime(serverID int64) (node.Runtime, error)
	NodeErr(serverID int64, err error) error
	// Settings are the platform's backup settings, Repo the repository they
	// name with its keys, and Bucket the bucket of a storage connection.
	Settings(ctx context.Context) (store.BackupSetting, error)
	Repo(ctx context.Context, set store.BackupSetting) (restic.Repo, error)
	Bucket(ctx context.Context, storageID int64) (s3.Bucket, error)
	// Service reads a service as it is now.
	Service(ctx context.Context, id int64) (scope.Service, error)
	// Claim claims svc for a backup, or says what holds it.
	Claim(ctx context.Context, svc scope.Service) error
	// Postgres is the login, port and database of svc; an error says it
	// isn't running.
	Postgres(ctx context.Context, svc scope.Service) (restic.Source, error)
	// Users are the services whose variables refer to svc, and what they
	// deployed since.
	Users(ctx context.Context, svc scope.Service, since time.Time) ([]string, []apitypes.PITRDeploy, error)
	// BackupAlert raises the alert that backup id of svc failed, or resolves
	// it when failure is nil.
	BackupAlert(ctx context.Context, svc scope.Service, id int64, failure error)
	// Audit records what happened to svc, as the system.
	Audit(ctx context.Context, action string, svc scope.Service, summary string)
}

// Deps is what New needs.
type Deps struct {
	Store  *store.Store
	Log    *slog.Logger
	Host   Host
	Alerts *alerts.Service
	Claims *claims.Set
	Jobs   *jobrun.Runner
	Runs   *backuprun.Service
	// Install is this control plane's install ID, which labels the archivers
	// and jobs.
	Install string
	// System is the name the system's own base backups are recorded under.
	System string
	// Kick wakes the backup scheduler once a base backup ends.
	Kick func()
	// Ctx ends when the daemon stops. Go starts a goroutine the daemon waits
	// for, and Safely runs fn and recovers a panic in it.
	Ctx    context.Context
	Go     func(what string, fn func())
	Safely func(what string, fn func())
}

// Service runs point-in-time restore: the archivers, turning it on and off,
// the base backups and what can be restored. Build it with New.
type Service struct {
	State
	d Deps
}

// New returns a Service. Load starts it.
func New(d Deps) *Service { return &Service{d: d} }

// Turn is how Set restarts a database to turn its archiving on or off.
type Turn struct {
	// By is who asked.
	By string
	// Ready refuses a turn while something else deploys or moves the
	// database.
	Ready func(ctx context.Context) error
	// Restart restarts it with the new archive settings and calls turn once
	// nothing else can start its container first; restarting is false when
	// it isn't running. failed, when set, is called if the restart fails
	// later, with whether the old container had stopped by then.
	Restart func(ctx context.Context, off bool, turn func(), failed func(ctx context.Context, rel store.Release, oldStopped bool)) (restarting bool, err error)
}

// Set turns svc's point-in-time restore on or off, or changes its window,
// and says what it did; empty when there was nothing to do. Turning it on
// or off restarts the database once (a restart release with or without the
// archive settings); on, it starts the archiver first and takes a base
// backup once the database runs. Off is stored, and the archiver removed,
// once nothing archives any more; a restart that fails with the old
// container still running leaves it as it was (OffFailed, onFailed). A turn
// whose restart can't start is refused and changes nothing. Off when it is
// off already restarts nothing, and changes nothing for a database that
// never had it.
func (s *Service) Set(ctx context.Context, svc scope.Service, req apitypes.SetPITRRequest, turn Turn) (summary string, err error) {
	set, err := s.d.Host.Settings(ctx)
	if err != nil {
		return "", err
	}
	unlock := sync.OnceFunc(s.HoldTurn(svc.Svc.ID))
	defer unlock()
	cur, err := s.d.Store.GetPITR(ctx, svc.Svc.ID)
	exists := err == nil
	if err != nil && !store.IsNotFound(err) {
		return "", err
	}
	if !exists {
		cur = store.Pitr{ServiceID: svc.Svc.ID, Days: DefaultDays}
	}
	stored := cur

	leaving := s.Leaving(svc.Svc.ID)
	cur.Enabled = cur.Enabled && !leaving
	next := cur
	if req.Enabled != nil {
		next.Enabled = *req.Enabled
	}
	if req.Days != nil {
		if *req.Days < 1 || *req.Days > MaxDays {
			return "", datapanel.Errorf(apitypes.CodeValidation, "days must be between 1 and %d", MaxDays)
		}
		next.Days = int64(*req.Days)
	}
	turnOn, turnOff := next.Enabled && !cur.Enabled, cur.Enabled && !next.Enabled
	if !exists && !next.Enabled {

		return "", nil
	}
	if turnOn || turnOff {
		if err := turn.Ready(ctx); err != nil {
			return "", err
		}
	}
	if turnOn {
		if why := unavailable(svc, set); why != "" {
			return "", datapanel.Errorf(apitypes.CodeValidation, "%s: %s", svc, why)
		}
		if _, err := s.d.Store.GetActiveRelease(ctx, svc.Svc.ID); store.IsNotFound(err) {
			return "", datapanel.Errorf(apitypes.CodeValidation, "%s has no active release; deploy it first", svc)
		} else if err != nil {
			return "", err
		}

		next.Generation = NewGeneration()
	}
	next.UpdatedBy, next.UpdatedAt = turn.By, now()
	if turnOn {

		if err := s.ensureArchiver(ctx, svc, next); err != nil {
			return "", err
		}

		next.ServerID = &svc.Env.ServerID
	}
	if err := s.d.Store.UpsertPITR(ctx, store.UpsertPITRParams{

		ServiceID: svc.Svc.ID, Enabled: next.Enabled || turnOff || leaving, Days: next.Days, Generation: next.Generation, ServerID: next.ServerID,
		UpdatedBy: next.UpdatedBy, UpdatedAt: next.UpdatedAt,
	}); err != nil {
		return "", err
	}
	finish := leaving && !next.Enabled && s.Unrecorded(svc.Svc.ID)
	summary = fmt.Sprintf("kept %d days of point-in-time restore", next.Days)
	switch {
	case turnOn:
		summary = fmt.Sprintf("turned on point-in-time restore, %d days", next.Days)
	case turnOff:
		summary = "turned off point-in-time restore; its window ages out"
	case finish:
		summary = "finished turning off point-in-time restore; its window ages out"
	}
	if turnOn || turnOff {
		var onFailed func(context.Context, store.Release, bool)
		if turnOn {
			onFailed = func(ctx context.Context, rel store.Release, oldStopped bool) {
				s.onFailed(ctx, svc, rel, oldStopped, stored, exists)
			}
		}
		restarting, err := turn.Restart(ctx, turnOff, func() {
			s.SetOn(svc.Svc.ID, next.Enabled)
			s.SetLeaving(svc.Svc.ID, turnOff)
		}, onFailed)
		if err != nil {
			return "", errors.Join(err, s.undoTurn(ctx, svc, stored, exists, turnOn))
		}
		unlock()
		if turnOff && !restarting {
			finish = true
		}
	}
	if finish {
		unlock()
		if err := s.finishOff(ctx, svc); err != nil {
			return "", fmt.Errorf("%s no longer archives, but recording point-in-time restore off failed (%w); turn it off again", svc, err)
		}
	}
	return summary, nil
}
