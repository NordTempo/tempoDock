package build

import (
	"context"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"

	"github.com/NordTempo/tempoDock/internal/node"
)

// A build that starts while the limit is 1 runs alone, and keeps others
// out until it ends even after the limit goes up; past that, builds run
// side by side, none alone, up to the limit.
func TestGate(t *testing.T) {
	g := newGate()
	bg := context.Background()
	blocked := func(what string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(bg, 20*time.Millisecond)
		defer cancel()
		if _, err := g.acquire(ctx, nil); err == nil {
			t.Fatalf("%s: a build got in", what)
		}
	}
	if alone, err := g.acquire(bg, nil); err != nil || !alone {
		t.Fatalf("first build: alone %v, %v", alone, err)
	}
	blocked("limit 1")
	g.setLimit(2)
	blocked("raised while one runs alone")

	waited := make(chan struct{}, 1)
	got := make(chan bool)
	go func() {
		alone, _ := g.acquire(bg, func() { waited <- struct{}{} })
		got <- alone
	}()
	<-waited
	if last := g.release(); !last {
		t.Fatal("the build alone wasn't the last")
	}
	if alone := <-got; alone {
		t.Fatal("a build under limit 2 ran alone")
	}
	if alone, err := g.acquire(bg, nil); err != nil || alone {
		t.Fatalf("second side by side: alone %v, %v", alone, err)
	}
	blocked("limit 2 with two running")
	if g.release() || !g.release() {
		t.Fatal("release didn't count down to the last")
	}
}

// New caps wait while a build runs, so BuildKit isn't recreated under it,
// and take effect as the next build starts with none running; with no
// build running they take effect at once.
func TestCapsApplyWhenIdle(t *testing.T) {
	b := &Builder{gate: newGate(), caps: caps{memoryMB: 2048}}
	b.gate.starting = b.applyPending
	bg := context.Background()
	if err := b.ConfigureBuilder(bg, node.BuilderSettings{Parallel: 2, MemoryMB: 4096}); err != nil {
		t.Fatal(err)
	}
	if got := b.capsNow(); got.memoryMB != 4096 {
		t.Fatalf("idle: caps %+v", got)
	}
	if _, err := b.gate.acquire(bg, nil); err != nil {
		t.Fatal(err)
	}
	_ = b.ConfigureBuilder(bg, node.BuilderSettings{Parallel: 2, MemoryMB: 6144, CPUs: 4})
	if got := b.capsNow(); got.memoryMB != 4096 || b.pending == nil {
		t.Fatalf("while building: caps %+v", got)
	}
	if _, err := b.gate.acquire(bg, nil); err != nil { // a second beside it
		t.Fatal(err)
	}
	if got := b.capsNow(); got.memoryMB != 4096 {
		t.Fatalf("a build beside a running one changed the caps: %+v", got)
	}
	b.gate.release()
	b.gate.release()
	if _, err := b.gate.acquire(bg, nil); err != nil {
		t.Fatal(err)
	}
	if got := b.capsNow(); got != (caps{memoryMB: 6144, cpus: 4}) || b.pending != nil {
		t.Fatalf("the next build alone: caps %+v", got)
	}
}

// A running container's caps come from the label it was made with.
func TestLabelCaps(t *testing.T) {
	cfg := &container.Config{Labels: map[string]string{labelConfig: "moby/buildkit:v0.34.1 mem=4096MB cpus=2.5 net=dock_build owner=/var/lib/dock"}}
	if mem, cpus, ok := labelCaps(cfg); !ok || mem != 4096 || cpus != 2.5 {
		t.Fatalf("labelCaps = %d, %g, %v", mem, cpus, ok)
	}
	if _, _, ok := labelCaps(&container.Config{}); ok {
		t.Fatal("a container without the label has caps")
	}
}
