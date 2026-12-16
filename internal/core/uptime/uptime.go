// Package uptime is Dock's uptime checks (ADR 0055): the checks of
// services' domains and outside sites, the probe scheduler, confirmed
// downtime, the per-minute statistics and their rollups.
//
// Core authorizes and audits; a Service never sees an Actor. Core builds
// one Service with New, runs its scheduler with Run, and calls back into
// it through the exported methods. What a Service needs from the rest of
// Dock it asks through Deps.Host.
//
// A project admin adds a URL on one of a service's domains; the scheduler
// has another server probe it every interval. Only confirmed downtime
// counts ("Confirmed downtime"): after a failed probe the check is probed
// again every retry_s seconds, and its failures-th failure in a row
// (repeated once from a second server, when there is one and confirm is
// on) makes it down: an uptime_down alert and a down event from its first
// failure; the next success resolves both. Failures that stop sooner are
// a blip, and a failure the second server doesn't share a probe problem:
// events in the check's history only. Each probe on the interval adds to
// its minute's row in uptime_stats, a failed one only once its run ended,
// as down when it was confirmed and as up otherwise; the statistics tick
// rolls finished hours into hour rows and trims both. A check's state and
// last probe live in memory only: after a restart they are unknown until
// it is probed again.
package uptime

import (
	"context"
	"log/slog"
	"net/netip"
	"strconv"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/datapanel"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Limits and retention of uptime checks and their statistics. Day is the
// length of a day row in uptime_stats, which status pages read too.
const (
	MaxChecks       = 10
	DefaultFailures = 3
	DefaultRetry    = 20 * time.Second

	Minute     = 60
	Hour       = 3600
	Day        = 86400
	KeepMinute = 24 * 3600
)

const (
	orgMaxChecks    = 50
	orgProbes       = 2
	maxProbes       = 8
	minInterval     = 30 * time.Second
	maxInterval     = time.Hour
	defaultInterval = time.Minute
	defaultTimeout  = 10 * time.Second
	maxTimeout      = 30 * time.Second

	maxFailures = 10
	minRetry    = 10 * time.Second
	maxRetry    = time.Minute

	keptIncidents = 5
	keptHistory   = 10

	eventMerge = 10 * time.Minute

	keepEvents = 7 * 24 * time.Hour

	bucket   = 1800
	keepHour = 30 * 24 * 3600
	keepDay  = apitypes.StatusDays * Day

	loadRetry     = time.Minute
	lookupTimeout = 10 * time.Second
	maxProbeError = 200
)

// Deps is what a Service needs from the rest of Dock.
type Deps struct {
	Store *store.Store
	Log   *slog.Logger
	Host  Host
	// Local is the control plane's runtime, which probes when another
	// server can't.
	Local node.Runtime
	// Second is how long a second of an interval or a retry lasts: zero
	// means a second; tests shorten it.
	Second time.Duration
}

// Host is the part of core a Service calls back into: servers, alerts,
// live events, maintenance windows and goroutines.
type Host interface {
	// LocalName is the control plane's server name.
	LocalName() string
	// Runtime is a connected server's runtime, nil when it is offline.
	Runtime(serverID int64) node.Runtime
	// Protocol is the node protocol a connected server speaks.
	Protocol(serverID int64) int
	// ServerLabel names a probing server to an actor (ADR 0027).
	ServerLabel(name string, operator bool) string
	// Asleep says whether an environment sleeps (its checks pause).
	Asleep(envID int64) bool
	// Muted says whether a maintenance window covers a check (ADR 0073).
	Muted(checkID, serviceID int64) bool
	// ProbeKey is the key that signs a probe's session through a
	// protected service (ADR 0030): its access key for a Dock login,
	// unsealed from sealedKey, its probe key for a password.
	ProbeKey(serviceID int64, mode apitypes.AccessMode, sealedKey []byte) ([]byte, error)
	// LookupIP resolves a hostname.
	LookupIP(ctx context.Context, host string) ([]netip.Addr, error)

	// AlertDown raises a check's uptime_down alert.
	AlertDown(ctx context.Context, d Down)
	// ResolveAlert resolves an alert; gone says what it was about is gone.
	ResolveAlert(ctx context.Context, key string, gone bool)
	// ResolveAlertNow resolves an alert at once, without settling.
	ResolveAlertNow(ctx context.Context, key string, at time.Time)
	// AlertOpen says whether a check's uptime_down alert is open.
	AlertOpen(checkID int64) bool
	// OpenDownAlerts are the keys of the open uptime_down alerts.
	OpenDownAlerts() []string

	// Publish sends a check's live event to those who see it.
	Publish(chk store.ListUptimeScheduleRow, ev apitypes.Event)
	// WatchServers signals on changed when a server joins, connects or
	// leaves, until stop is called.
	WatchServers() (changed <-chan struct{}, stop func())
	// Go runs fn in a goroutine that shutdown waits for, recovering a
	// panic in it.
	Go(what string, fn func())
}

// Down is a check's uptime_down alert, raised through Host.AlertDown.
type Down struct {
	Check          store.ListUptimeScheduleRow
	Title, Message string
}

// Target is the service a check belongs to, its caller authorized.
type Target struct {
	Project store.Project
	Env     store.Environment
	Svc     store.Service
}

// String is the target as people write it: project/environment/service.
func (t Target) String() string { return t.Project.Name + "/" + t.Env.Name + "/" + t.Svc.Name }

// Service holds the checks' state and runs their scheduler. Make one with
// New.
type Service struct {
	d Deps

	kick chan struct{}
	wake chan struct{}

	mu sync.Mutex

	inFlight    int
	orgInFlight map[int64]int

	checks map[int64]*checkState

	retries map[int64]time.Time

	rolledTo    int64
	dayRolledTo int64
}

// New makes a Service; Run starts its scheduler.
func New(d Deps) *Service {
	if d.Second <= 0 {
		d.Second = time.Second
	}
	return &Service{d: d, kick: make(chan struct{}, 1), wake: make(chan struct{}, 1), orgInFlight: map[int64]int{}, checks: map[int64]*checkState{}}
}

// Kick makes the scheduler reload the checks: call it after adding,
// changing or removing one, or when a service's checks stop or start
// (archived, asleep, removed).
func (s *Service) Kick() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// Key is the key of a check's uptime_down alert.
func Key(checkID int64) string { return "uptime:" + strconv.FormatInt(checkID, 10) }

type checkState struct {
	running bool

	protected bool

	failures    int64
	held        int64
	heldLatency int64

	since             time.Time
	failedOn, lastErr string
	state             apitypes.UptimeState
	last              *apitypes.UptimeProbe

	blip, problem lastEvent

	downs []downWrite

	flushing bool

	gen, probeGen int
}

type downWrite struct {
	open        bool
	at          time.Time
	err, server string
}

type lastEvent struct {
	id  int64
	end time.Time
}

type uptimeStep int

const (
	stepUp uptimeStep = iota

	stepBlip

	stepRecovered

	stepFailing

	stepDown

	stepStillDown
)

func (st *checkState) step(up, regular bool, at time.Time, latency, failures int64) (s uptimeStep, held, heldLatency, run int64) {
	if up {
		held, heldLatency, run = st.held, st.heldLatency, st.failures
		st.held, st.heldLatency, st.failures = 0, 0, 0
		switch {
		case st.state == apitypes.UptimeDown:
			s = stepRecovered
		case run > 0:
			s = stepBlip
		default:
			s = stepUp
		}
		st.state = apitypes.UptimeUp
		return s, held, heldLatency, run
	}
	if st.failures == 0 {
		st.since = at
	}
	st.failures++
	switch {
	case st.state == apitypes.UptimeDown:
		return stepStillDown, 0, 0, 0
	case st.failures >= failures:
		held, heldLatency = st.held, st.heldLatency
		st.held, st.heldLatency = 0, 0
		st.state = apitypes.UptimeDown
		return stepDown, held, heldLatency, 0
	}
	if regular {
		st.held++
		st.heldLatency += latency
	}
	return stepFailing, 0, 0, 0
}

// Seed puts a check's state in memory, as the scheduler and its probes
// would: for tests and benchmarks that skip the scheduler.
func (s *Service) Seed(checkID int64, state apitypes.UptimeState) {
	s.mu.Lock()
	s.checks[checkID] = &checkState{state: state}
	s.mu.Unlock()
}

// State is a check's state in memory, empty until the scheduler loaded it.
func (s *Service) State(checkID int64) apitypes.UptimeState {
	s.mu.Lock()
	defer s.mu.Unlock()
	if st := s.checks[checkID]; st != nil {
		return st.state
	}
	return ""
}

// Status is a check's state and last probe as shown: down while its
// alert is open even before it was probed again after a restart.
func (s *Service) Status(checkID int64) (apitypes.UptimeState, *apitypes.UptimeProbe) {
	s.mu.Lock()
	st := s.checks[checkID]
	var state apitypes.UptimeState
	var last *apitypes.UptimeProbe
	if st != nil {
		state, last = st.state, st.last
	}
	s.mu.Unlock()
	if state == "" || state == apitypes.UptimeUnknown {
		state = apitypes.UptimeUnknown
		if s.d.Host.AlertOpen(checkID) {
			state = apitypes.UptimeDown
		}
	}
	return state, last
}

func invalid(format string, args ...any) error {
	return datapanel.Errorf(apitypes.CodeValidation, format, args...)
}

func notFound(format string, args ...any) error {
	return datapanel.Errorf(apitypes.CodeNotFound, format, args...)
}

func conflict(format string, args ...any) error {
	return datapanel.Errorf(apitypes.CodeConflict, format, args...)
}

func now() time.Time { return time.Now().UTC() }
