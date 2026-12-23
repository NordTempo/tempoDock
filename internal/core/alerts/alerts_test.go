package alerts

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/store"
	"github.com/NordTempo/tempoDock/internal/store/storetest"
)

// host records what the alerts sent.
type host struct {
	mu   sync.Mutex
	sent []string
}

func (h *host) ProjectName(_ int64, name string) string { return name }

func (h *host) EnvironmentName(_ int64, name string) string { return name }
func (h *host) Muted(Signal) int64                          { return 0 }
func (h *host) Publish(store.Alert)                         {}
func (h *host) Opened(context.Context, store.Alert)         {}
func (h *host) Resolved(context.Context, store.Alert)       {}

func (h *host) Notify(_ context.Context, _ store.Alert, event string, _ time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.sent = append(h.sent, event)
}

func (h *host) events() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return strings.Join(h.sent, ",")
}

func newService(t *testing.T, settle time.Duration) (*Service, *host, *store.Store) {
	t.Helper()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "dock.db"))
	t.Cleanup(func() { _ = st.Close() })
	h := &host{}
	return New(Deps{Store: st, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Host: h, Settle: settle}), h, st
}

func mustOpen(t *testing.T, s *Service, key string) store.Alert {
	t.Helper()
	a, ok := s.Open(key)
	if !ok {
		t.Fatalf("%s isn't open", key)
	}
	return a
}

// An alert of a kind that flaps stays open when its condition clears:
// back within the settling time it is the same alert, counted again, with
// nothing sent; once it stayed clear it resolves. A cleared alert keeps
// settling across a reload.
func TestFlappingAlertSettles(t *testing.T) {
	s, h, st := newService(t, 3*time.Minute)
	ctx := t.Context()
	sig := Signal{Key: "server:99", Kind: apitypes.AlertServerOffline, Severity: apitypes.SeverityCritical, Title: "Server edge is offline", Server: "edge"}
	t0 := time.Now()
	at := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }

	s.Raise(ctx, sig, t0)
	s.Resolve(ctx, sig.Key, at(1))
	if a := mustOpen(t, s, sig.Key); a.ClearedAt == nil || a.Count != 1 {
		t.Fatalf("a cleared alert = %+v, want open and cleared", a)
	}
	s.Resolve(ctx, sig.Key, at(2)) // clearing again doesn't restart the wait
	s.Settle(ctx, at(3))
	mustOpen(t, s, sig.Key)

	s.Raise(ctx, sig, at(3))
	a := mustOpen(t, s, sig.Key)
	if a.ClearedAt != nil || a.Count != 2 {
		t.Fatalf("the alert after its condition came back = %+v, want count 2 and not cleared", a)
	}
	s.Resolve(ctx, sig.Key, at(31))

	again := New(Deps{Store: st, Log: s.d.Log, Host: h, Settle: s.d.Settle})
	if err := again.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if b := mustOpen(t, again, sig.Key); b.ID != a.ID || b.ClearedAt == nil || b.Count != 2 {
		t.Fatalf("the alert after a reload = %+v, want the same one, cleared, count 2", b)
	}
	again.Settle(ctx, at(33))
	mustOpen(t, again, sig.Key)
	again.Settle(ctx, at(34))
	if _, ok := again.Open(sig.Key); ok {
		t.Fatal("the alert didn't resolve once it stayed clear")
	}
	if got := h.events(); got != "opened,resolved" {
		t.Fatalf("sent %q, want opened,resolved", got)
	}
}

// A deploy alert whose target changed counts again and sends "repeated";
// one whose severity went up sends "escalated". A resolution by ID leaves
// a newer alert under the key alone.
func TestRepeatedAndEscalatedAlerts(t *testing.T) {
	s, h, _ := newService(t, 0)
	ctx := t.Context()
	now := time.Now()
	sig := Signal{Key: "deploy:service:1", Kind: apitypes.AlertDeployFailed, Severity: apitypes.SeverityWarning, Title: "Deploy failed", Target: &apitypes.AlertTarget{Release: 1}}
	s.Raise(ctx, sig, now)
	s.Raise(ctx, sig, now) // unchanged: nothing written or sent
	sig.Target = &apitypes.AlertTarget{Release: 2}
	s.Raise(ctx, sig, now)
	if a := mustOpen(t, s, sig.Key); a.Count != 2 {
		t.Fatalf("count = %d, want 2", a.Count)
	}
	sig.Severity = apitypes.SeverityCritical
	s.Raise(ctx, sig, now)
	first := mustOpen(t, s, sig.Key)
	s.ResolveNow(ctx, sig.Key, now)
	s.Raise(ctx, sig, now)
	s.ResolveID(ctx, sig.Key, first.ID, now)
	mustOpen(t, s, sig.Key)
	if got := h.events(); got != "opened,repeated,escalated,resolved,opened" {
		t.Fatalf("sent %q", got)
	}
}
