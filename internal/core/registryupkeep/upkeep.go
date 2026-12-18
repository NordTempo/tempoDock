// Package registryupkeep keeps the platform registry (ADR 0014 section
// 4): at most once per pruneEvery it drops the manifests no release
// keeps and then collects their blobs, it moves the registry's images to
// other storage (ADR 0034), and it raises the alert about the registry's
// bucket (ADR 0084). Builds and pulls share the registry through Use;
// a prune or a migration has it alone, only when none runs.
//
// Core keeps who may start a prune or a migration, and where the
// registry's storage connections are.
package registryupkeep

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
	"github.com/NordTempo/tempoDock/internal/datapanel"
	"github.com/NordTempo/tempoDock/internal/s3"
	"github.com/NordTempo/tempoDock/internal/store"
)

const pruneEvery = time.Hour

// Registry is what the upkeep does to the platform registry; core's
// Registry has it.
type Registry interface {
	Prune(ctx context.Context, keep []string) (deleted int, skipped []error, err error)
	GarbageCollect(ctx context.Context) error
	Migrate(ctx context.Context, to *s3.Bucket, owner string, commit func() error) (objects int, bytes int64, err error)
	Drop(ctx context.Context, storage *s3.Bucket) error
}

// End is storage the registry keeps its images in: the control plane's
// disk ("local", no ID or bucket) or a storage connection's bucket.
type End struct {
	Name   string
	ID     *int64
	Bucket *s3.Bucket
}

// Host is what the upkeep needs from the rest of the daemon.
type Host interface {
	// Storage is where the registry keeps its images now.
	Storage(ctx context.Context) (End, error)
	// ConnectionFailing raises the platform's alert under key about
	// conn; ConnectionWorks resolves it.
	ConnectionFailing(ctx context.Context, key, conn, title, msg, command string)
	ConnectionWorks(ctx context.Context, key string)
	// Audit records what the upkeep did by itself, on the registry.
	Audit(ctx context.Context, action, summary string)
}

// Deps is what New needs.
type Deps struct {
	Store *store.Store
	Log   *slog.Logger
	// Reg is the platform registry; nil when there is none.
	Reg    Registry
	Host   Host
	Alerts *alerts.Service
	// Install is this Dock's install ID, marking a migration's copy.
	Install string
	// KeepReleases is how many releases of a service keep their images.
	KeepReleases int
	// Ctx ends when the daemon stops; Go starts a goroutine it waits for.
	Ctx context.Context
	Go  func(what string, fn func())
}

// Service is the registry's upkeep. New makes one.
type Service struct {
	d    Deps
	gate gate

	mu        sync.Mutex
	pruning   bool
	lastPrune time.Time

	collect bool

	lastPruned int
	lastErr    string

	lastSkipped []string

	migration  *apitypes.RegistryMigration
	migrateIDs [2]*int64
}

// New returns the upkeep of d's registry.
func New(d Deps) *Service { return &Service{d: d} }

func (s *Service) migrating() bool { return s.migration != nil && s.migration.Running }

// Use takes the registry for a build or pull until release is called,
// waiting with ctx while a prune or migration has it.
func (s *Service) Use(ctx context.Context) (release func(), err error) { return s.gate.use(ctx) }

// Busy reports whether a prune or migration has the registry, so a use
// would wait.
func (s *Service) Busy() bool { return s.gate.busy() }

// Hold takes the registry alone (a storage change) until release is
// called; it is refused while builds, pulls, a prune or a migration use
// it.
func (s *Service) Hold() (release func(), err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pruning || s.migrating() || !s.gate.tryHold(nil) {
		return nil, datapanel.Errorf(apitypes.CodeConflict, "the registry is in use (builds, pulls, a prune or a migration); try again once they finish")
	}
	return s.gate.release, nil
}

// Migrating says whether the registry's images are moving from or to
// storage connection id.
func (s *Service) Migrating(id int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.migrating() {
		return false
	}
	for _, m := range s.migrateIDs {
		if m != nil && *m == id {
			return true
		}
	}
	return false
}

// Report fills out's prune and migration state.
func (s *Service) Report(out *apitypes.Registry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out.Pruning = s.pruning
	out.LastPruned = s.lastPruned
	out.LastPruneError = s.lastErr
	out.LastPruneSkipped = slices.Clone(s.lastSkipped)
	out.CollectPending = s.collect
	if m := s.migration; m != nil {
		cp := *m
		out.Migration = &cp
	}
	if !s.lastPrune.IsZero() {
		at := s.lastPrune.UTC().Truncate(time.Second)
		out.LastPruneAt = &at
	}
}

var errPruneYielded = errors.New("the prune stopped early for a build or pull that needs the registry; the next prune goes on")

// MaybePrune starts a prune in the background when the last one is
// pruneEvery old and nothing uses the registry. Core calls it after
// deploys and archives.
func (s *Service) MaybePrune() {
	if s.d.Reg == nil {
		return
	}
	ctx, yield := context.WithCancel(s.d.Ctx)
	s.mu.Lock()
	due := !s.pruning && time.Since(s.lastPrune) >= pruneEvery && s.gate.tryHold(yield)
	s.pruning = s.pruning || due
	s.mu.Unlock()
	if !due {
		yield()
		return
	}
	s.d.Go("pruning the registry", func() {
		defer yield()
		_, _ = s.prune(ctx)
	})
}

