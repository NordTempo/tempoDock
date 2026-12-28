package core

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/node"
)

// Routes that couldn't be written are written again by themselves, until
// that works.
func TestRoutesAreWrittenAgain(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.c.routesFailed.after = time.Millisecond
	web := h.service("web", apitypes.CreateServiceRequest{Port: 8080})
	h.deploy(web, "app:1")
	if _, err := h.c.AddDomain(h.ctx, testSystem, web, apitypes.AddDomainRequest{Hostname: "shop.example.com"}); err != nil {
		t.Fatal(err)
	}
	stopped := func() bool {
		return slices.ContainsFunc(h.rt.Routes(), func(r node.Route) bool { return r.Stopped == "web" })
	}
	h.rt.FailApplyRoutes(errors.New("caddy is away"))
	if _, err := h.c.StopService(h.ctx, testSystem, web); err != nil {
		t.Fatal(err)
	}
	tries := func() int {
		h.c.routesFailed.mu.Lock()
		defer h.c.routesFailed.mu.Unlock()
		if r := h.c.routesFailed.servers[h.c.localID]; r != nil {
			return r.tries
		}
		return 0
	}
	eventually(t, "a second try", func() bool { return tries() >= 2 })
	if stopped() {
		t.Fatal("the route changed although it couldn't be written")
	}
	h.rt.FailApplyRoutes(nil)
	eventually(t, "the route to say web is stopped", stopped)
	eventually(t, "the tries to end", func() bool { return tries() == 0 })
}

// A deploy that falls back because the routes couldn't be written has the
// old release's written again: some of the new ones may be in.
func TestAFailedSwitchWritesTheOldRoutesAgain(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.c.routesFailed.after = time.Hour
	web := h.service("web", apitypes.CreateServiceRequest{Port: 8080})
	h.deploy(web, "app:1")
	if _, err := h.c.AddDomain(h.ctx, testSystem, web, apitypes.AddDomainRequest{Hostname: "shop.example.com"}); err != nil {
		t.Fatal(err)
	}
	h.rt.FailApplyRoutes(errors.New("the answer got lost"))
	if rel := h.deploy(web, "app:2"); rel.Status != apitypes.ReleaseFailed {
		t.Fatalf("release 2: %s", rel.Status)
	}
	h.c.routesFailed.mu.Lock()
	defer h.c.routesFailed.mu.Unlock()
	if h.c.routesFailed.servers[h.c.localID] == nil {
		t.Error("the old routes aren't tried again")
	}
}

// An offline server gets its routes when it reconnects, so failures
// meanwhile don't lengthen the wait after one then.
func TestOfflineServersAreNotTriedAgain(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	const offline = 99
	h.c.routesWritten(offline, errors.New("not connected"))
	h.c.routesFailed.mu.Lock()
	defer h.c.routesFailed.mu.Unlock()
	if h.c.routesFailed.servers[offline] != nil {
		t.Error("an offline server is tried again")
	}
}
