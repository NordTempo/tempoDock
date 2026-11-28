package build

import (
	"context"
	"testing"
	"time"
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
