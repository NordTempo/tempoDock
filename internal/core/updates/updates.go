// Package updates updates Dock from the console (ADR 0028). The control
// plane checks its release source when asked (cached for checkTTL),
// stages a release for every server it updates, and hands its own update
// to the root updater (internal/updater) by writing a request; the
// updater restarts it and reports back through Finished. Nodes are
// updated over their link afterwards, one at a time. Nothing here runs
// while nobody updates.
//
// Core authorizes and audits what people ask for; a Service never sees
// an Actor.
package updates

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/alerts"
	"github.com/NordTempo/tempoDock/internal/datapanel"
	"github.com/NordTempo/tempoDock/internal/node/remote"
	"github.com/NordTempo/tempoDock/internal/store"
	"github.com/NordTempo/tempoDock/internal/update"
	"github.com/NordTempo/tempoDock/internal/version"
)

const (
	checkTTL = 15 * time.Minute

	stageTimeout = 15 * time.Minute

	pickupTimeout = 30 * time.Second

	holdLimit = 25 * time.Minute

	nodeOnlineWait = time.Minute

	nodeUpdateTimeout = 6 * time.Minute
)

const (
	nodeUpdating = "updating"
	nodeUpdated  = "updated"
	nodeFailed   = "failed"
	nodeSkipped  = "skipped"
)

// Nodes is the links to the remote servers, the part updates use.
type Nodes interface {
	// State is a server's link status and what it said in hello.
	State(serverID int64) remote.State
	// WaitOnline waits until a server is online, or ctx ends.
	WaitOnline(ctx context.Context, serverID int64) error
	// UpdateNode sends a server a release and waits for it to come back.
	UpdateNode(ctx context.Context, serverID int64, u remote.NodeUpdate) (remote.Hello, error)
}

// Host is what a Service needs from the rest of Dock.
type Host interface {
	// Nodes is the remote servers' links, nil while there are none.
	Nodes() Nodes
	// ServerStatus is a server's link status as the console shows it.
	ServerStatus(s store.Server) apitypes.ServerStatus
	// ServerLinkChanged tells the console a server's link changed.
	ServerLinkChanged(ctx context.Context, serverID int64)
	// Audit records what the system did to target.
	Audit(ctx context.Context, action, target, summary string)
	// Publish sends the operators the update's status.
	Publish(st apitypes.UpdateStatus)
}

// Deps is what New needs.
type Deps struct {
	Store  *store.Store
	Log    *slog.Logger
	Host   Host
	Alerts *alerts.Service
	// DataDir holds the update's files (update.Dir) and staged releases.
	DataDir string
	// Source lists and downloads releases. PathUnit is the updater's
	// systemd path unit, whose existence says the updater is installed.
	Source   update.Source
	PathUnit string
	// DrainWait is how long the hold waits for changes admitted before
	// it; zero is a minute.
	DrainWait time.Duration
	// Ctx is the daemon's life: an update stops with it. Go starts an
	// update, recovering a panic, in a goroutine the daemon waits for.
	Ctx context.Context
	Go  func(what string, fn func())
}

// Service runs Dock's updates. Make one with New.
type Service struct {
	d Deps

	checkMu sync.Mutex

	mu        sync.Mutex
	checkedAt time.Time
	releases  []update.Release
	checkErr  error

	running *apitypes.UpdateRun

	holdSince time.Time

	changes int
	drained chan struct{}

	last *update.Result

	nodes map[int64]nodeUpdate
}

type nodeUpdate struct {
	state, err string
	until      time.Time
}

// New returns the updates service; LoadLast then Finished pick up an
// update that ended while the daemon was down.
func New(d Deps) *Service {
	d.PathUnit = cmp.Or(d.PathUnit, update.PathUnit)
	d.DrainWait = cmp.Or(d.DrainWait, time.Minute)
	return &Service{d: d, nodes: map[int64]nodeUpdate{}}
}

// Source is the release source, for other downloads from it.
func (s *Service) Source() update.Source { return s.d.Source }

