package build

import (
	"context"
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"sync"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"github.com/NordTempo/tempoDock/internal/node"
)

// gate lets up to limit builds run at once on this builder (parallel
// builds, ADR 0089 amendment 2026-11-28). The control plane queues
// builds for a builder in as many slots (core's buildSlots) and sets the
// limit with ConfigureBuilder; the gate holds a build that arrives early
// anyway, as when the limit just went down.
//
// A build that starts while the limit is 1 runs alone: no other build
// starts until it ends, even if the limit goes up meanwhile. Only such a
// build pushes through the registry relay (relay.go), since a step of a
// build running beside it could reach the relay while it is open.
type gate struct {
	mu    sync.Mutex
	limit int
	used  int

	alone bool

	wake chan struct{}

	starting func()
}

func newGate() *gate {
	return &gate{limit: 1, wake: make(chan struct{})}
}

func (g *gate) acquire(ctx context.Context, waiting func()) (alone bool, err error) {
	for told := false; ; told = true {
		g.mu.Lock()
		if !g.alone && g.used < g.limit {
			if g.used == 0 && g.starting != nil {
				g.starting()
			}
			g.used++
			g.alone = g.limit == 1
			alone = g.alone
			g.mu.Unlock()
			return alone, nil
		}
		wake := g.wake
		g.mu.Unlock()
		if !told && waiting != nil {
			waiting()
		}
		select {
		case <-wake:
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
}

func (g *gate) release() (last bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.used--
	g.alone = false
	g.wakeLocked()
	return g.used == 0
}

func (g *gate) whenIdle(fn func()) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.used > 0 {
		return false
	}
	fn()
	return true
}

func (g *gate) setLimit(n int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.limit = max(n, 1)
	g.wakeLocked()
}

func (g *gate) wakeLocked() {
	close(g.wake)
	g.wake = make(chan struct{})
}

type caps struct {
	memoryMB int
	cpus     float64
}

// cpuCap is the BuildKit container's CPU cap: cpus, or with 0 half this
// server's cores but at least two (all of them on a smaller server). A
// Next.js build spends most of its time compiling, which scales with
// cores: one core to two halves a warm build (ADR 0089). The low CPU
// weight (cpuShares) already makes apps win any contention, so the cap
// only keeps a build from taking a larger server whole.
func (c caps) cpuCap() float64 {
	if c.cpus > 0 {
		return c.cpus
	}
	n := runtime.NumCPU()
	return float64(min(n, max(2, n/2)))
}

func (b *Builder) capsNow() caps {
	b.capsMu.Lock()
	defer b.capsMu.Unlock()
	return b.caps
}

func (b *Builder) applyPending() {
	b.capsMu.Lock()
	defer b.capsMu.Unlock()
	if b.pending != nil {
		b.caps, b.pending = *b.pending, nil
	}
}

// ConfigureBuilder implements node.Builder. The parallel builds apply at
// once; new caps when no build runs, now or as the next one starts.
func (b *Builder) ConfigureBuilder(_ context.Context, s node.BuilderSettings) error {
	b.gate.setLimit(s.Parallel)
	if s.MemoryMB > 0 {
		next := caps{memoryMB: s.MemoryMB, cpus: s.CPUs}
		b.capsMu.Lock()
		if next == b.caps {
			b.pending = nil
		} else {
			b.pending = &next
		}
		b.capsMu.Unlock()
		b.gate.whenIdle(b.applyPending)
	}
	return nil
}

// BuilderStatus implements node.Builder.
func (b *Builder) BuilderStatus(ctx context.Context) (node.BuilderStatus, error) {
	b.capsMu.Lock()
	c, pending := b.caps, b.pending != nil
	b.capsMu.Unlock()
	out := node.BuilderStatus{MemoryMB: c.memoryMB, CPUs: c.cpuCap(), Pending: pending, Cores: runtime.NumCPU()}
	inspect, err := b.docker.ContainerInspect(ctx, b.name, client.ContainerInspectOptions{})
	switch {
	case cerrdefs.IsNotFound(err):
	case err != nil:
		return out, fmt.Errorf("inspect %s: %w", b.name, err)
	default:
		out.Running = inspect.Container.State != nil && inspect.Container.State.Running
		if mem, cpus, ok := labelCaps(inspect.Container.Config); ok {

			out.Pending = out.Pending || mem != c.memoryMB || cpus != c.cpuCap()
			out.MemoryMB, out.CPUs = mem, cpus
		}
	}
	return out, nil
}

func labelCaps(cfg *container.Config) (memoryMB int, cpus float64, ok bool) {
	if cfg == nil {
		return 0, 0, false
	}
	var memOK, cpuOK bool
	for f := range strings.FieldsSeq(cfg.Labels[labelConfig]) {
		switch k, v, _ := strings.Cut(f, "="); k {
		case "mem":
			n, err := strconv.Atoi(strings.TrimSuffix(v, "MB"))
			memoryMB, memOK = n, err == nil
		case "cpus":
			n, err := strconv.ParseFloat(v, 64)
			cpus, cpuOK = n, err == nil
		}
	}
	return memoryMB, cpus, memOK && cpuOK
}
