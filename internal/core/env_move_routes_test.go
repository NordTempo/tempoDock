package core

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/node"
)

// A move that goes back while the old server takes no routes keeps passing
// on the requests its routes still send to the hold's port, and closes the
// port once the routes are in, which needs nothing else to change.
func TestMoveRollsBackWhileRoutesFail(t *testing.T) {
	t.Parallel()
	p, lab, db, web, data := movePool(t)
	p.c.routesFailed.after = time.Hour
	staging := EnvRef{"shop", "staging"}
	p.rt.FailHealthCheck(func(spec node.ContainerSpec) error {
		if strings.HasPrefix(spec.Name, p.envPrefix(db)) {
			return errNotRunning
		}
		return nil
	})
	var heldPort int
	p.c.moves.hook = func(_ int64, s apitypes.MoveStep) {
		if s == apitypes.MoveCopy {
			heldPort = upstreamPort(t, lab.Routes(), "shop.example.com")
			lab.FailApplyRoutes(errors.New("caddy is away"))
		}
	}
	if _, err := p.c.MoveEnvironment(p.ctx, testSystem, staging, apitypes.MoveEnvironmentRequest{To: p.ids2name("cp")}); err != nil {
		t.Fatal(err)
	}
	if m := p.waitMove(staging); m.Status != apitypes.MoveFailed {
		t.Fatalf("move = %+v", m)
	}
	p.rt.FailHealthCheck(nil)
	assertStayed(t, p, lab, db, data)
	if got := upstreamPort(t, lab.Routes(), "shop.example.com"); got != heldPort || lab.ForwardAddr(heldPort) == "" {
		t.Fatalf("homelab routes web to port %d and listens on the hold's port %d at %q", got, heldPort, lab.ForwardAddr(heldPort))
	}
	lab.FailApplyRoutes(nil)
	p.c.retryRoutes(p.ids["homelab"])
	eventually(t, "web's route to its container, and the hold's port closed", func() bool {
		return upstreamPort(t, lab.Routes(), "shop.example.com") == p.hostPort(web) && lab.ForwardAddr(heldPort) == ""
	})
}

// A server that hangs while a port opens on it holds up its own stale
// ports only, not the routes of the others.
func TestRoutesDontWaitForAnotherServersPort(t *testing.T) {
	t.Parallel()
	p, _, _, _, _ := movePool(t)
	homelab, cp := p.ids["homelab"], p.ids["cp"]
	p.c.fwd.holdMu.Lock()
	p.c.fwd.stale[forwardKey{homelab, 20999}] = 1
	p.c.fwd.holdMu.Unlock()
	p.c.fwd.mu.Lock()
	var homelabWaits, cpDone sync.WaitGroup
	homelabWaits.Go(func() { p.c.routesWritten(homelab, nil) })
	done := make(chan error, 1)
	cpDone.Go(func() { done <- p.c.applyRoutes(p.ctx, cp) })
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(waitLimit):
		t.Error("the control plane's routes wait for homelab's port")
	}
	p.c.fwd.mu.Unlock()
	homelabWaits.Wait()
	cpDone.Wait()
	if p.c.hasStaleHolds(homelab) {
		t.Error("homelab's stale port stays open")
	}
}
