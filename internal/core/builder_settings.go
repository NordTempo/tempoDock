package core

import (
	"context"
	"time"

	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/node/remote"
	"github.com/NordTempo/tempoDock/internal/store"
)

// maxParallelBuilds bounds a builder's parallel builds: they share one
// BuildKit memory cap, and past a handful each gets too little.
const maxParallelBuilds = 16

// configureTimeout bounds sending a builder its settings: a unary call
// that only sets a value on the server.
const configureTimeout = 10 * time.Second

// parallelBuilds is how many builds s runs at once: its parallel builds
// setting (ADR 0089 amendment 2026-11-28), or one on a server whose dock
// is too old to be told (before ConfigureBuilderProtocol), which builds
// one at a time.
func (c *Core) parallelBuilds(s store.Server) int {
	if !s.Local && c.nodes != nil && c.nodes.State(s.ID).Hello.Protocol < remote.ConfigureBuilderProtocol {
		return 1
	}
	return max(int(s.ParallelBuilds), 1)
}

// tooOldToParallel reports whether s is online with a dock too old to
// build in parallel, and the version it runs.
func (c *Core) tooOldToParallel(s store.Server) (string, bool) {
	if s.Local || c.nodes == nil {
		return "", false
	}
	st := c.nodes.State(s.ID)
	return st.Hello.Version, st.Status == remote.StatusOnline && st.Hello.Protocol < remote.ConfigureBuilderProtocol
}

// configureBuilder sends a builder its settings from Dock's database
// (node.BuilderSettings) and gives it as many build slots. It is called
// whenever they may differ from what the server has: the control plane at
// start, a server on connect (a restarted dock forgot them), and a change
// in `dock server update`. Failures are logged: the server then builds
// one at a time, and the next connect sends them again.
func (c *Core) configureBuilder(ctx context.Context, serverID int64) {
	srv, err := c.store.GetServer(ctx, serverID)
	if err != nil || !c.canBuild(srv) {
		return
	}
	rt := c.connected(serverID)
	if rt == nil {
		return
	}
	n := c.parallelBuilds(srv)
	ctx, cancel := context.WithTimeout(ctx, configureTimeout)
	defer cancel()
	if err := rt.ConfigureBuilder(ctx, node.BuilderSettings{Parallel: n}); err != nil {
		c.log.Warn("send a builder its settings; it builds one at a time until it reconnects", "server", srv.Name, "err", c.nodeErr(serverID, err))
		n = 1
	}
	c.builds.setSlots(serverID, n)
}
