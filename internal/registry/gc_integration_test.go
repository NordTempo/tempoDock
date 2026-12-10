//go:build integration

package registry_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"testing"
	"time"

	"github.com/moby/moby/client"
)

// TestGarbageCollectCancelled ends collections at points from before the
// registry stops to after the collector started, as a build that needs
// the registry does: each one leaves the registry running.
func TestGarbageCollectCancelled(t *testing.T) {
	docker, err := client.New(client.FromEnv)
	if err != nil {
		t.Fatal(err)
	}
	suffix := make([]byte, 4)
	_, _ = rand.Read(suffix)
	p := startPlatform(t, docker, "dock-reggctest-"+hex.EncodeToString(suffix))

	for _, after := range []time.Duration{0, 5, 10, 20, 40, 80, 160, 320, 640} {
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(after*time.Millisecond, cancel)
		_ = p.GarbageCollect(ctx)
		cancel()
		inspect, err := docker.ContainerInspect(t.Context(), p.Container, client.ContainerInspectOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if !inspect.Container.State.Running {
			t.Fatalf("a collection cancelled after %d ms left the registry stopped", after)
		}
	}
}
