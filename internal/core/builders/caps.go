package builders

import (
	"context"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/node/remote"
	"github.com/NordTempo/tempoDock/internal/store"
)

const configureTimeout = 10 * time.Second

// Parallel is how many builds s runs at once: its parallel builds
// setting (ADR 0089 amendment 2026-11-28), or one on a server whose dock
// is too old to be told (before ConfigureBuilderProtocol), which builds
// one at a time.
func (b *Service) Parallel(s store.Server) int {
	if !s.Local && b.d.Host.Remote() && b.d.Host.State(s.ID).Hello.Protocol < remote.ConfigureBuilderProtocol {
		return 1
	}
	return max(int(s.ParallelBuilds), 1)
}

// TooOldToParallel reports whether s is online with a dock that builds one
// at a time, and which version that is.
func (b *Service) TooOldToParallel(s store.Server) (string, bool) {
	if s.Local || !b.d.Host.Remote() {
		return "", false
	}
	st := b.d.Host.State(s.ID)
	return st.Hello.Version, st.Status == remote.StatusOnline && st.Hello.Protocol < remote.ConfigureBuilderProtocol
}

// Configure sends a builder its settings and sets how many builds it runs
// at once. It is called when they change and when the server connects;
// for a server that isn't a builder it does nothing.
func (b *Service) Configure(ctx context.Context, serverID int64) {
	ctx = context.WithoutCancel(ctx)
	defer b.configuring.hold(serverID)()
	srv, err := b.d.Store.GetServer(ctx, serverID)
	if err != nil || !b.CanBuild(srv) {
		return
	}
	srv = b.adoptNodeCaps(ctx, srv)
	rt := b.d.Host.Connected(serverID)
	if rt == nil {
		return
	}
	n := b.Parallel(srv)
	ctx, cancel := context.WithTimeout(ctx, configureTimeout)
	defer cancel()
	s := node.BuilderSettings{Parallel: n}
	if !srv.BuildFromFile {
		s.MemoryMB, s.CPUs = int(srv.BuildMemoryMb), srv.BuildCpus
	}
	if err := rt.ConfigureBuilder(ctx, s); err != nil {
		b.d.Log.Warn("send a builder its settings; it builds one at a time until it reconnects", "server", srv.Name, "err", b.d.Host.NodeErr(serverID, err))
		n = 1
	}
	b.Slots.setSlots(serverID, n)
}

type serverHolds struct {
	mu   sync.Mutex
	held map[int64]chan struct{}
}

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

// AdoptLocalCaps copies the control plane's [buildkit] caps from its config
// file into Dock's settings, once (ADR 0113), and returns its row.
func (b *Service) AdoptLocalCaps(ctx context.Context, srv store.Server) (store.Server, error) {
	bk := b.d.File
	timeout := int64(bk.TimeoutMinutes)
	if timeout <= 0 {
		timeout = 30
	}
	if !srv.BuildFromFile {
		if int(srv.BuildMemoryMb) != bk.MemoryMB || srv.BuildCpus != bk.CPUs || srv.BuildTimeoutMinutes != timeout {
			b.d.Log.Info("[buildkit] memory_mb, cpus and timeout_minutes in the config file are no longer read: Dock's builder settings win; change them with `dock builder update`",
				"server", srv.Name, "memory_mb", srv.BuildMemoryMb, "cpus", srv.BuildCpus, "timeout_minutes", srv.BuildTimeoutMinutes)
		}
		return srv, nil
	}
	err := b.d.Store.Tx(ctx, func(q *store.Queries) error {
		var err error
		if srv, err = q.AdoptFileBuildCaps(ctx, store.AdoptFileBuildCapsParams{BuildMemoryMb: int64(bk.MemoryMB), BuildCpus: bk.CPUs, ID: srv.ID}); err != nil {
			return err
		}
		return q.SetBuildTimeouts(ctx, timeout)
	})
	srv.BuildTimeoutMinutes = timeout
	return srv, err
}

// adoptNodeCaps copies a node's [buildkit] caps from its hello into
// Dock's settings, once (ADR 0113); a node before BuilderCapsProtocol
// doesn't report them and keeps its file's until it does.
func (b *Service) adoptNodeCaps(ctx context.Context, srv store.Server) store.Server {
	if !srv.BuildFromFile || srv.Local || !b.d.Host.Remote() {
		return srv
	}
	f := b.d.Host.State(srv.ID).Hello.Facts
	if f.BuildMemoryMB <= 0 {
		return srv
	}
	got, err := b.d.Store.AdoptFileBuildCaps(ctx, store.AdoptFileBuildCapsParams{BuildMemoryMb: int64(f.BuildMemoryMB), BuildCpus: f.BuildCPUs, ID: srv.ID})
	if err != nil {
		if !store.IsNotFound(err) {
			b.d.Log.Warn("take a builder's caps from its config file", "server", srv.Name, "err", err)
		}
		return srv
	}
	return got
}

// Timeout is how long one build may run on a builder.
func Timeout(builder store.Server) time.Duration {
	if m := builder.BuildTimeoutMinutes; m > 0 {
		return time.Duration(m) * time.Minute
	}
	return 30 * time.Minute
}

// Warm has a builder fetch what builds need before its first one
// (Railpack's images, ADR 0089 amendment), in the background. It is
// called whenever a server may have become a builder that can (the
// control plane at start, a server on connect, one set to build); the
// server skips what it has fetched already. Failures only cost the first
// Railpack build the fetch.
func (b *Service) Warm(ctx context.Context, serverID int64) {
	srv, err := b.d.Store.GetServer(ctx, serverID)
	if err != nil || !b.CanBuild(srv) {
		return
	}
	rt := b.d.Host.Connected(serverID)
	if rt == nil {
		return
	}
	b.d.Go("warming a builder", func() {
		if err := rt.WarmBuilder(b.d.Ctx); err != nil && b.d.Ctx.Err() == nil {
			b.d.Log.Warn("fetch Railpack's images ahead of builds; the first Railpack build fetches them", "server", srv.Name, "err", b.d.Host.NodeErr(serverID, err))
		}
	})
}
