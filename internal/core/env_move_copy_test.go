package core

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/node/fake"
	"github.com/NordTempo/tempoDock/internal/node/remote"
	"github.com/NordTempo/tempoDock/internal/store"
)

// linkedNodes is the store of a hub whose join tokens name their server.
type linkedNodes struct {
	remote.Store
	mu   sync.Mutex
	keys map[string]remote.Server
}

func (l *linkedNodes) Join(_ context.Context, req remote.JoinRequest) (remote.Server, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	srv := remote.Server{ID: int64(len(l.keys) + 1), Name: req.Fingerprint}
	l.keys[req.Fingerprint] = srv
	return srv, nil
}

func (l *linkedNodes) NodeKey(_ context.Context, fingerprint string) (remote.NodeKey, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	srv, ok := l.keys[fingerprint]
	return remote.NodeKey{Server: srv}, ok, nil
}

// linkedRuntimes are fake servers behind real node links. stop takes the
// i-th one offline.
func linkedRuntimes(t *testing.T, rts ...*fake.Runtime) (out []node.Runtime, stop func(i int)) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	id, err := remote.NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	quiet := slog.New(slog.DiscardHandler)
	hub := remote.NewHub(remote.HubOptions{
		Identity: id, Store: &linkedNodes{keys: map[string]remote.Server{}}, Logger: quiet,
		Addrs: func() []string { return []string{ln.Addr().String()} }, OnStatus: func(remote.State) {},
	})
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	t.Cleanup(func() { cancel(); wg.Wait() })
	wg.Go(func() { _ = hub.Serve(ctx, ln) })
	var stops []context.CancelFunc
	for _, rt := range rts {
		token, err := hub.MintJoinToken()
		if err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		link, err := remote.Join(ctx, token.String(), dir, remote.Facts{})
		if err != nil {
			t.Fatal(err)
		}
		n := &remote.Node{DataDir: dir, Runtime: rt, Facts: func(context.Context) (remote.Facts, error) { return remote.Facts{}, nil }, Logger: quiet}
		nodeCtx, stopNode := context.WithCancel(ctx)
		stops = append(stops, stopNode)
		wg.Go(func() { _ = n.Run(nodeCtx) })
		eventually(t, "the node to connect", func() bool { return hub.State(link.ServerID).Status != remote.StatusOffline })
		out = append(out, hub.Client(link.ServerID))
	}
	return out, func(i int) { stops[i]() }
}

// TestStalledCopyEnds: both servers of a copy write and neither reads, over
// real node links, until every buffer between them is full. The copy still
// ends with its budget.
func TestStalledCopyEnds(t *testing.T) {
	t.Parallel()
	p, _, db, _, _ := movePool(t)
	ss, err := p.c.serviceFor(p.ctx, testSystem, db, apitypes.ScopeRead, "testing")
	if err != nil {
		t.Fatal(err)
	}
	var rts []*fake.Runtime
	var stalled [2]atomic.Int64 // when each side last got a write through
	for i := range stalled {
		rt := fake.New()
		rt.OnJobContext(func(ctx context.Context, spec node.JobSpec) (node.JobResult, error) {
			b := make([]byte, 64<<10)
			for ctx.Err() == nil {
				if _, err := spec.Stream.Stdout.Write(b); err != nil {
					return node.JobResult{}, err
				}
				stalled[i].Store(time.Now().UnixNano())
			}
			return node.JobResult{}, ctx.Err()
		})
		rts = append(rts, rt)
	}
	links, _ := linkedRuntimes(t, rts...)
	ctx, cancel := context.WithCancel(p.ctx)
	defer cancel()
	ended := make(chan error, 1)
	go func() {
		_, err := p.c.syncVolume(ctx, ss, store.EnvironmentMove{}, links[0], links[1], "data", syncVolRoot, syncFinal)
		ended <- err
	}()
	eventually(t, "both directions to stall", func() bool {
		quiet := time.Now().Add(-300 * time.Millisecond).UnixNano()
		a, b := stalled[0].Load(), stalled[1].Load()
		return a > 0 && b > 0 && a < quiet && b < quiet
	})
	cancel()
	select {
	case err := <-ended:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("the copy ended with %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the copy never ended: both servers wait for each other")
	}
}