// Status describes updating Dock: this version, the newer releases with
// their notes, each server's version and the update running or last
// finished. The release check is reused for 15 minutes unless refresh.
func (s *Service) Status(ctx context.Context, refresh bool) (apitypes.UpdateStatus, error) {
	s.checkReleases(ctx, refresh)
	return s.status(ctx, true)
}

func (s *Service) checkReleases(ctx context.Context, refresh bool) {
	s.checkMu.Lock()
	defer s.checkMu.Unlock()
	s.mu.Lock()
	fresh := !s.checkedAt.IsZero() && time.Since(s.checkedAt) < checkTTL
	s.mu.Unlock()
	if fresh && !refresh {
		return
	}
	rs, err := s.d.Source.Releases(ctx)
	if err != nil && ctx.Err() != nil {
		return
	}
	if err != nil {
		s.d.Log.Warn("check for releases", "source", s.d.Source.String(), "err", err)
	}
	s.mu.Lock()
	s.checkedAt, s.checkErr = time.Now(), err
	if err == nil {
		s.releases = rs
	}
	s.mu.Unlock()
}

func checkWords(err error) (plain, detail string) {
	why, detail := "something went wrong; see the detail and try again", err.Error()
	if se, ok := errors.AsType[*update.SourceError](err); ok {
		why, detail = se.Plain, se.Detail
	}
	return "Couldn't check for releases: " + why + ".", detail
}

func (s *Service) status(ctx context.Context, withReleases bool) (apitypes.UpdateStatus, error) {
	servers, err := s.d.Store.ListServers(ctx)
	if err != nil {
		return apitypes.UpdateStatus{}, err
	}
	channel, err := s.channel(ctx)
	if err != nil {
		return apitypes.UpdateStatus{}, err
	}
	out := apitypes.UpdateStatus{
		Version: version.Version, Source: s.d.Source.String(), Channel: channel, Releases: []apitypes.UpdateRelease{},
		Updater: fileExists(s.d.PathUnit), Servers: make([]apitypes.UpdateServer, 0, len(servers)),
	}
	s.mu.Lock()
	if !s.checkedAt.IsZero() {
		at := s.checkedAt.UTC().Truncate(time.Second)
		out.CheckedAt = &at
	}
	if s.checkErr != nil {
		out.CheckError, out.CheckDetail = checkWords(s.checkErr)
	}
	for _, r := range s.releases {
		if r.Prerelease && channel != apitypes.UpdateChannelNightly {
			continue
		}
		if out.Latest == "" {
			out.Latest = r.Version
		}
		if withReleases && newerThanRunning(r.Version) {
			out.Releases = append(out.Releases, apitypes.UpdateRelease{
				Version: r.Version, Name: r.Name, Notes: r.Notes, URL: r.URL, PublishedAt: r.PublishedAt, Prerelease: r.Prerelease,
			})
		}
	}
	out.Available = out.Latest != "" && newerThanRunning(out.Latest)
	if s.running != nil {
		run := *s.running
		out.Running = &run
	}
	if s.last != nil {
		out.Last = toUpdateResult(*s.last)
	}
	for _, srv := range servers {
		out.Servers = append(out.Servers, s.server(srv, s.nodes[srv.ID]))
	}
	s.mu.Unlock()
	if out.Running == nil {
		var req update.Request
		if update.ReadJSON(update.Dir(s.d.DataDir), update.ApplyingFile, &req) == nil {
			out.Running = &apitypes.UpdateRun{Version: req.Version, Stage: apitypes.UpdateApplying, RequestedBy: req.RequestedBy, StartedAt: req.RequestedAt}
		}
	}
	return out, nil
}

func (s *Service) channel(ctx context.Context) (apitypes.UpdateChannel, error) {
	ch, err := s.d.Store.GetUpdateChannel(ctx)
	if store.IsNotFound(err) {
		return apitypes.UpdateChannelStable, nil
	}
	if err != nil {
		return "", fmt.Errorf("load the update channel: %w", err)
	}
	return apitypes.UpdateChannel(ch), nil
}

