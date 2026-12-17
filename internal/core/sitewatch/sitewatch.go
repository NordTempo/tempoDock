// Package sitewatch follows sites' Dock Analytics events as the
// forwarders pass them to the store (ADR 0037): the live view of a site
// someone watches, and the alerts the events raise (a new error, an error
// spike, a traffic drop).
//
// Core authorizes; a Service never sees an Actor. Core builds one Service
// with New, hands it every forwarded batch (Forwarded), runs its alert
// tick with the statistics tick (Tick) and streams a watched site's view
// (Watch, Follow). What a Service needs from the rest of Dock it asks
// through Deps.Host.
package sitewatch

import (
	"context"
	"log/slog"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
	"github.com/NordTempo/tempoDock/internal/core/alerts"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Host is what a Service needs from the rest of Dock.
type Host interface {
	// Client is the analytics store's client, nil while analytics is off.
	Client() *analytics.Client
	// Ignored says whether a new error group is an ignored issue of its
	// site's service.
	Ignored(ctx context.Context, ne analytics.NewError) bool
	// ReleaseLabels names releases by ID, "web r1".
	ReleaseLabels(ctx context.Context, ids []int64) map[int64]string
}

// Deps is what New needs.
type Deps struct {
	Store  *store.Store
	Log    *slog.Logger
	Alerts *alerts.Service
	Host   Host
	// RefreshEvery is how soon a watched site's view loads again once its
	// events arrive; zero means two seconds.
	RefreshEvery time.Duration
	// Ctx ends when the daemon stops.
	Ctx context.Context
	// Go runs fn in a goroutine that shutdown waits for, recovering a
	// panic in it; Safely runs fn and recovers a panic in it.
	Go     func(what string, fn func())
	Safely func(what string, fn func())
}

// Service is the live views and the analytics alerts. Its zero value is
// only for benchmarks; build one with New.
type Service struct {
	d      Deps
	live   liveSites
	alerts alertState
}

// New returns a Service with nothing watched and no error counted.
func New(d Deps) *Service {
	if d.RefreshEvery == 0 {
		d.RefreshEvery = 2 * time.Second
	}
	return &Service{d: d}
}

// Forwarded takes a batch of events the store just wrote: res is what
// the store said of it, lines the events as the ingest spooled them.
func (s *Service) Forwarded(ctx context.Context, res analytics.WriteResult, lines []byte) {
	s.observe(lines)
	s.written(ctx, res, lines)
}

// Stop runs cancel, which ends Deps.Ctx, so that no view starts loading
// after it: Close calls it before it waits for the daemon's goroutines.
func (s *Service) Stop(cancel func()) {
	s.live.mu.Lock()
	defer s.live.mu.Unlock()
	cancel()
}

func now() time.Time { return time.Now().UTC() }
