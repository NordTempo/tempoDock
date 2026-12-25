package core

import (
	"bytes"
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/node/fake"
	"github.com/NordTempo/tempoDock/internal/store"
)

// A release that goes live between a move's pre-flight and its start (a
// deploy quicker than the volumes' measuring) refuses the move, which a
// drain tries again: the move would start the release it read, which
// no longer serves, on the target, next to the one that does on the
// source. Found by TestPropertyMovesAndDrains.
func TestMoveRefusesAReleaseThatWentLiveMeanwhile(t *testing.T) {
	t.Parallel()
	p, lab, db, _, _ := movePool(t)
	var once sync.Once
	lab.OnJob(func(spec node.JobSpec) (node.JobResult, error) {
		if spec.Script != moveSizeScript {
			return node.JobResult{}, fake.ErrDefault
		}
		once.Do(func() { p.deploy(db, "postgres:17.1") })
		return node.JobResult{Output: "dock-move: kib 4\n"}, nil
	})
	_, err := p.c.MoveEnvironment(p.ctx, testSystem, db.Env(), apitypes.MoveEnvironmentRequest{To: p.ids2name("cp")})
	wantCode(t, "a move whose database went live again meanwhile", err, apitypes.CodeConflict)
	if !isBusy(err) {
		t.Errorf("a drain pauses on %v instead of trying again", err)
	}
	if s := p.server("shop", "staging"); s != "homelab" {
		t.Fatalf("staging is on %s", s)
	}
	if got := envContainers(lab, p.ctr(db, 0)[:len(p.ctr(db, 0))-1]); !slices.Equal(got, []string{p.ctr(db, 2)}) {
		t.Errorf("db runs %v on homelab", got)
	}
}

// holdMoveAt starts moving staging to cp and holds the move before step
// until the returned func is called (or the test ends).
func holdMoveAt(p *pool, step apitypes.MoveStep) (release func()) {
	p.t.Helper()
	at, gate := make(chan struct{}), make(chan struct{})
	var once, closed sync.Once
	release = func() { closed.Do(func() { close(gate) }) }
	p.t.Cleanup(release)
	p.c.moves.hook = func(_ int64, s apitypes.MoveStep) {
		if s == step {
			once.Do(func() { close(at); <-gate })
		}
	}
	if _, err := p.c.MoveEnvironment(p.ctx, testSystem, EnvRef{"shop", "staging"}, apitypes.MoveEnvironmentRequest{To: p.ids2name("cp")}); err != nil {
		p.t.Fatal(err)
	}
	select {
	case <-at:
	case <-time.After(10 * time.Second):
		m, err := p.c.EnvironmentMoveStatus(p.ctx, testSystem, EnvRef{"shop", "staging"})
		p.t.Fatalf("the move never reached %s: %+v, %v", step, m, err)
	}
	return release
}

// A backup, snapshot or restore looks for a move, then claims its
// service: the move holds its services' claims while it runs, so one
// that looked just before the move began can't claim them after. Found
// by TestPropertyMovesAndDrains.
func TestMoveHoldsItsServicesClaims(t *testing.T) {
	t.Parallel()
	p, _, db, _, _ := movePool(t)
	release := holdMoveAt(p, apitypes.MoveSync)
	id := p.serviceID(db)
	if p.c.claims.Claim(id) {
		t.Fatal("a backup claimed a service while it moves")
	}
	release()
	if m := p.waitMove(EnvRef{"shop", "staging"}); m.Status != apitypes.MoveSucceeded {
		t.Fatalf("move = %+v", m)
	}
	// Free once it reads as ended: a move straight back isn't busy.
	if !p.c.claims.Claim(id) {
		t.Fatal("a move that ended still claims its services")
	}
	p.c.claims.Release(id)
	unhold, ok := p.c.volumes.TryHoldStart(id)
	if !ok {
		t.Fatal("a move that ended still holds its services' start")
	}
	unhold()
}

// A server that reconnects as beginMove records a move leaves that move
// to beginMove, which starts its driver with the claims: a resumed driver
// holds none, and could end the move while beginMove still held them.
// Found in review.
func TestReconnectLeavesAMoveBeingBegunToItsBeginning(t *testing.T) {
	t.Parallel()
	p, _, _, _, _ := movePool(t)
	var driven bool
	p.c.moves.beginHook = func(id int64) {
		p.c.resumeMoves(p.ctx, false) // the reconnect
		p.c.moves.mu.Lock()
		_, driven = p.c.moves.driving[id]
		p.c.moves.mu.Unlock()
	}
	if _, err := p.c.MoveEnvironment(p.ctx, testSystem, EnvRef{"shop", "staging"}, apitypes.MoveEnvironmentRequest{To: p.ids2name("cp")}); err != nil {
		t.Fatal(err)
	}
	if driven {
		t.Error("the reconnect drove a move beginMove was about to start")
	}
	if m := p.waitMove(EnvRef{"shop", "staging"}); m.Status != apitypes.MoveSucceeded {
		t.Fatalf("move = %+v", m)
	}
}