// TestCopyFailsWhenOneSideDoes: over real node links, a server whose job
// fails or that goes offline in the middle of a copy ends the other's job
// too, and the error is the one of the server that failed.
func TestCopyFailsWhenOneSideDoes(t *testing.T) {
	t.Parallel()
	p, _, db, _, _ := movePool(t)
	ss, err := p.c.serviceFor(p.ctx, testSystem, db, apitypes.ScopeRead, "testing")
	if err != nil {
		t.Fatal(err)
	}
	const source, target = 0, 1
	for name, tc := range map[string]struct {
		fails   int
		offline bool
		want    string
	}{
		"the target's job":   {target, false, "write it on the target: exit code 1: dock-sync: no space left"},
		"the source's job":   {source, false, "read it on the source: exit code 1: dock-sync: no space left"},
		"the target is gone": {target, true, "write it on the target: the server is offline"},
		"the source is gone": {source, true, "read it on the source: the server is offline"},
	} {
		for _, mode := range []syncMode{syncLive, syncFinal} {
			t.Run(strings.TrimSpace(name+" "+string(mode)), func(t *testing.T) {
				t.Parallel()
				rts := []*fake.Runtime{fake.New(), fake.New()}
				links, stop := linkedRuntimes(t, rts...)
				for i, rt := range rts {
					rt.OnJobContext(func(ctx context.Context, spec node.JobSpec) (node.JobResult, error) {
						st := spec.Stream
						// Both sides are in the middle: each has heard the other.
						_, _ = st.Stdout.Write([]byte("hello"))
						if _, err := io.ReadFull(st.Stdin, make([]byte, 5)); err != nil {
							return node.JobResult{}, err
						}
						if i != tc.fails {
							_, _ = io.Copy(io.Discard, st.Stdin)
							_, _ = io.WriteString(st.Stderr, "dock-sync: the other side stopped")
							return node.JobResult{ExitCode: 1}, nil
						}
						if tc.offline {
							stop(i)
							<-ctx.Done()
							return node.JobResult{}, ctx.Err()
						}
						_, _ = io.WriteString(st.Stderr, "dock-sync: no space left")
						return node.JobResult{ExitCode: 1}, nil
					})
				}
				ended := make(chan error, 1)
				go func() {
					_, err := p.c.syncVolume(p.ctx, ss, store.EnvironmentMove{}, links[source], links[target], "data", syncVolRoot, mode)
					ended <- err
				}()
				select {
				case err := <-ended:
					if err == nil || !strings.HasPrefix(err.Error(), tc.want) {
						t.Fatalf("the copy ended with %v", err)
					}
				case <-time.After(10 * time.Second):
					t.Fatal("the copy never ended")
				}
			})
		}
	}
}

// earlyError has to be printed, by whoever wraps it, before the other side
// is told: while the job's output still has a reader.
type earlyError struct{ out io.Writer }

func (e earlyError) Error() string {
	if _, err := e.out.Write(nil); err != nil {
		return "recorded after the other side was told"
	}
	return "disk full"
}

// TestCopyErrorIsTheFirst: the side that failed is recorded before the
// other one can fail for it.
func TestCopyErrorIsTheFirst(t *testing.T) {
	t.Parallel()
	p, _, db, _, _ := movePool(t)
	ss, err := p.c.serviceFor(p.ctx, testSystem, db, apitypes.ScopeRead, "testing")
	if err != nil {
		t.Fatal(err)
	}
	for fails, want := range []string{"read it on the source: disk full", "write it on the target: disk full"} {
		rts := []*fake.Runtime{fake.New(), fake.New()}
		for i, rt := range rts {
			rt.OnJob(func(spec node.JobSpec) (node.JobResult, error) {
				if i == fails {
					return node.JobResult{}, earlyError{spec.Stream.Stdout}
				}
				_, _ = io.Copy(io.Discard, spec.Stream.Stdin)
				return node.JobResult{ExitCode: 1}, nil
			})
		}
		if _, err := p.c.syncVolume(p.ctx, ss, store.EnvironmentMove{}, rts[0], rts[1], "data", syncVolRoot, syncFinal); err == nil || err.Error() != want {
			t.Errorf("the copy ended with %v, want %s", err, want)
		}
	}
}
