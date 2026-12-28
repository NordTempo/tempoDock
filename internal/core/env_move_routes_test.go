package core

import (
	"errors"
	"strings"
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