// Prune starts a prune now, whenever the last one ran, calls started
// once it has the registry, and audits registry.pruned or
// registry.prune_failed when it ends. It is refused while a prune, a
// migration, builds or pulls use the registry.
func (s *Service) Prune(started func()) error {
	ctx, yield := context.WithCancel(s.d.Ctx)
	s.mu.Lock()
	switch {
	case s.pruning:
		s.mu.Unlock()
		yield()
		return datapanel.Errorf(apitypes.CodeConflict, "the registry is being pruned already; wait for it to finish")
	case s.migrating():
		s.mu.Unlock()
		yield()
		return datapanel.Errorf(apitypes.CodeConflict, "the registry's images are moving to other storage; prune once that finishes")
	case !s.gate.tryHold(yield):
		s.mu.Unlock()
		yield()
		return datapanel.Errorf(apitypes.CodeConflict, "builds or pulls are using the registry; prune once they finish")
	}
	s.pruning = true
	s.mu.Unlock()
	started()
	s.d.Go("pruning the registry", func() {
		defer yield()
		n, err := s.prune(ctx)
		switch {
		case errors.Is(err, errPruneYielded):
			s.d.Host.Audit(s.d.Ctx, "registry.pruned", fmt.Sprintf("pruned %d images no release keeps; a build needed the registry before its garbage collection ended, so the next prune collects", n))
		case err != nil:
			s.d.Host.Audit(s.d.Ctx, "registry.prune_failed", fmt.Sprintf("registry prune failed: %v", err))
		default:
			s.d.Host.Audit(s.d.Ctx, "registry.pruned", fmt.Sprintf("pruned %d images no release keeps", n))
		}
	})
	return nil
}

func (s *Service) prune(ctx context.Context) (n int, err error) {
	var skipped []error
	defer func() {
		if err != nil && ctx.Err() != nil && s.d.Ctx.Err() == nil {
			err = errPruneYielded
		}
		s.gate.release()
		if errors.Is(err, errPruneYielded) {
			s.mu.Lock()
			s.pruning, s.lastPruned = false, n
			s.mu.Unlock()
			s.d.Log.Info("registry prune stopped early: a build or pull needs the registry; the next prune goes on")
			return
		}
		if err != nil {
			s.d.Log.Warn("registry prune", "err", err)
		}
		for _, e := range skipped {
			s.d.Log.Warn("registry prune skipped an image", "err", e)
		}
		s.mu.Lock()
		s.pruning, s.lastPruned, s.lastErr = false, n, ""
		if err != nil {
			s.lastErr = err.Error()
		} else {
			s.lastPrune = time.Now()
			s.lastSkipped = nil
			for _, e := range skipped {
				s.lastSkipped = append(s.lastSkipped, e.Error())
			}
		}
		s.mu.Unlock()

		switch {
		case err != nil:
			s.d.Host.ConnectionFailing(ctx, "registry:prune", "registry:prune", "The registry's prune is failing",
				fmt.Sprintf("Pruning old images from the platform registry failed: %v. Its storage keeps growing until a prune works; the next deploy tries again.", err), "dock registry prune")
		case len(skipped) > 0:
			s.d.Host.ConnectionFailing(ctx, "registry:prune", "registry:prune", "The registry's prune skipped images it couldn't read",
				fmt.Sprintf("The prune passed over what it couldn't read or delete, and pruned the rest: %s. Those images stay in storage until a prune gets through them; the next one tries again. One that keeps failing is likely an object stuck in the registry's bucket.", skippedSummary(skipped)), "dock registry prune")
		default:
			s.d.Host.ConnectionWorks(ctx, "registry:prune")
		}
	}()
	keep, err := s.d.Store.ListKeptDigests(ctx, int64(s.d.KeepReleases))
	if err != nil {
		return 0, err
	}
	if len(keep) == 0 {
		return 0, nil
	}
	n, skipped, err = s.d.Reg.Prune(ctx, keep)
	s.mu.Lock()
	collect := s.collect || n > 0
	s.collect = collect
	s.mu.Unlock()
	if n > 0 {
		s.d.Log.Info("registry: pruned images no release keeps", "manifests", n)
	}
	if err != nil || !collect {
		return n, err
	}
	if err := s.d.Reg.GarbageCollect(ctx); err != nil {
		return n, fmt.Errorf("garbage collection: %w", err)
	}
	s.mu.Lock()
	s.collect = false
	s.mu.Unlock()
	return n, nil
}

func skippedSummary(skipped []error) string {
	const shown = 3
	parts := make([]string, 0, shown)
	for _, e := range skipped[:min(len(skipped), shown)] {
		parts = append(parts, e.Error())
	}
	sum := strings.Join(parts, "; ")
	if more := len(skipped) - shown; more > 0 {
		sum += fmt.Sprintf("; and %d more (see the daemon's log)", more)
	}
	return sum
}
