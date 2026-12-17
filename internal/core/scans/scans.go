// Package scans is Dock's image vulnerability scanner (ADR 0074): the
// worker that attaches live releases to scans, makes each image's SBOM
// and matches it on a builder, keeps the builders' vulnerability
// databases, and checks base image tags once a day.
//
// Core authorizes and audits; a Service never sees an Actor. Core builds
// one Service with New, starts it with Start, and calls back into it
// through the exported methods. What a Service needs from the rest of
// Dock it asks through Deps.Host.
//
// The rule everything here serves: a scan never makes a build or deploy
// slower. So
//
//   - every build, deploy, wake and environment move counts itself busy
//     (Busy/Done) for as long as it runs: a lock and a counter, and the
//     running scan's cancel, which kills its job container on the
//     builder. That is all a deploy pays: it takes nothing the scanner
//     holds and waits for nothing;
//   - the scanner starts work only when nothing has been busy anywhere on
//     the platform for [scan] quiet_seconds, one job at a time, and
//     checks again before each step;
//   - a preempted scan goes back to the queue as it was, without counting
//     as an attempt.
//
// The worker is one goroutine that exists only while there is work, like
// the job scheduler: a deploy ending kicks it (its release may have gone
// live with an image never scanned), it waits for the quiet minute,
// attaches live releases to scans (one per image), runs what is queued
// and exits. With nothing queued an idle daemon has no goroutine and no
// timer for scanning.
package scans

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/config"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

const (
	retryFirst = 10 * time.Minute
	retryMax   = 24 * time.Hour
	attempts   = 5

	syncBatch = 200
)

// Deps is what a Service needs from the rest of Dock.
type Deps struct {
	Store *store.Store
	Log   *slog.Logger
	Host  Host
	// Config is the [scan] section.
	Config config.Scan
	// Tool is the image that removes a vulnerability database from a
	// builder: the backup tool's.
	Tool string
	// DataDir keeps the SBOMs and an imported database archive.
	DataDir string
	// Install labels the scan jobs' containers with their control plane.
	Install string
	// Quiet, when positive, replaces Config.QuietSeconds; tests shorten it.
	Quiet time.Duration
	// Ctx ends when the daemon stops.
	Ctx context.Context
	// Go runs fn in a goroutine that shutdown waits for, recovering a
	// panic in it; Safely runs fn and recovers a panic in it.
	Go     func(what string, fn func())
	Safely func(what string, fn func())
}

// Host is the part of core a Service calls back into: servers, the
// registry, vulnerability alerts, live events and image updates.
type Host interface {
	// Runtime is a connected server's runtime, nil when it is offline.
	Runtime(serverID int64) node.Runtime
	// DiskFull says whether a server's disk is too full for new work.
	DiskFull(serverID int64) bool
	// CanBuild says whether a server builds images.
	CanBuild(s store.Server) bool
	// Registry says whether the platform registry is on.
	Registry() bool
	// RegistryRef is ref at digest in the platform registry.
	RegistryRef(ref, digest string) string
	// DockNamed says whether ref names an image Dock built.
	DockNamed(ref string) bool
	// PullOptions are the credentials srv pulls ref with for an org.
	PullOptions(ctx context.Context, orgID int64, ref string, srv store.Server) (node.PullOptions, error)
	// HoldRegistry keeps the platform registry up until release is
	// called, when ref is in it; for any other ref it does nothing.
	HoldRegistry(ctx context.Context, ref string) (release func(), err error)
	// NodeErr is a server's error as people read it.
	NodeErr(serverID int64, err error) error
	// VulnAlerts raises and resolves the vulnerability alerts of scan's
	// live releases (of serviceID's alone, when not zero) after a match:
	// rematched for a known image matched again, which alerts on fresh
	// findings only.
	VulnAlerts(ctx context.Context, scan store.ImageScan, rematched bool, fresh map[FindingKey]bool, serviceID int64)
	// PublishScan and PublishScans send scans' live events.
	PublishScan(ctx context.Context, row store.ImageScan)
	PublishScans(ctx context.Context, rows []store.ImageScan)
	// AutoUpdate updates the services that follow a tag that moved.
	AutoUpdate(ctx context.Context)
}

