//go:build !dockcli

package cli

import (
	"context"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/cli/apiclient"
	"github.com/NordTempo/tempoDock/internal/config"
)

// An open browser tab or `dock logs -f` doesn't hold up a restart: the
// daemon drops it and exits cleanly, without using up the time it gives
// requests to finish.
func TestServeStopsWithAnOpenStream(t *testing.T) {
	setup(t)
	t.Setenv("DOCK_FAKE_RUNTIME", "1")
	dir := t.TempDir()
	path := writeConfig(t, dir, "")
	code, token, stderr := exec(t, "admin", "bootstrap", "--config", path)
	if code != 0 {
		t.Fatalf("bootstrap: exit %d: %s", code, stderr)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Caddy.AdminSocket = filepath.Join(dir, "caddy.sock")
	// Below the ports the system hands out, so nothing takes one before the
	// daemon does.
	port := 20_000 + rand.IntN(10_000)
	for _, addr := range []*string{&cfg.Listen, &cfg.InternalListen, &cfg.PublicListen, &cfg.Caddy.TrafficListen,
		&cfg.Analytics.IngestListen, &cfg.Analytics.StatsListen, &cfg.Traces.IngestListen, &cfg.Status.Listen} {
		for free := false; !free; port++ {
			*addr = fmt.Sprintf("127.0.0.1:%d", port)
			ln, err := net.Listen("tcp", *addr)
			if free = err == nil; free {
				_ = ln.Close()
			}
		}
	}

	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	served := make(chan error, 1)
	go func() { served <- serve(ctx, cfg, path, io.Discard) }()
	c, err := apiclient.New("http://"+cfg.Listen, strings.TrimSpace(token))
	if err != nil {
		t.Fatal(err)
	}
	var stream *apiclient.EventReader
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if stream, err = c.Events(t.Context(), apiPrefix+"/events"); err == nil {
			break
		}
		select {
		case err := <-served:
			t.Fatalf("the daemon didn't start: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal(err)
		}
	}
	defer func() { _ = stream.Close() }()
	if ev, err := stream.Next(); err != nil || ev.Type != "ready" {
		t.Fatalf("first event %+v, %v", ev, err)
	}

	stop()
	select {
	case err := <-served:
		if err != nil {
			t.Fatalf("stopping with a stream open: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("an open stream holds up the daemon's exit")
	}
}