// SetChannel switches which releases updates offer: stable, or nightly
// for pre-releases too. A control plane that leaves nightly keeps the
// nightly it runs until a newer release is out. It returns the channel
// it switched from.
func (s *Service) SetChannel(ctx context.Context, by string, ch apitypes.UpdateChannel) (was apitypes.UpdateChannel, err error) {
	switch ch {
	case apitypes.UpdateChannelStable, apitypes.UpdateChannelNightly:
	default:
		return "", invalid("the update channel is stable (releases) or nightly (each night's build too), not %q", ch)
	}
	if was, err = s.channel(ctx); err != nil {
		return "", err
	}
	return was, s.d.Store.SetUpdateChannel(ctx, store.SetUpdateChannelParams{UpdateChannel: string(ch), UpdatedBy: by, UpdatedAt: now()})
}

func (s *Service) server(srv store.Server, nu nodeUpdate) apitypes.UpdateServer {
	out := apitypes.UpdateServer{Name: srv.Name, Local: srv.Local, Status: s.d.Host.ServerStatus(srv), Version: srv.Version, State: nu.state, Error: nu.err}
	if srv.Local {
		out.Version = version.Version
		return out
	}
	if nodes := s.d.Host.Nodes(); nodes != nil {
		if h := nodes.State(srv.ID).Hello; h.Version != "" {
			out.Version = h.Version
			if out.Status == apitypes.ServerOnline && (h.Protocol < remote.UpdateProtocol || h.Arch == "") {
				out.Manual = manualUpdate(version.Version)
			}
		}
	}
	out.Behind = out.Version != "" && out.Version != version.Version && srv.RevokedAt == nil
	if !out.Behind {
		out.Manual = ""
	}
	return out
}

func manualUpdate(v string) string {
	return fmt.Sprintf("on it, with the %s release's dock-install tarball unpacked: sudo ./deploy/install.sh", v)
}

func newerThanRunning(v string) bool {
	return !update.IsRelease(version.Version) || update.Newer(v, version.Version)
}

func toUpdateResult(r update.Result) *apitypes.UpdateResult {
	return &apitypes.UpdateResult{
		From: r.From, To: r.Version, Status: string(r.Status), Error: r.Error, RequestedBy: r.RequestedBy,
		StartedAt: r.StartedAt, FinishedAt: r.FinishedAt, Backup: r.Backup, Log: r.Log,
	}
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// Hold refuses changes while the updater backs up and replaces this
// control plane (ADR 0028): from its request until the updater stops this
// daemon or reports a failure, for at most holdLimit. The backup, taken
// while this daemon runs, is the rollback point, so a change accepted
// after it would be lost on a rollback. The API and MCP hold every
// operation that can change something, and so do the public ones whose
// loss would matter (an invite's sign-up, a password reset), all through
// BeginChange; reads, sign-ins and webhooks carry on.
func (s *Service) Hold() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.holdErr()
}

// BeginChange is Hold for a change that runs on after it is admitted (an
// API operation, an MCP tool): done marks it finished, and the hold waits
// for admitted changes before asking the updater.
func (s *Service) BeginChange() (done func(), err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.holdErr(); err != nil {
		return nil, err
	}
	s.changes++
	return sync.OnceFunc(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.changes--; s.changes == 0 && s.drained != nil {
			close(s.drained)
			s.drained = nil
		}
	}), nil
}

func (s *Service) holdErr() error {
	r := s.running
	if r == nil || r.Stage != apitypes.UpdateApplying || now().Sub(s.holdSince) >= holdLimit {
		return nil
	}
	return datapanel.Errorf(apitypes.CodeUpdating, "Dock is updating to %s and takes no changes until it is back, in a minute or two. Try again then.", r.Version)
}

// Updating reports whether the control plane is updating server id and
// its update is still within its time: its link may drop while the node
// restarts, and that is planned, not an outage.
func (s *Service) Updating(id int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := s.nodes[id]
	return n.state == nodeUpdating && now().Before(n.until)
}

func (s *Service) publish(st apitypes.UpdateStatus) {
	st.Releases = nil
	s.d.Host.Publish(st)
}

func (s *Service) publishStatus() {
	if st, err := s.status(s.d.Ctx, false); err == nil {
		s.publish(st)
	}
}

func invalid(format string, args ...any) error {
	return datapanel.Errorf(apitypes.CodeValidation, format, args...)
}

func now() time.Time { return time.Now().UTC() }