// Service is the image scanner. Its zero value is not usable: use New.
type Service struct {
	d Deps

	mu sync.Mutex

	busy     int
	lastBusy time.Time

	cancel context.CancelFunc

	running bool
	kick    chan struct{}

	enabled bool

	db map[int64]time.Time

	refreshAt time.Time
	// imported is the sha256 of the database archive an operator imported
	// last, "" for none (ADR 0074 phase 3).
	imported string

	tagsChecked time.Time
}

// New is a Service on d. It does nothing until Start.
func New(d Deps) *Service {
	return &Service{d: d, kick: make(chan struct{}, 1), db: map[int64]time.Time{}}
}

// Busy marks a build, deploy, wake or move running, and stops a running
// scan. Call Done when it ends.
func (s *Service) Busy() {
	s.mu.Lock()
	s.busy++
	if s.cancel != nil {
		s.cancel()
	}
	s.mu.Unlock()
}

// Done ends what Busy marked, and kicks the scanner.
func (s *Service) Done() {
	s.mu.Lock()
	s.busy--
	s.lastBusy = time.Now()
	s.mu.Unlock()
	s.Kick()
}

// Kick has the scanner look for work: it starts the worker when scanning
// is on and none runs.
func (s *Service) Kick() {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.running:
		select {
		case s.kick <- struct{}{}:
		default:
		}
	case s.enabled && s.d.Ctx != nil && s.d.Ctx.Err() == nil:
		s.running = true
		s.d.Go("scanning images", s.run)
	}
}

// KickIfDue kicks the scanner when a database refresh or tag check is
// due; the hourly pass calls it.
func (s *Service) KickIfDue() {
	s.mu.Lock()
	due := s.enabled && !s.refreshAt.IsZero() && !now().Before(s.refreshAt)
	s.mu.Unlock()
	if due {
		s.Kick()
	}
}

// Start reads the scanner's settings, requeues scans a restart cut short
// and kicks the scanner.
func (s *Service) Start(ctx context.Context) {
	on, err := s.d.Store.GetScanning(ctx)
	if store.IsNotFound(err) {
		on, err = 1, nil
	}
	if err != nil {
		s.d.Log.Error("read the scanning setting", "err", err)
		return
	}
	if err := s.d.Store.RequeueInterruptedScans(ctx); err != nil {
		s.d.Log.Error("requeue scans", "err", err)
	}

	tmps, _ := filepath.Glob(filepath.Join(s.d.DataDir, "sboms", ".sbom-*"))
	for _, f := range tmps {
		_ = os.Remove(f)
	}
	imported, err := s.d.Store.GetScanDatabaseImport(ctx)
	if err != nil && !store.IsNotFound(err) {
		s.d.Log.Error("read the imported database", "err", err)
	}

	var tagsChecked time.Time
	if last, err := s.d.Store.GetTagsChecked(ctx); err != nil && !store.IsNotFound(err) {
		s.d.Log.Error("read the last tag check", "err", err)
	} else if last > 0 {
		tagsChecked = time.Unix(last, 0)
	}
	s.mu.Lock()
	s.enabled = on != 0
	s.imported = imported
	s.tagsChecked = tagsChecked
	s.lastBusy = time.Now()
	s.mu.Unlock()
	s.Kick()
}

// Enabled says whether scanning is on.
func (s *Service) Enabled() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.enabled
}

// SetEnabled turns scanning on, kicking the scanner, or off, stopping a
// running scan at once. The caller stores the setting.
func (s *Service) SetEnabled(on bool) {
	s.mu.Lock()
	s.enabled = on
	if !on && s.cancel != nil {
		s.cancel()
	}
	s.mu.Unlock()
	if on {
		s.Kick()
	}
}

// Imported is the sha256 of the database archive an operator imported
// last, "" for none.
func (s *Service) Imported() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.imported
}

// Waiting says whether a build or deploy, or the quiet period after one,
// holds scans back now.
func (s *Service) Waiting() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.busy > 0 || time.Since(s.lastBusy) < s.quietFor()
}

// SBOMPath is where a scan's gzipped SBOM is kept.
func (s *Service) SBOMPath(scanID int64) string {
	return filepath.Join(s.d.DataDir, "sboms", strconv.FormatInt(scanID, 10)+".json.gz")
}

