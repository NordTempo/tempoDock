// Package vulns is what image scans' findings mean to an org (ADR 0074,
// phase 2): its ignores, the alerts on new vulnerabilities in live
// images, and how findings read on the Images pages. An image's stored
// findings and counts are its own, shared with every org that runs it;
// each read leaves out what the reader's ignores hide where it runs.
//
// Core authorizes, filters by what an Actor sees and audits; a Service
// never sees an Actor.
package vulns

import (
	"log/slog"
	"time"

	"github.com/NordTempo/tempoDock/internal/core/alerts"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Deps is what New needs.
type Deps struct {
	Store  *store.Store
	Log    *slog.Logger
	Alerts *alerts.Service
}

// Service applies ignores and raises vulnerability alerts. Make one with
// New.
type Service struct{ d Deps }

// New returns the vulnerabilities service.
func New(d Deps) *Service { return &Service{d: d} }

func now() time.Time { return time.Now().UTC() }
