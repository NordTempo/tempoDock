package build

import (
	"context"
	"sync"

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
	// alone is set while the one running build started alone.
	alone bool
	// wake is closed and replaced whenever a place may have come free.
	wake chan struct{}
}

func newGate() *gate {
	return &gate{limit: 1, wake: make(chan struct{})}
}

// acquire waits for a place, or for ctx to end. waiting, when set, is
// called once if the build has to wait. alone reports that the build
// runs alone; release must be called once it ends.
func (g *gate) acquire(ctx context.Context, waiting func()) (alone bool, err error) {
	for told := false; ; told = true {
		g.mu.Lock()
		if !g.alone && g.used < g.limit {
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

// release frees an acquired place; last reports that no build runs now.
func (g *gate) release() (last bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.used--
	g.alone = false
	g.wakeLocked()
	return g.used == 0
}

// setLimit changes how many builds may run at once (at least 1). Builds
// running past a lower limit finish; new ones wait for them.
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

// ConfigureBuilder implements node.Builder.
func (b *Builder) ConfigureBuilder(_ context.Context, s node.BuilderSettings) error {
	b.gate.setLimit(s.Parallel)
	return nil
}
