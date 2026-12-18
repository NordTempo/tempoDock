package registryupkeep

import (
	"context"
	"errors"
	"testing"
	"time"
)

// A holder takes the gate only when no use runs; a use that arrives
// while it is held asks the holder to yield, waits for it with its
// context, and runs once the holder lets go.
func TestGate(t *testing.T) {
	var g gate
	release, err := g.use(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if g.tryHold(nil) {
		t.Fatal("held the gate while a use ran")
	}
	release()
	release()

	yielded := make(chan struct{})
	if !g.tryHold(func() { close(yielded) }) || !g.busy() {
		t.Fatal("couldn't hold an idle gate")
	}
	short, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	if _, err := g.use(short); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("use while held: %v, want its deadline", err)
	}
	select {
	case <-yielded:
	default:
		t.Fatal("the waiting use didn't ask the holder to yield")
	}

	got := make(chan error, 1)
	go func() {
		release, err := g.use(t.Context())
		if err == nil {
			release()
		}
		got <- err
	}()
	g.release()
	if err := <-got; err != nil || g.busy() {
		t.Fatalf("use after the holder let go: %v, busy %v", err, g.busy())
	}
}
