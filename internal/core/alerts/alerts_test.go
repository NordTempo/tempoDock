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