func (s *Service) quietFor() time.Duration {
	if s.d.Quiet > 0 {
		return s.d.Quiet
	}
	if q := s.d.Config.QuietSeconds; q > 0 {
		return time.Duration(q) * time.Second
	}
	return time.Minute
}

func (s *Service) wait() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.busy > 0 {
		return -1
	}
	if left := s.quietFor() - time.Since(s.lastBusy); left > 0 {
		return left
	}
	return 0
}

func (s *Service) step() (ctx context.Context, end func(), ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.busy > 0 || !s.enabled {
		return nil, nil, false
	}
	ctx, cancel := context.WithCancel(s.d.Ctx)
	s.cancel = cancel
	return ctx, func() {
		s.mu.Lock()
		s.cancel = nil
		s.mu.Unlock()
		cancel()
	}, true
}

func (s *Service) run() {
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	for {
		wait := s.wait()
		if wait == 0 {
			more, retry := false, now().Add(time.Minute)
			s.d.Safely("a pass of the image scanner", func() { more, retry = s.pass() })
			if s.d.Ctx.Err() != nil {
				return
			}
			if more {
				continue
			}
			if retry.IsZero() {
				if s.stop() {
					return
				}
				continue
			}
			wait = max(time.Until(retry), time.Second)
		}
		var wake <-chan time.Time
		if wait > 0 {
			timer.Reset(wait)
			wake = timer.C
		}
		select {
		case <-s.d.Ctx.Done():
			timer.Stop()
			return
		case <-s.kick:
			timer.Stop()
		case <-wake:
		}
	}
}

func (s *Service) stop() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case <-s.kick:
		return false
	default:
		s.running = false
		return true
	}
}

func (s *Service) pass() (more bool, retry time.Time) {
	ctx, end, ok := s.step()
	if !ok {
		return false, time.Time{}
	}
	defer end()
	if err := s.Sync(ctx); err != nil {
		if ctx.Err() == nil {
			s.d.Log.Error("attach releases to scans", "err", err)
		}
		return s.preempted(ctx), time.Time{}
	}
	builders, prod, nonProd := s.builders(ctx)
	if len(builders) == 0 {
		return false, time.Time{}
	}
	if srv, ok := s.importDue(builders); ok {
		s.importDatabase(ctx, srv)
		return true, time.Time{}
	}
	n := now()
	if srv, ok := s.refreshDue(builders, n); ok {
		s.refreshDatabase(ctx, srv)
		return true, time.Time{}
	}
	if s.tagCheckDue(n) {
		s.checkTags(ctx, builders[0])
		return true, time.Time{}
	}
	row, err := s.d.Store.NextImageScan(ctx, store.NextImageScanParams{Now: new(n.Unix()), ProductionBuilder: boolInt(prod), NonProductionBuilder: boolInt(nonProd)})
	if store.IsNotFound(err) {
		due, err := s.d.Store.NextImageScanRetry(ctx, new(n.Unix()))
		if err != nil || due == 0 {
			return false, time.Time{}
		}
		return false, time.Unix(due, 0)
	}
	if err != nil {
		s.d.Log.Error("next scan", "err", err)
		return false, time.Time{}
	}
	s.Scan(ctx, row, builders)
	return true, time.Time{}
}

func (s *Service) preempted(ctx context.Context) bool {
	return ctx.Err() != nil && s.d.Ctx.Err() == nil
}

func (s *Service) labels() node.Labels { return node.Labels{ControlPlane: s.d.Install} }

func (s *Service) images() node.ScanImages {
	return node.ScanImages{Syft: s.d.Config.SyftImage, Grype: s.d.Config.GrypeImage, Tool: s.d.Tool}
}

func (s *Service) limits(timeout time.Duration) node.ScanLimits {
	mb := s.d.Config.MemoryMB
	if mb <= 0 {
		mb = 1024
	}
	return node.ScanLimits{MemoryBytes: int64(mb) << 20, Timeout: timeout}
}

func now() time.Time { return time.Now().UTC() }

func boolInt(b bool) int64 {
	if b {
		return 1
	}
	return 0
}
