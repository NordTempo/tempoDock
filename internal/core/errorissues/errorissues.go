// Package errorissues groups the errors Dock finds into issues per
// service and fingerprint (ADR 0062, "One place for errors"). It finds
// them in three sources:
//
//   - logs: core's log followers find errors in containers' output as
//     it is written and Add them;
//   - frontend: browser errors Dock Analytics collected, read from each
//     batch the forwarder sends the store (Frontend), grouped by the
//     store's own error group, so counts are exact;
//   - traffic: a minute in which a service answered at least
//     trafficErrorMin requests with 5xx, and at least 1 in
//     trafficErrorShare of its requests (Traffic).
//
// A release that fails before it goes live is a source too, but for the
// noise of the failed deploy itself: what the app logged about Dock's
// health probe getting a 404, and what it wrote while Dock stopped it.
// Its log errors wait in the sink while it deploys.
//
// What errparse knows to be no error at all (a bot's request) never gets
// here. An error it knows to happen now and then (Error.Expected) opens
// an issue that is ignored until it spikes, by Dock.
//
// Each source adds to the sink in memory without blocking. On the
// statistics tick (Tick) the sink's issues are written in one
// transaction: a new fingerprint opens an issue, a known one counts again
// and a resolved one regresses. New and regressed issues raise alerts,
// and so does an ongoing one that begins to spike; its alert resolves
// when the spike ends. The sink is bounded per service and in all, and a
// batch opens at most maxNewIssues issues per service, so a flood of
// unique errors can't blow up memory or the table.
//
// Core keeps who may see and change an issue: it picks the rows and
// passes List what the reader may read.
package errorissues

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/NordTempo/tempoDock/internal/core/alerts"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Host is what the error issues need from the rest of the daemon.
type Host interface {
	// HealthPath is the health check path release r was deployed with,
	// "" when it has none or its config can't be read.
	HealthPath(r store.Release) string
}

// Deps is what New needs.
type Deps struct {
	Store  *store.Store
	Log    *slog.Logger
	Host   Host
	Alerts *alerts.Service
}

// Service is the error sink and the issues it writes. New makes one.
type Service struct {
	d     Deps
	sink  sink
	stops stops
	// spikesChecked is the hour endSpikeAlerts last ran in.
	spikesChecked atomic.Int64
}

// New returns the error issues of d's store.
func New(d Deps) *Service { return &Service{d: d} }

// Tick writes the errors added since the last tick and raises their
// alerts, ends the spike alerts of issues no longer spiking and expires
// day-old error alerts. Core calls it on the statistics tick.
func (s *Service) Tick(ctx context.Context, now time.Time) {
	batch, dropped := s.sink.take()
	if dropped > 0 {
		s.d.Log.Warn("errors: dropped errors past the sink's bounds", "errors", dropped)
	}
	if len(batch) > 0 {
		events, err := s.write(ctx, batch, now)
		if err != nil {
			s.d.Log.Warn("errors: store issues", "err", err)
		}
		for _, ev := range events {
			if ev.kind == issueBusy {
				s.spikeAlert(ctx, ev, now)
			} else {
				s.issueAlert(ctx, ev, now)
			}
		}
	}
	s.stops.prune(now)
	s.endSpikeAlerts(ctx, now)
	s.expireAlerts(ctx, now)
}

func now() time.Time { return time.Now().UTC() }
