// Package alerts keeps Dock's alerts (ADR 0020): the open ones, in memory
// and in the DB, and how a signal raises, updates, clears and resolves
// one. What raises them (the bus, the statistics tick, uptime) and where
// they are sent (channels, status pages) is core's, behind Host.
//
// An alert's key names its condition (disk:<server ID>, deploy:<service>);
// at most one alert per key is open. Raising an open key updates the
// alert in place, resolving it closes it. Each change is written,
// published and handed to Host.Notify.
//
// Alerts are kept calm (ADR 0097). An alert counts how many times its
// condition occurred while it was open (alerts.count). One of a kind that
// flaps (Settles) doesn't resolve when its condition clears: it is marked
// cleared and Settle resolves it once it stayed clear for Deps.Settle; a
// condition back sooner is the same alert, counted again, and nothing is
// sent. A deploy or backup failing again while its alert is open counts
// too and sends "repeated".
//
// An alert belongs to an org or to the platform (ADR 0062), decided by
// what it names when it opens: one about a project or service is that
// org's, for its members and its channels; one about a server or Dock
// itself is the platform's, for operators and platform channels.
package alerts

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Signal raises or resolves the alert under Key. ProjectID, ServiceID or
// OrgID say whose it is; none makes it the platform's.
type Signal struct {
	Key      string
	Kind     apitypes.AlertKind
	Severity apitypes.AlertSeverity
	Title    string

	Message string
	Command string
	Target  *apitypes.AlertTarget

	Project, Environment, Service, Server string
	ProjectID, ServiceID                  int64

	OrgID int64

	Resolve bool
	// Gone, with Resolve, says what the alert was about is gone (a check
	// removed), so it resolves at once instead of settling (ADR 0097).
	Gone bool
}

// Cause is the diagnosis (ADR 0071) of an open alert's condition: Raise
// adds its summary to the message and points at its command and release.
type Cause struct {
	Release          int64
	Summary, Command string
}

// Host is what the alerts need from the rest of the daemon.
type Host interface {
	// ProjectName is a project's current name, name when it is unknown.
	ProjectName(projectID int64, name string) string
	// EnvironmentName is the current name of a service's environment, name
	// when it is unknown.
	EnvironmentName(serviceID int64, name string) string
	// Muted is the maintenance window holding a new alert from the
	// channels (ADR 0073), 0 for none.
	Muted(s Signal) int64
	// Publish sends an alert's change to those who see it.
	Publish(a store.Alert)
	// Opened and Resolved tell the status pages (ADR 0073).
	Opened(ctx context.Context, a store.Alert)
	Resolved(ctx context.Context, a store.Alert)
	// Notify sends an alert's change (opened, escalated, repeated,
	// resolved) to its channels.
	Notify(ctx context.Context, a store.Alert, event string, now time.Time)
}

// Deps are what New needs.
type Deps struct {
	Store *store.Store
	Log   *slog.Logger
	Host  Host
	// Settle is how long a flapping alert's condition stays clear before
	// it resolves ([alerts] settle_minutes); zero resolves at once.
	Settle time.Duration
}

// Service holds the open alerts. Its methods are safe to call at once.
type Service struct {
	d Deps

	// writes is held for reading by every alert write and for writing by
	// Exclusive.
	writes sync.RWMutex

	mu     sync.Mutex
	open   map[string]store.Alert
	busy   map[string]chan struct{}
	causes map[string]Cause
}

// New returns the alerts with none open: Load reads the open ones.
func New(d Deps) *Service {
	return &Service{d: d, open: map[string]store.Alert{}, busy: map[string]chan struct{}{}, causes: map[string]Cause{}}
}

// Load reads the open alerts from the DB.
func (s *Service) Load(ctx context.Context) error {
	rows, err := s.d.Store.ListOpenAlerts(ctx)
	if err != nil {
		return fmt.Errorf("load alerts: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range rows {
		s.open[r.Key] = r
	}
	return nil
}

// Open returns the open alert under key.
func (s *Service) Open(key string) (store.Alert, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.open[key]
	return a, ok
}

// Find returns the open alerts match lets through (all for nil), in no
// order. match runs under the service's lock: it must not call it.
func (s *Service) Find(match func(store.Alert) bool) []store.Alert {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []store.Alert
	for _, a := range s.open {
		if match == nil || match(a) {
			out = append(out, a)
		}
	}
	return out
}

// Exclusive waits for the alert writes under way and holds off new ones
// until unlock: for a rename or deletion that rewrites alert rows itself.
func (s *Service) Exclusive() (unlock func()) {
	s.writes.Lock()
	return s.writes.Unlock
}

// Put replaces open alerts with rows the caller wrote, under Exclusive.
func (s *Service) Put(rows ...store.Alert) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range rows {
		s.open[r.Key] = r
	}
}

// Forget drops the open alerts gone with deleted rows, under Exclusive.
func (s *Service) Forget(gone func(store.Alert) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, a := range s.open {
		if gone(a) {
			delete(s.open, key)
		}
	}
}

// Unmute takes the open alerts whose maintenance window no longer runs
// off it (running says which do) and returns them, for the caller to
// write and send.
func (s *Service) Unmute(running func(window int64) bool) []store.Alert {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []store.Alert
	for key, a := range s.open {
		if a.MutedBy != nil && !running(*a.MutedBy) {
			a.MutedBy = nil
			s.open[key] = a
			out = append(out, a)
		}
	}
	return out
}

// SetCause records the diagnosed cause of the condition under key, for
// as long as its alert is open.
func (s *Service) SetCause(key string, c Cause) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.causes[key] = c
}

// ForgetCause drops the cause under key: what comes next has its own.
func (s *Service) ForgetCause(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.causes, key)
}

// HasCause says whether the condition under key was diagnosed.
func (s *Service) HasCause(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.causes[key]
	return ok
}

// hold makes the caller the only one changing the alert under key until
// it calls release; ok is false when ctx ended first.
func (s *Service) hold(ctx context.Context, key string) (release func(), ok bool) {
	for {
		s.mu.Lock()
		running, busy := s.busy[key]
		if !busy {
			done := make(chan struct{})
			s.busy[key] = done
			s.mu.Unlock()
			return func() {
				s.mu.Lock()
				delete(s.busy, key)
				s.mu.Unlock()
				close(done)
			}, true
		}
		s.mu.Unlock()
		select {
		case <-running:
		case <-ctx.Done():
			return nil, false
		}
	}
}
