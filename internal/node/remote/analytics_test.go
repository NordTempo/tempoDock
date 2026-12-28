package remote

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/node"
)

// The analytics calls over a real link (ADR 0037): salts go to the node,
// its spool streams to the control plane as it fills and is acknowledged,
// and the store on the node is reachable through the link.
func TestAnalyticsOverTheLink(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	fk := h.rt.Runtime

	salt := bytes.Repeat([]byte{9}, 32)
	if err := h.client.SetAnalytics(ctx, node.AnalyticsConfig{Salts: map[int64][]byte{20391: salt}}); err != nil {
		t.Fatal(err)
	}
	if got := fk.AnalyticsSalts()[20391]; !bytes.Equal(got, salt) {
		t.Fatalf("the node got salts %v", fk.AnalyticsSalts())
	}

	fk.AppendSpool([]byte(`{"k":1,"p":"/a"}`), []byte(`{"k":1,"p":"/b"}`))
	tail, err := h.client.TailSpool(ctx, node.SpoolEvents, 0)
	if err != nil {
		t.Fatal(err)
	}
	b := <-tail
	if b.Count != 2 || b.Position != 2 || string(b.Events) != "{\"k\":1,\"p\":\"/a\"}\n{\"k\":1,\"p\":\"/b\"}" {
		t.Fatalf("first batch = %+v (%q)", b, b.Events)
	}
	// Appended later: streamed without asking again.
	fk.AppendSpool([]byte(`{"k":1,"p":"/c"}`))
	if b = <-tail; b.Count != 1 || b.Position != 3 {
		t.Fatalf("second batch = %+v", b)
	}
	if err := h.client.AckSpool(ctx, node.SpoolEvents, b.Position, b.Count); err != nil || fk.SpoolAcked() != 3 {
		t.Fatalf("ack: %v, node acked %d", err, fk.SpoolAcked())
	}
	// The replay spool streams apart from the events.
	fk.AppendReplay([]byte(`{"g":7,"q":0}`))
	replay, err := h.client.TailSpool(ctx, node.SpoolReplay, 0)
	if err != nil {
		t.Fatal(err)
	}
	if b := <-replay; b.Count != 1 || string(b.Events) != `{"g":7,"q":0}` {
		t.Fatalf("replay batch = %+v", b)
	}
	if err := h.client.AckSpool(ctx, node.SpoolReplay, 1, 1); err != nil || fk.Acked(node.SpoolReplay) != 1 || fk.SpoolAcked() != 3 {
		t.Fatalf("replay ack: %v, acked %d and %d", err, fk.Acked(node.SpoolReplay), fk.SpoolAcked())
	}

	// The store runs from the control plane's binary, sent once.
	bin := filepath.Join(t.TempDir(), "dock-analytics")
	if err := os.WriteFile(bin, []byte("the store"), 0o755); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("the store"))
	spec := node.AnalyticsStoreSpec{Binary: bin, SHA256: hex.EncodeToString(sum[:]), Token: strings.Repeat("t", 32), MemoryBytes: 512 << 20}
	if err := h.client.EnsureAnalyticsStore(ctx, spec); err != nil {
		t.Fatal(err)
	}
	got := fk.AnalyticsStoreSpec()
	onNode := filepath.Join(h.dataDir, "analytics", "bin", "dock-analytics-"+spec.SHA256)
	if got == nil || got.Binary != onNode || got.SHA256 != spec.SHA256 || got.Token != spec.Token {
		t.Fatalf("the node runs %+v", got)
	}
	if b, err := os.ReadFile(onNode); err != nil || string(b) != "the store" {
		t.Fatalf("the node's copy: %q, %v", b, err)
	}
	// The next ensure finds it there: nothing is sent again.
	_ = os.Remove(bin)
	if err := h.client.EnsureAnalyticsStore(ctx, spec); err != nil {
		t.Fatalf("ensure with the binary on the node: %v", err)
	}
	// A binary that doesn't match its hash is refused.
	_ = os.WriteFile(bin, []byte("tampered"), 0o755)
	if err := h.client.EnsureAnalyticsStore(ctx, node.AnalyticsStoreSpec{Binary: bin, SHA256: strings.Repeat("a", 64), Token: spec.Token, MemoryBytes: spec.MemoryBytes}); err == nil || !strings.Contains(err.Error(), "doesn't match") {
		t.Fatalf("a mismatched binary: %v", err)
	}
	hc := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return h.client.DialAnalyticsStore(ctx, node.StoreAnalytics)
	}}}
	resp, err := hc.Get("http://analytics/v1/health")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !strings.Contains(string(body), `"version":"fake"`) {
		t.Fatalf("through the link the store said %q", body)
	}

	// Stopping it keeps the binary for its next start (ADR 0101).
	if err := h.client.StopAnalyticsStore(ctx, node.StoreAnalytics); err != nil || fk.AnalyticsStoreSpec() != nil {
		t.Fatalf("stop: %v, node has %+v", err, fk.AnalyticsStoreSpec())
	}
	if _, err := os.Stat(onNode); err != nil {
		t.Errorf("stopping removed the binary: %v", err)
	}

	// Removing the store takes its binaries with it.
	if err := h.client.RemoveAnalyticsStore(ctx, node.StoreAnalytics); err != nil || fk.AnalyticsStoreSpec() != nil {
		t.Fatalf("remove: %v, node has %+v", err, fk.AnalyticsStoreSpec())
	}
	if _, err := os.Stat(onNode); !os.IsNotExist(err) {
		t.Errorf("the binary stayed on the node: %v", err)
	}
}

