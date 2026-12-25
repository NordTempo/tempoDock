package core

import (
	"errors"
	"strings"
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/node"
)

// waitDrain waits for server's drain to stop running.
func (p *pool) waitDrain(server string) apitypes.ServerDrain {
	p.t.Helper()
	var d apitypes.ServerDrain
	eventually(p.t, "the drain to stop running", func() bool {
		var err error
		if d, err = p.c.ServerDrainStatus(p.ctx, testSystem, server); err != nil {
			p.t.Fatal(err)
		}
		return d.Status != apitypes.DrainRunning
	})
	return d
}

// driverEnds waits until no goroutine works through a drain.
func (p *pool) driverEnds() {
	p.t.Helper()
	eventually(p.t, "the drain's driver ends", func() bool {
		p.c.drains.mu.Lock()
		defer p.c.drains.mu.Unlock()
		return len(p.c.drains.driving) == 0
	})
}

// TestDrainServer plans a drain, runs it, and removes the drained server:
// the environment and its data are on the other server, and the old one
// goes with its history.
func TestDrainServer(t *testing.T) {
	t.Parallel()
	p, _, db, _, data := movePool(t)
	admin := p.token(testSystem, apitypes.CreateTokenRequest{Name: "admin", Scope: apitypes.ScopeAdmin})
	if _, err := p.c.DrainServer(p.ctx, admin, "homelab", apitypes.DrainServerRequest{DryRun: true}); CodeOf(err) != apitypes.CodeForbidden {
		t.Errorf("a non-operator drained: %v", err)
	}
	// A server that never drained answers an empty drain, not a not found.
	if never, err := p.c.ServerDrainStatus(p.ctx, testSystem, "homelab"); err != nil || never.ID != 0 || never.Status != "" || never.Items == nil || never.Forwards == nil || len(never.Forwards) != 0 {
		t.Fatalf("never drained = %+v, %v", never, err)
	}
	plan, err := p.c.DrainServer(p.ctx, testSystem, "homelab", apitypes.DrainServerRequest{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Items) != 1 || plan.Items[0].To != p.ids2name("cp") || !plan.Items[0].Stateful || plan.Items[0].DataBytes != 4096 || len(plan.Problems) != 0 || plan.ID != 0 {
		t.Fatalf("plan = %+v", plan)
	}
	if p.server("shop", "staging") != "homelab" {
		t.Fatal("a dry run moved something")
	}

	p.keep("shop", previewsName, "homelab", false)
	if _, err := p.c.DrainServer(p.ctx, testSystem, "homelab", apitypes.DrainServerRequest{}); err != nil {
		t.Fatal(err)
	}
	d := p.waitDrain("homelab")
	if d.Status != apitypes.DrainSucceeded || d.Items[0].Status != apitypes.DrainMoved || len(d.Forwards) != 1 || d.Forwards[0].Service != "web" {
		t.Fatalf("drain = %+v", d)
	}
	if p.server("shop", "staging") != p.ids2name("cp") || string(p.rt.VolumeData(p.volume(db, "data"))) != string(data) {
		t.Fatalf("staging is on %s with %q", p.server("shop", "staging"), p.rt.VolumeData(p.volume(db, "data")))
	}
	if srv, err := p.store.GetServer(p.ctx, p.ids["homelab"]); err != nil || srv.AllOrgs {
		t.Errorf("homelab is still open: %+v, %v", srv, err)
	}
	// Opened again, it isn't where shop's next preview is kept.
	if _, err := p.c.UpdateServer(p.ctx, testSystem, "homelab", apitypes.UpdateServerRequest{AllOrgs: new(true)}); err != nil {
		t.Fatal(err)
	}
	if kept, err := p.c.ListPlacements(p.ctx, testSystem, "shop"); err != nil || len(kept) != 0 {
		t.Errorf("shop still keeps %+v on a server, %v", kept, err)
	}
	if err := p.c.RemoveServer(p.ctx, testSystem, "homelab"); err != nil {
		t.Fatalf("remove the drained server: %v", err)
	}
}

// A drain cancelled while its next move waits for a service's start
// hold starts no move: the move reads the drain again as it records
// itself. Found in review.
func TestCancelledDrainStartsNoMoveThatWaited(t *testing.T) {
	t.Parallel()
	p, _, db, _, _ := movePool(t)
	waits := p.startWaits()
	id := p.serviceID(db)
	release, ok := p.c.volumes.HoldStart(p.ctx, id)
	if !ok {
		t.Fatal("hold db's start")
	}
	if _, err := p.c.DrainServer(p.ctx, testSystem, "homelab", apitypes.DrainServerRequest{}); err != nil {
		t.Fatal(err)
	}
	waitedFor(t, waits, id)
	if _, err := p.c.CancelServerDrain(p.ctx, testSystem, "homelab"); err != nil {
		t.Fatal(err)
	}
	release()
	if d := p.waitDrain("homelab"); d.Status != apitypes.DrainCancelled {
		t.Fatalf("drain = %+v", d)
	}
	p.driverEnds()
	if m, err := p.store.GetOpenEnvironmentMove(p.ctx, p.envID("staging")); err == nil {
		t.Fatalf("the cancelled drain started move %+v", m)
	}
	if p.server("shop", "staging") != "homelab" {
		t.Errorf("staging moved to %s", p.server("shop", "staging"))
	}
}

// TestDrainServerPausesAndSkips: an environment that can't move stays
// where it was and pauses the drain; resuming with skip leaves it there
// and finishes. A kind drain leaves the server open.
func TestDrainServerPausesAndSkips(t *testing.T) {
	t.Parallel()
	p, lab, db, _, data := movePool(t)
	p.rt.FailHealthCheck(func(node.ContainerSpec) error { return errors.New("connection refused") })
	if _, err := p.c.DrainServer(p.ctx, testSystem, "homelab", apitypes.DrainServerRequest{Kind: apitypes.KindNonProduction}); err != nil {
		t.Fatal(err)
	}
	d := p.waitDrain("homelab")
	if d.Status != apitypes.DrainPaused || d.Items[0].Status != apitypes.DrainFailed || d.Items[0].Move == nil || !strings.Contains(d.Error, "stays on its server") {
		t.Fatalf("drain = %+v", d)
	}
	assertStayed(t, p, lab, db, data)
	if srv, err := p.store.GetServer(p.ctx, p.ids["homelab"]); err != nil || !srv.AllOrgs {
		t.Errorf("homelab closed by a kind drain: %+v, %v", srv, err)
	}
	if _, err := p.c.ResumeServerDrain(p.ctx, testSystem, "homelab", apitypes.ResumeDrainRequest{Skip: true}); err != nil {
		t.Fatal(err)
	}
	if d = p.waitDrain("homelab"); d.Status != apitypes.DrainSucceeded || d.Items[0].Status != apitypes.DrainSkipped {
		t.Fatalf("drain = %+v", d)
	}
	if err := p.c.RemoveServer(p.ctx, testSystem, "homelab"); CodeOf(err) != apitypes.CodeConflict {
		t.Errorf("removed a server that still has an environment: %v", err)
	}
}

// A drain resumed while the goroutine that paused it is about to end is
// worked through again, once.
func TestDrainResumedAsItsDriverEnds(t *testing.T) {
	t.Parallel()
	p, _, _, _, _ := movePool(t)
	p.rt.FailHealthCheck(func(node.ContainerSpec) error { return errors.New("connection refused") })
	if _, err := p.c.DrainServer(p.ctx, testSystem, "homelab", apitypes.DrainServerRequest{}); err != nil {
		t.Fatal(err)
	}
	id := p.waitDrain("homelab").ID
	p.driverEnds()
	p.c.drains.driving[id] = false
	passes := 0
	p.c.drains.drive(id, func() {
		if passes++; passes > 1 {
			if err := p.c.driveServerDrain(p.ctx, id); err != nil {
				t.Error(err)
			}
			return
		}
		if _, err := p.c.ResumeServerDrain(p.ctx, testSystem, "homelab", apitypes.ResumeDrainRequest{Skip: true}); err != nil {
			t.Error(err)
		}
	})
	d, err := p.c.ServerDrainStatus(p.ctx, testSystem, "homelab")
	if err != nil || d.Status != apitypes.DrainSucceeded || passes != 2 || len(p.c.drains.driving) != 0 {
		t.Errorf("after %d passes the drain = %+v, %v, still driven: %v", passes, d, err, p.c.drains.driving)
	}
}

// Environments that fit on the other server one by one but not together
// are a problem in the plan, before anything moves.
func TestDrainPlanAddsUpMemory(t *testing.T) {
	t.Parallel()
	p, _, _, _, _ := movePool(t)
	p.runsOn("qa", "homelab")
	p.mustEnv("shop", "qa", "", "homelab")
	p.runsOn("qa")
	for _, env := range []string{"staging", "qa"} {
		if _, err := p.c.CreateService(p.ctx, testSystem, EnvRef{"shop", env}, apitypes.CreateServiceRequest{Name: "big", Image: "nginx", MemoryMB: 3 << 10}); err != nil {
			t.Fatal(err)
		}
	}
	plan, err := p.c.DrainServer(p.ctx, testSystem, "homelab", apitypes.DrainServerRequest{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Items) != 2 || len(plan.Problems) != 1 || !strings.Contains(plan.Problems[0], "a fifth of its memory free") {
		t.Fatalf("plan = %+v", plan)
	}
}

// A drain waits for a move that was on its way before the server closed,
// then moves what came.
func TestDrainWaitsForWhatIsComing(t *testing.T) {
	t.Parallel()
	p, _, _, _, _ := movePool(t)
	p.setServer("shop", "production", "homelab")
	arrive := holdMoveAt(p, apitypes.MoveCopy)
	if _, err := p.c.DrainServer(p.ctx, testSystem, p.ids2name("cp"), apitypes.DrainServerRequest{}); err != nil {
		t.Fatal(err)
	}
	arrive()
	d := p.waitDrain(p.ids2name("cp"))
	if d.Status != apitypes.DrainSucceeded || len(d.Items) != 1 || d.Items[0].Status != apitypes.DrainMoved {
		t.Fatalf("drain = %+v", d)
	}
	if on := p.server("shop", "staging"); on != "homelab" {
		t.Errorf("staging is on %s", on)
	}
}

// An environment that comes to a draining server and may run on no other
// pauses the drain, which can leave it there or look again.
func TestDrainArrivalWithNowhereToGo(t *testing.T) {
	t.Parallel()
	p, _, _, _, _ := movePool(t)
	p.runsOn("qa", "homelab")
	p.mustEnv("shop", "qa", "", "homelab")
	p.setServer("shop", "qa", "cp")
	p.rt.FailHealthCheck(func(node.ContainerSpec) error { return errors.New("connection refused") })
	if _, err := p.c.DrainServer(p.ctx, testSystem, "homelab", apitypes.DrainServerRequest{}); err != nil {
		t.Fatal(err)
	}
	p.waitDrain("homelab")
	p.setServer("shop", "qa", "homelab")
	resume := func(skip bool) apitypes.ServerDrain {
		t.Helper()
		if _, err := p.c.ResumeServerDrain(p.ctx, testSystem, "homelab", apitypes.ResumeDrainRequest{Skip: skip}); err != nil {
			t.Fatal(err)
		}
		return p.waitDrain("homelab")
	}
	for _, skip := range []bool{true, false} { // staging is skipped, then qa tried again
		d := resume(skip)
		if d.Status != apitypes.DrainPaused || len(d.Items) != 2 || d.Items[1].Status != apitypes.DrainFailed || d.Items[1].To != "" || !strings.Contains(d.Error, "runs qa on") {
			t.Fatalf("drain = %+v", d)
		}
	}
	if d := resume(true); d.Status != apitypes.DrainSucceeded || d.Items[1].Status != apitypes.DrainSkipped {
		t.Fatalf("drain = %+v", d)
	}
}