// Stopping a service waits for its environment's move, which stops and
// starts it as it was when the move began. Found by
// TestPropertyMovesAndDrains: the move started the stopped service on
// the target.
func TestStopWaitsForAMove(t *testing.T) {
	t.Parallel()
	p, _, _, web, _ := movePool(t)
	release := holdMoveAt(p, apitypes.MoveSync)
	_, err := p.c.StopService(p.ctx, testSystem, web)
	wantCode(t, "a stop during a move", err, apitypes.CodeConflict)
	release()
	p.waitMove(EnvRef{"shop", "staging"})
	if _, err := p.c.StopService(p.ctx, testSystem, web); err != nil {
		t.Fatalf("stop after the move: %v", err)
	}
}

// A stop that waited for the start hold stops the service where it is
// once it has the hold: a move that ended meanwhile left it on another
// server. Found by TestPropertyMovesAndDrains.
func TestStopAfterAMoveStopsTheServiceWhereItIsNow(t *testing.T) {
	t.Parallel()
	p, lab, db, _, _ := movePool(t)
	id := p.serviceID(db)
	unhold, ok := p.c.volumes.HoldStart(p.ctx, id) // recovery starting db
	if !ok {
		t.Fatal("no hold")
	}
	waits := p.startWaits()
	stopped := make(chan error, 1)
	go func() {
		_, err := p.c.StopService(p.ctx, testSystem, db)
		stopped <- err
	}()
	waitedFor(t, waits, id)
	// Meanwhile staging moves to cp, as a move's switch leaves it (a
	// move holds the start holds itself, and frees them just before it
	// records its end, so a stop gets them in either order).
	from, err := p.c.serviceFor(p.ctx, testSystem, db, apitypes.ScopeRead, "testing")
	if err != nil {
		t.Fatal(err)
	}
	active, err := p.store.GetActiveRelease(p.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.c.removeReleaseContainers(p.ctx, from, active.ID, keepData); err != nil {
		t.Fatal(err)
	}
	if err := p.store.SetEnvironmentServer(p.ctx, store.SetEnvironmentServerParams{ServerID: p.ids["cp"], ID: from.env.ID}); err != nil {
		t.Fatal(err)
	}
	to, err := p.c.serviceFor(p.ctx, testSystem, db, apitypes.ScopeRead, "testing")
	if err != nil {
		t.Fatal(err)
	}
	if err := p.c.restartRelease(p.ctx, to, active); err != nil {
		t.Fatal(err)
	}
	unhold()
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	for _, rt := range []*fake.Runtime{p.rt, lab} {
		if got := envContainers(rt, p.ctr(db, 0)[:len(p.ctr(db, 0))-1]); len(got) != 0 {
			t.Errorf("db still runs: %v", got)
		}
	}
}

// A deploy canceled while it waits for its environment's move ends at
// once: the move holds its services' start holds until it is done, and a
// deploy waits for one only when recovery left it a service to start.
// Found by TestPropertyMovesAndDrains.
func TestCancelWhileWaitingForAMove(t *testing.T) {
	t.Parallel()
	p, _, _, web, _ := movePool(t)
	release := holdMoveAt(p, apitypes.MoveSync)
	defer release()
	if _, err := p.c.DeployImage(p.ctx, testSystem, web, apitypes.DeployImageRequest{Image: "app:2"}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(p.ctx, 5*time.Second)
	defer cancel()
	rel, err := p.c.CancelRelease(ctx, testSystem, web, 0)
	if err != nil {
		t.Fatal(err)
	}
	if ctx.Err() != nil {
		t.Fatalf("the cancel waited for the move; release %d is %s", rel.Number, rel.Status)
	}
	if rel.Status != apitypes.ReleaseCanceled {
		t.Errorf("release %d is %s", rel.Number, rel.Status)
	}
}

// Recovery leaves a service whose environment moves to the move, which
// stops and starts it: started on the source after the move's fence,
// what it wrote there would be lost. Found by TestPropertyMovesAndDrains.
func TestRecoveryLeavesAMovingServiceToTheMove(t *testing.T) {
	t.Parallel()
	p, lab, db, _, data := movePool(t)
	release := holdMoveAt(p, apitypes.MoveSync)
	// A restart cut a deploy of db short on homelab: its release must
	// start again there.
	id := p.serviceID(db)
	ss, err := p.c.serviceFor(p.ctx, testSystem, db, apitypes.ScopeRead, "testing")
	if err != nil {
		t.Fatal(err)
	}
	active, err := p.store.GetActiveRelease(p.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.c.removeReleaseContainers(p.ctx, ss, active.ID, keepData); err != nil {
		t.Fatal(err)
	}
	if err := p.store.AddEnsureRunning(p.ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := p.c.startInterrupted(p.ctx, p.ids["homelab"], lab); err != nil {
		t.Fatal(err)
	}
	if got := envContainers(lab, p.ctr(db, 0)[:len(p.ctr(db, 0))-1]); len(got) != 0 {
		t.Errorf("recovery started %v during the move", got)
	}
	release()
	if m := p.waitMove(EnvRef{"shop", "staging"}); m.Status != apitypes.MoveSucceeded {
		t.Fatalf("move = %+v", m)
	}
	if got := p.rt.VolumeData(p.volume(db, "data")); !bytes.Equal(got, data) {
		t.Errorf("db's data on cp = %q", got)
	}
}