// The trace store runs beside the analytics store from the same binary,
// apart in everything else: its own container and data, which removing it
// takes without the analytics store or the binary. A node from before it
// is never asked: it would read the call as the analytics store's.
func TestTraceStoreOverTheLink(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	fk := h.rt.Runtime
	bin := filepath.Join(t.TempDir(), "dock-analytics")
	if err := os.WriteFile(bin, []byte("the store"), 0o755); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("the store"))
	spec := node.AnalyticsStoreSpec{Binary: bin, SHA256: hex.EncodeToString(sum[:]), Token: strings.Repeat("t", 32), MemoryBytes: 512 << 20}
	if err := h.client.EnsureAnalyticsStore(ctx, spec); err != nil {
		t.Fatal(err)
	}
	spec.Kind, spec.MemoryBytes = node.StoreTraces, 384<<20
	if err := h.client.EnsureAnalyticsStore(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if got := fk.TraceStoreSpec(); got == nil || got.Kind != node.StoreTraces || got.MemoryBytes != 384<<20 {
		t.Fatalf("the node runs the trace store as %+v", got)
	}
	hc := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return h.client.DialAnalyticsStore(ctx, node.StoreTraces)
	}}}
	resp, err := hc.Get("http://traces/v1/health")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()

	if err := h.client.RemoveAnalyticsStore(ctx, node.StoreTraces); err != nil || fk.TraceStoreSpec() != nil {
		t.Fatalf("remove: %v, node has %+v", err, fk.TraceStoreSpec())
	}
	onNode := filepath.Join(h.dataDir, "analytics", "bin", "dock-analytics-"+spec.SHA256)
	if _, err := os.Stat(onNode); err != nil || fk.AnalyticsStoreSpec() == nil {
		t.Fatalf("removing the trace store took the binary (%v) or the analytics store (%+v)", err, fk.AnalyticsStoreSpec())
	}

	// Removing the analytics store leaves the binary to a trace store that
	// runs from it.
	if err := h.client.EnsureAnalyticsStore(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if err := h.client.RemoveAnalyticsStore(ctx, node.StoreAnalytics); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(onNode); err != nil {
		t.Fatalf("removing the analytics store took the trace store's binary: %v", err)
	}
	if err := h.client.RemoveAnalyticsStore(ctx, node.StoreTraces); err != nil {
		t.Fatal(err)
	}
	spec.Kind = node.StoreAnalytics
	if err := h.client.EnsureAnalyticsStore(ctx, spec); err != nil {
		t.Fatal(err)
	}

	h.stopNode()
	h.startNode(func(n *Node) { n.protocol = TraceStoreProtocol - 1 })
	waitFor(t, "the older node", func() bool { return h.hub.State(h.id).Hello.Protocol == TraceStoreProtocol-1 && h.client.Online() })
	if err := h.client.RemoveAnalyticsStore(ctx, node.StoreTraces); err == nil || !strings.Contains(err.Error(), "the trace store") {
		t.Fatalf("removing the trace store on an older node = %v", err)
	}
	if fk.AnalyticsStoreSpec() == nil {
		t.Fatal("the older node removed its analytics store")
	}
}

