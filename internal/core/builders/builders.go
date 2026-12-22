// Package builders is the servers that build images (ADR 0014, ADR 0113):
// their settings, sent to them over the node link, which one builds a
// release, and the queue in front of each. A builder is a server with
// builder set; its caps, build timeout, parallel builds, kinds, limit to
// orgs or projects and scans are its row in Dock's database.
//
// Core authorizes who changes a builder and runs the build itself.
package builders

import (
	"context"
	"log/slog"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/config"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/node/remote"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Host is what builders need from the rest of the daemon.
type Host interface {
	// Remote reports whether other servers can join; without them State
	// isn't asked.
	Remote() bool
	// State is a server's link status and what it said in hello.
	State(serverID int64) remote.State
	Status(s store.Server) apitypes.ServerStatus
	// Connected is a server's runtime, or nil while it is offline; Runtime
	// is the same with an error that says why.
	Connected(serverID int64) node.Runtime
	Runtime(serverID int64) (node.Runtime, error)
	// NodeErr puts a call that failed because its server went offline in
	// words.
	NodeErr(serverID int64, err error) error
	// FanOut calls fn for 0 to n-1 side by side, each under timeout, and
	// waits for them.
	FanOut(ctx context.Context, n int, timeout time.Duration, fn func(ctx context.Context, i int))
	// Publish tells pages that a server's settings changed.
	Publish(ctx context.Context, serverID int64)
	// ScansChanged has queued scans look for a server again.
	ScansChanged()
	// QueueChanged tells orgs' pages that a builder's queue moved.
	QueueChanged(orgs []int64)
}

// Audit records a change in the name of who asked for it.
type Audit func(action, summary string)

// Deps is what New needs.
type Deps struct {
	Store *store.Store
	Log   *slog.Logger
	Host  Host
	// Registry reports whether there is a platform registry: without one
	// an image can't move between servers, so each builds its own.
	Registry bool
	// File is the control plane's [buildkit] section.
	File config.BuildKit
	// Ctx ends when the daemon stops; Go starts a goroutine it waits for.
	Ctx context.Context
	Go  func(what string, fn func())
}

// Service is the builders. New makes one.
type Service struct {
	d Deps
	// Slots is the queue in front of each builder.
	Slots Slots

	configuring serverHolds
}

// New returns d's builders.
func New(d Deps) *Service {
	return &Service{d: d, Slots: Slots{changed: d.Host.QueueChanged}}
}
