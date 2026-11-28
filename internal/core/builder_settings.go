package core

import (
	"context"
	"sync"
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
// (node.BuilderSettings: parallel builds, and BuildKit's caps once Dock
// has them) and gives it as many build slots. It is called
// whenever they may differ from what the server has: the control plane at
// start, a server on connect (a restarted dock forgot them), and a change
// in `dock server update`. Failures are logged: the server then builds
// one at a time, and the next connect sends them again.
//
// One at a time per server (configuring), from the read on: of two calls,
// the last reads the last setting, and the server and its slots end
// with it.
//
// It doesn't end with the caller's context: a setting that was saved
// reaches the server even when the request that saved it is gone.
func (c *Core) configureBuilder(ctx context.Context, serverID int64) {
	ctx = context.WithoutCancel(ctx)
	defer c.configuring.hold(serverID)()
	srv, err := c.store.GetServer(ctx, serverID)
	if err != nil || !c.canBuild(srv) {
		return
	}
	srv = c.adoptNodeBuildCaps(ctx, srv)
	rt := c.connected(serverID)
	if rt == nil {
		return
	}
	n := c.parallelBuilds(srv)
	ctx, cancel := context.WithTimeout(ctx, configureTimeout)
	defer cancel()
	s := node.BuilderSettings{Parallel: n}
	if !srv.BuildFromFile { // else it keeps its file's caps
		s.MemoryMB, s.CPUs = int(srv.BuildMemoryMb), srv.BuildCpus
	}
	if err := rt.ConfigureBuilder(ctx, s); err != nil {
		c.log.Warn("send a builder its settings; it builds one at a time until it reconnects", "server", srv.Name, "err", c.nodeErr(serverID, err))
		n = 1
	}
	c.builds.setSlots(serverID, n)
}

// serverHolds serializes work per server: hold waits for the server's
// previous holder and returns its release. Entries go when released.
type serverHolds struct {
	mu   sync.Mutex
	held map[int64]chan struct{}
}

// hold waits until no one holds id, then holds it until release.
func (h *serverHolds) hold(id int64) (release func()) {
	for {
		h.mu.Lock()
		if h.held == nil {
			h.held = map[int64]chan struct{}{}
		}
		busy, ok := h.held[id]
		if !ok {
			done := make(chan struct{})
			h.held[id] = done
			h.mu.Unlock()
			return func() {
				h.mu.Lock()
				delete(h.held, id)
				h.mu.Unlock()
				close(done)
			}
		}
		h.mu.Unlock()
		<-busy
	}
}

// adoptLocalBuildCaps copies the control plane's [buildkit] caps and
// build timeout from its config file into Dock's settings, once (ADR
// 0113): the timeout goes to every server, since it was the control
// plane's for all builders. Afterwards the settings win, and a file that
// says otherwise gets a line in the log.
func (c *Core) adoptLocalBuildCaps(ctx context.Context, srv store.Server) (store.Server, error) {
	bk := c.cfg.BuildKit
	timeout := int64(bk.TimeoutMinutes)
	if timeout <= 0 {
		timeout = 30
	}
	if !srv.BuildFromFile {
		if int(srv.BuildMemoryMb) != bk.MemoryMB || srv.BuildCpus != bk.CPUs || srv.BuildTimeoutMinutes != timeout {
			c.log.Info("[buildkit] memory_mb, cpus and timeout_minutes in the config file are no longer read: Dock's builder settings win; change them with `dock builder update`",
				"server", srv.Name, "memory_mb", srv.BuildMemoryMb, "cpus", srv.BuildCpus, "timeout_minutes", srv.BuildTimeoutMinutes)
		}
		return srv, nil
	}
	err := c.store.Tx(ctx, func(q *store.Queries) error {
		var err error
		if srv, err = q.AdoptFileBuildCaps(ctx, store.AdoptFileBuildCapsParams{BuildMemoryMb: int64(bk.MemoryMB), BuildCpus: bk.CPUs, ID: srv.ID}); err != nil {
			return err
		}
		return q.SetBuildTimeouts(ctx, timeout)
	})
	srv.BuildTimeoutMinutes = timeout
	return srv, err
}

// adoptNodeBuildCaps copies a node's [buildkit] caps from its hello into
// Dock's settings, once (ADR 0113); a node before BuilderCapsProtocol
// doesn't report them and keeps its file's until it does.
func (c *Core) adoptNodeBuildCaps(ctx context.Context, srv store.Server) store.Server {
	if !srv.BuildFromFile || srv.Local || c.nodes == nil {
		return srv
	}
	f := c.nodes.State(srv.ID).Hello.Facts
	if f.BuildMemoryMB <= 0 {
		return srv
	}
	got, err := c.store.AdoptFileBuildCaps(ctx, store.AdoptFileBuildCapsParams{BuildMemoryMb: int64(f.BuildMemoryMB), BuildCpus: f.BuildCPUs, ID: srv.ID})
	if err != nil {
		if !store.IsNotFound(err) {
			c.log.Warn("take a builder's caps from its config file", "server", srv.Name, "err", err)
		}
		return srv
	}
	return got
}

// buildTimeout is how long a build on builder may run (its build timeout,
// 30 minutes if unset): a builder that hangs fails the deploy instead of
// holding its build slot forever.
func buildTimeout(builder store.Server) time.Duration {
	if m := builder.BuildTimeoutMinutes; m > 0 {
		return time.Duration(m) * time.Minute
	}
	return 30 * time.Minute
}