// The trace ingest's key crosses the link with the salts, and the spans
// spool streams like the others; a node from before the trace ingest is
// never tailed for spans.
func TestTraceIngestOverTheLink(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	fk := h.rt.Runtime
	key := bytes.Repeat([]byte{7}, 32)
	if err := h.client.SetAnalytics(ctx, node.AnalyticsConfig{Salts: map[int64][]byte{1: key}, TraceKey: key}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(fk.TraceKey(), key) {
		t.Fatalf("the node's trace key = %x", fk.TraceKey())
	}
	fk.AppendSpans([]byte(`{"org":1}`))
	tail, err := h.client.TailSpool(ctx, node.SpoolSpans, 0)
	if err != nil {
		t.Fatal(err)
	}
	if b := <-tail; b.Count != 1 || string(b.Events) != `{"org":1}` {
		t.Fatalf("spans batch = %+v", b)
	}

	h.stopNode()
	h.startNode(func(n *Node) { n.protocol = TraceIngestProtocol - 1 })
	waitFor(t, "the older node", func() bool { return h.hub.State(h.id).Hello.Protocol == TraceIngestProtocol-1 && h.client.Online() })
	if _, err := h.client.TailSpool(ctx, node.SpoolSpans, 0); err == nil || !strings.Contains(err.Error(), "take spans") {
		t.Fatalf("tailing spans on an older node = %v", err)
	}
}

// receiveHalf starts receiving bin on n and returns once half of it is
// there; finish sends the rest and returns the receive's error.
func receiveHalf(t *testing.T, n *Node, bin string) (finish func() error) {
	t.Helper()
	sum := sha256.Sum256([]byte(bin))
	r, w := io.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- n.receiveAnalyticsBinary(putAnalyticsBinaryRequest{SHA256: hex.EncodeToString(sum[:]), Size: int64(len(bin))}, r)
	}()
	send := func(s string) {
		if _, err := io.WriteString(w, s); err != nil {
			t.Errorf("send the binary: %v", err)
		}
	}
	send(bin[:len(bin)/2])
	return func() error {
		send(bin[len(bin)/2:])
		_ = w.Close()
		return <-done
	}
}

// The analytics and the trace store start at once after an update, and
// each may send the binary they share: both sends work, and starting a
// store meanwhile leaves the one under way alone.
func TestAnalyticsBinaryReceivedTwiceAtOnce(t *testing.T) {
	n := &Node{DataDir: t.TempDir(), Runtime: newTestRuntime()}
	if err := receiveHalf(t, n, "the old store")(); err != nil {
		t.Fatal(err)
	}
	first, second := receiveHalf(t, n, "the new store"), receiveHalf(t, n, "the new store")
	ensure := func(bin string) string {
		t.Helper()
		sum := sha256.Sum256([]byte(bin))
		spec := wireAnalyticsStoreSpec{SHA256: hex.EncodeToString(sum[:]), Token: strings.Repeat("t", 32), MemoryBytes: 512 << 20}
		if err := n.ensureAnalyticsStore(t.Context(), spec); err != nil {
			t.Fatalf("ensure %s: %v", bin, err)
		}
		return n.analyticsBinary(spec.SHA256)
	}
	ensure("the old store")
	if err := first(); err != nil {
		t.Errorf("the first receive: %v", err)
	}
	if err := second(); err != nil {
		t.Errorf("the second receive: %v", err)
	}
	path := ensure("the new store")
	if b, err := os.ReadFile(path); err != nil || string(b) != "the new store" {
		t.Errorf("the binary is %q, %v", b, err)
	}
	if st, err := os.Stat(path); err != nil || st.Mode().Perm()&0o555 != 0o555 {
		t.Errorf("the store's user can't run the binary: %v, %v", st, err)
	}
	if entries, err := os.ReadDir(n.analyticsBinDir()); err != nil || len(entries) != 1 {
		t.Errorf("left in the folder: %v, %v", entries, err)
	}
}

// A receive cut off by a crash leaves its file behind; the node removes
// it when it starts.
func TestAnalyticsBinaryLeftoversGoAtStart(t *testing.T) {
	h := newHarness(t)
	h.stopNode()
	dir := filepath.Join(h.dataDir, "analytics", "bin")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	kept := filepath.Join(dir, analyticsBinaryPrefix+strings.Repeat("a", 64))
	for _, f := range []string{kept, kept + ".partial", kept + ".123.partial"} {
		if err := os.WriteFile(f, []byte("x"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	h.startNode()
	waitFor(t, "the leftovers to go and the binary to stay", func() bool {
		left, err := filepath.Glob(filepath.Join(dir, "*"))
		return err == nil && len(left) == 1 && left[0] == kept
	})
	waitFor(t, "the node to connect, which it notes in its data directory", func() bool { return h.hub.State(h.id).Status != StatusOffline })
}
