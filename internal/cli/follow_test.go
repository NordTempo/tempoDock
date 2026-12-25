package cli

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/cli/apiclient"
	"github.com/NordTempo/tempoDock/internal/cli/output"
	"github.com/NordTempo/tempoDock/internal/clientconfig"
	"github.com/NordTempo/tempoDock/internal/node"
)

// The final reads of a big deploy go out MaxParallel at a time over as
// many kept connections, and land in the releases' order. A read the
// server dropped or put off is made again; a refused one isn't, and
// leaves the release as it was.
func TestReadFinal(t *testing.T) {
	const n, dropped, refused, limited = 200, 3, 5, 7
	var inFlight, peak, conns atomic.Int64
	full := make(chan struct{})
	filled := sync.OnceFunc(func() { close(full) })
	var tries [n + 1]atomic.Int64
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		now := inFlight.Add(1)
		defer inFlight.Add(-1)
		for p := peak.Load(); now > p && !peak.CompareAndSwap(p, now); p = peak.Load() {
		}
		if now == apiclient.MaxParallel {
			filled()
		}
		select {
		case <-full:
		case <-time.After(5 * time.Second):
			filled()
		}
		number, _ := strconv.ParseInt(path.Base(r.URL.Path), 10, 64)
		try := tries[number].Add(1)
		switch {
		case number == dropped && try == 1:
			panic(http.ErrAbortHandler)
		case number == refused:
			w.WriteHeader(http.StatusForbidden)
			return
		case number == limited && try == 1:
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_ = json.NewEncoder(w).Encode(apitypes.Release{Number: number, Status: apitypes.ReleaseActive, Events: []apitypes.ReleaseEvent{{Message: "live"}}})
	}))
	srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			conns.Add(1)
		}
	}
	srv.Start()
	defer srv.Close()
	api, err := apiclient.New(srv.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	rels := make([]apitypes.Release, n)
	for i := range rels {
		rels[i] = apitypes.Release{Project: "shop", Environment: "production", Service: "web", Number: int64(i + 1), Status: apitypes.ReleaseActive}
	}

	(&watcher{s: &session{api: api}}).readFinal(t.Context(), rels)

	for i, r := range rels {
		wantEvents := 1
		if r.Number == refused {
			wantEvents = 0
		}
		if r.Number != int64(i+1) || len(r.Events) != wantEvents {
			t.Errorf("rels[%d] = release %d with %d events, want %d", i, r.Number, len(r.Events), wantEvents)
		}
	}
	if p := peak.Load(); p != apiclient.MaxParallel {
		t.Errorf("%d reads in flight at most, want %d", p, apiclient.MaxParallel)
	}
	if c := conns.Load(); c > 2*apiclient.MaxParallel {
		t.Errorf("%d connections for %d reads: they aren't kept", c, n)
	}
	if d, l, r := tries[dropped].Load(), tries[limited].Load(), tries[refused].Load(); d < 2 || l != 2 || r != 1 {
		t.Errorf("the dropped read was made %d times, the one put off %d and the refused one %d, want 2, 2 and 1", d, l, r)
	}
}

// One failed release among several: every one is in the result, in order
// and with its events, and the command exits deploy_failed naming it.
func TestApplyOneOfSeveralFails(t *testing.T) {
	setup(t)
	srv := newTestServer(t)
	t.Setenv(clientconfig.EnvURL, srv.url)
	t.Setenv(clientconfig.EnvToken, srv.tokens[apitypes.ScopeDeploy])
	exec(t, "project", "create", "shop")
	services := []string{"api", "web", "worker"}
	for _, name := range services {
		ok[apitypes.Release](t, "deploy", "-p", "shop", "-e", "production", "-s", name, "--image", name+":1")
	}
	srv.rt.FailHealthCheck(func(c node.ContainerSpec) error {
		if slices.Contains(c.Aliases, "web") {
			return errors.New("connection refused")
		}
		return nil
	})
	code, stdout, stderr := exec(t, "env", "set", "REGION=eu", "--shared", "--deploy", "--json", "-p", "shop", "-e", "production")
	var res struct{ Applied apitypes.AppliedChanges }
	if err := json.Unmarshal([]byte(stdout), &res); err != nil {
		t.Fatalf("%v\n%s%s", err, stdout, stderr)
	}
	if code != int(output.ExitDeployFailed) || !strings.Contains(stderr, "release 2 of web failed") || len(res.Applied.Releases) != len(services) {
		t.Fatalf("exit %d\n%s%s", code, stdout, stderr)
	}
	for i, r := range res.Applied.Releases {
		want := apitypes.ReleaseActive
		if services[i] == "web" {
			want = apitypes.ReleaseFailed
		}
		if r.Service != services[i] || r.Status != want || len(r.Events) == 0 {
			t.Errorf("release %d is %s, %s with %d events; want %s, %s", i, r.Service, r.Status, len(r.Events), services[i], want)
		}
	}
}
