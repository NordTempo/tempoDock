package core

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics/bots"
	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/node/fake"
	"github.com/NordTempo/tempoDock/internal/store"
)

// movePool is labPool with the control plane taking non-production too,
// and shop/staging on homelab running db (a volume holding data) and web
// (stateless, with a domain).
func movePool(t *testing.T) (p *pool, lab *fake.Runtime, db, web ServiceRef, data []byte) {
	t.Helper()
	p, lab = labPool(t)
	p.configure(p.ids["cp"], poolServer{"cp", true, true, 8})
	db = p.createService("staging", "db", apitypes.CreateServiceRequest{Port: 5432})
	if _, err := p.c.AddVolume(p.ctx, testSystem, db, apitypes.AddVolumeRequest{Name: "data", MountPath: "/data"}); err != nil {
		t.Fatal(err)
	}
	p.deploy(db, "postgres:17")
	web = p.createService("staging", "web", apitypes.CreateServiceRequest{Port: 8080})
	p.deploy(web, "app:1")
	if _, err := p.c.AddDomain(p.ctx, testSystem, web, apitypes.AddDomainRequest{Hostname: "shop.example.com"}); err != nil {
		t.Fatal(err)
	}
	data = []byte("the database's files")
	lab.SetVolumeData(p.volume(db, "data"), data)
	lab.OnJob(func(spec node.JobSpec) (node.JobResult, error) {
		if spec.Script == moveSizeScript {
			return node.JobResult{Output: "dock-move: kib 4\n"}, nil
		}
		return node.JobResult{}, fake.ErrDefault
	})
	return p, lab, db, web, data
}

// volume is the Docker name of a service's volume.
func (p *pool) volume(ref ServiceRef, name string) string {
	p.t.Helper()
	ss, err := p.c.serviceFor(p.ctx, testSystem, ref, apitypes.ScopeRead, "testing")
	if err != nil {
		p.t.Fatal(err)
	}
	return ss.public().DockerName(name)
}

// hostPort is the host port of ref's active release.
func (p *pool) hostPort(ref ServiceRef) int {
	p.t.Helper()
	ss, err := p.c.serviceFor(p.ctx, testSystem, ref, apitypes.ScopeRead, "testing")
	if err != nil {
		p.t.Fatal(err)
	}
	rel, err := p.store.GetActiveRelease(p.ctx, ss.svc.ID)
	if err != nil || rel.HostPort == 0 {
		p.t.Fatalf("%s's release: %+v, %v", ref.Service, rel, err)
	}
	return int(rel.HostPort)
}

// waitMove waits for env's move to end.
func (h *harness) waitMove(env EnvRef) apitypes.EnvironmentMove {
	h.t.Helper()
	var m apitypes.EnvironmentMove
	eventually(h.t, "the move to end", func() bool {
		var err error
		if m, err = h.c.EnvironmentMoveStatus(h.ctx, testSystem, env); err != nil {
			h.t.Fatal(err)
		}
		return m.Status == apitypes.MoveSucceeded || m.Status == apitypes.MoveFailed
	})
	return m
}

// envContainers lists rt's running containers of an environment, by
// name.
func envContainers(rt *fake.Runtime, prefix string) []string {
	return slices.DeleteFunc(rt.Running(), func(n string) bool { return !strings.HasPrefix(n, prefix) })
}

// assertMoved checks staging serves from cp with db's data, and nothing
// of it is left on homelab.
func assertMoved(t *testing.T, p *pool, lab *fake.Runtime, db, web ServiceRef, data []byte) {
	t.Helper()
	if s := p.server("shop", "staging"); s != p.ids2name("cp") {
		t.Fatalf("staging is on %s", s)
	}
	prefix := p.envPrefix(db)
	if got := envContainers(p.rt, prefix); len(got) != 2 {
		t.Errorf("running on cp: %v", got)
	}
	if got := envContainers(lab, prefix); len(got) != 0 {
		t.Errorf("left on homelab: %v", got)
	}
	if got := p.rt.VolumeData(p.volume(db, "data")); !bytes.Equal(got, data) {
		t.Errorf("db's data on cp = %q", got)
	}
	if !slices.ContainsFunc(p.rt.Routes(), func(r node.Route) bool { return slices.Contains(r.Hostnames, "shop.example.com") }) {
		t.Errorf("cp doesn't route shop.example.com: %+v", p.rt.Routes())
	}
	// homelab forwards what still reaches it, holding requests until
	// the forward listens.
	if i := slices.IndexFunc(lab.Routes(), func(r node.Route) bool { return slices.Contains(r.Hostnames, "shop.example.com") }); i < 0 || !lab.Routes()[i].Hold {
		t.Errorf("homelab doesn't forward shop.example.com: %+v", lab.Routes())
	}
	// The next deploy happens on cp.
	if rel := p.deploy(web, "app:2"); rel.Status != apitypes.ReleaseActive || !slices.Contains(p.rt.Running(), p.ctr(web, 2)) {
		t.Errorf("deploy after the move: %s on %v", rel.Status, p.rt.Running())
	}
}

// assertStayed checks staging still serves from homelab, as before.
func assertStayed(t *testing.T, p *pool, lab *fake.Runtime, db ServiceRef, data []byte) {
	t.Helper()
	if s := p.server("shop", "staging"); s != "homelab" {
		t.Fatalf("staging is on %s", s)
	}
	prefix := p.envPrefix(db)
	if got := envContainers(lab, prefix); len(got) != 2 {
		t.Errorf("running on homelab: %v", got)
	}
	if got := envContainers(p.rt, prefix); len(got) != 0 {
		t.Errorf("left on cp: %v\n%s", got, p.leftoverReport(prefix))
	}
	if got := lab.VolumeData(p.volume(db, "data")); !bytes.Equal(got, data) {
		t.Errorf("db's data on homelab = %q", got)
	}
}

// leftoverReport explains containers of an environment left on cp after
// a rolled back move, for a failure that doesn't reproduce: the latest
// move's row and services, and each container with its ID, state and
// start, and whether it is the one the move started (never removed) or
// another (started again after the rollback removed it).
func (p *pool) leftoverReport(prefix string) string {
	var b strings.Builder
	moved := map[string]string{}
	if m, err := p.store.GetLatestEnvironmentMove(p.ctx, p.envID("staging")); err == nil {
		fmt.Fprintf(&b, "move %d: status %s, step %s, error %q, finished %v\n", m.ID, m.Status, m.Step, m.Error, m.FinishedAt)
		if rows, err := p.store.ListEnvironmentMoveServices(p.ctx, m.ID); err == nil {
			for _, r := range rows {
				fmt.Fprintf(&b, "  service %d: %s, target container %.12s\n", r.ServiceID, r.Status, r.ContainerID)
				moved[r.ContainerID] = "the move's"
			}
		}
	} else {
		fmt.Fprintf(&b, "latest move: %v\n", err)
	}
	ctrs, _ := p.rt.List(p.ctx)
	for _, ct := range ctrs {
		if !strings.HasPrefix(ct.Name, prefix) {
			continue
		}
		whose := cmp.Or(moved[ct.ID], "not the move's")
		fmt.Fprintf(&b, "  %s %.12s: %s, started %s, %s\n", ct.Name, ct.ID, ct.State, ct.StartedAt.Format("15:04:05.000"), whose)
	}
	return b.String()
}

// envPrefix is the container name prefix of ref's environment.
func (p *pool) envPrefix(ref ServiceRef) string {
	ss, _ := p.c.serviceFor(p.ctx, testSystem, ref, apitypes.ScopeRead, "testing")
	return fmt.Sprintf("dock_p%d_e%d_", ss.project.ID, ss.env.ID)
}

// No move starts while an environment of its project is being deleted:
// the delete would miss what the move made. A drain waits it out. A
// delete started during a move is refused.
func TestMoveWaitsForEnvironmentDelete(t *testing.T) {
	p, _, _, _, _ := movePool(t)
	staging := EnvRef{"shop", "staging"}
	es, err := p.c.loadEnv(p.ctx, 1, staging)
	if err != nil {
		t.Fatal(err)
	}
	p.c.envDeletes.Store(es.project.ID, true)
	_, err = p.c.MoveEnvironment(p.ctx, testSystem, staging, apitypes.MoveEnvironmentRequest{To: p.ids2name("cp")})
	wantCode(t, "a move during a delete", err, apitypes.CodeConflict)
	if !isBusy(err) {
		t.Errorf("a drain pauses on %v instead of waiting it out", err)
	}
	p.c.envDeletes.Delete(es.project.ID)
	if _, err := p.c.MoveEnvironment(p.ctx, testSystem, staging, apitypes.MoveEnvironmentRequest{To: p.ids2name("cp")}); err != nil {
		t.Fatal(err)
	}
	// The other way round: a delete started during the move is refused,
	// and leaves no hold behind.
	// (Another ID: should the move have ended, it still deletes nothing.)
	_, err = p.c.DeleteEnvironment(p.ctx, testSystem, staging, apitypes.DeleteEnvironmentRequest{Confirm: "staging", ID: es.env.ID + 1000})
	wantCode(t, "a delete during a move", err, apitypes.CodeConflict)
	if open, _ := p.c.store.GetOpenEnvironmentMove(p.ctx, es.env.ID); open.ID != 0 && !strings.Contains(err.Error(), "is moving") {
		t.Errorf("a delete during a move: %v", err)
	}
	if _, held := p.c.envDeletes.Load(es.project.ID); held {
		t.Error("a refused delete kept its hold")
	}
	if m := p.waitMove(staging); m.Status != apitypes.MoveSucceeded {
		t.Fatalf("the move after the delete's hold cleared: %s %s", m.Status, m.Error)
	}
}

func TestMoveEnvironment(t *testing.T) {
	p, lab, db, web, data := movePool(t)
	staging := EnvRef{"shop", "staging"}
	p.pin("shop", "staging", "homelab")
	m, err := p.c.MoveEnvironment(p.ctx, testSystem, staging, apitypes.MoveEnvironmentRequest{To: p.ids2name("cp")})
	if err != nil {
		t.Fatal(err)
	}
	if m.From != "homelab" || m.To != p.ids2name("cp") || len(m.Services) != 2 || !m.Services[0].Stateful || m.Services[0].Service != "db" {
		t.Fatalf("move = %+v", m)
	}
	m = p.waitMove(staging)
	if m.Status != apitypes.MoveSucceeded || m.Step != apitypes.MoveDone || m.DowntimeFrom == nil || m.DowntimeTo == nil {
		t.Fatalf("move = %+v", m)
	}
	if m.Services[0].Status != "healthy" || m.Services[0].CopiedBytes != int64(len(data)) {
		t.Errorf("db = %+v", m.Services[0])
	}
	notes := strings.Join(m.Notes, "\n")
	if !strings.Contains(notes, "shop.example.com") || !strings.Contains(notes, "docker volume rm "+p.volume(db, "data")) {
		t.Errorf("notes = %q", notes)
	}
	assertMoved(t, p, lab, db, web, data)
	// Its next environment of the kind goes where it went, and the pin to
	// the old server ended.
	if pl, err := p.c.ListPlacements(p.ctx, testSystem, "shop"); err != nil || len(pl) != 0 {
		t.Errorf("new ones are kept on the server it left: %+v, %v", pl, err)
	}
	// Recorded just after the move reads as succeeded.
	eventually(t, "the move's audit event", func() bool {
		evs, err := p.c.ListAudit(p.ctx, testSystem, AuditFilter{Action: "environment.moved"})
		return err == nil && len(evs) == 1
	})
}

func TestMoveEnvironmentRefused(t *testing.T) {
	p, _, db, _, _ := movePool(t)
	staging := EnvRef{"shop", "staging"}
	move := func(a Actor, to string) error {
		_, err := p.c.MoveEnvironment(p.ctx, a, staging, apitypes.MoveEnvironmentRequest{To: to})
		return err
	}
	admin := p.token(testSystem, apitypes.CreateTokenRequest{Name: "admin", Scope: apitypes.ScopeAdmin})
	for _, c := range []struct {
		name string
		err  error
		want apitypes.ErrorCode
	}{
		{"not an operator", move(admin, p.ids2name("cp")), apitypes.CodeForbidden},
		{"same server", move(testSystem, "homelab"), apitypes.CodeValidation},
		{"unknown server", move(testSystem, "nope"), apitypes.CodeNotFound},
	} {
		if CodeOf(c.err) != c.want {
			t.Errorf("%s: %v, want %s", c.name, c.err, c.want)
		}
	}
	p.configure(p.ids["cp"], poolServer{"cp", true, false, 8})
	if err := move(testSystem, p.ids2name("cp")); CodeOf(err) != apitypes.CodeConflict || !strings.Contains(err.Error(), "doesn't run staging on server") {
		t.Errorf("not on the list: %v", err)
	}
	p.configure(p.ids["cp"], poolServer{"cp", true, true, 1})
	p.createService("staging", "big", apitypes.CreateServiceRequest{MemoryMB: 2048})
	if err := move(testSystem, p.ids2name("cp")); CodeOf(err) != apitypes.CodeConflict || !strings.Contains(err.Error(), "memory") {
		t.Errorf("memory: %v", err)
	}
	p.configure(p.ids["cp"], poolServer{"cp", true, true, 8})
	p.setOffline("homelab", true)
	if err := move(testSystem, p.ids2name("cp")); CodeOf(err) != apitypes.CodeServerOffline {
		t.Errorf("offline: %v", err)
	}
	p.setOffline("homelab", false)
	// While a move runs: no second one and no snapshot; a deploy waits.
	release := make(chan struct{})
	p.c.moves.hook = func(_ int64, s apitypes.MoveStep) {
		if s == apitypes.MoveCopy {
			<-release
		}
	}
	t.Cleanup(func() { close(release) })
	if err := move(testSystem, p.ids2name("cp")); err != nil {
		t.Fatal(err)
	}
	if err := move(testSystem, p.ids2name("cp")); CodeOf(err) != apitypes.CodeConflict {
		t.Errorf("second move: %v", err)
	}
	if _, err := p.c.CreateSnapshot(p.ctx, testSystem, db, apitypes.CreateSnapshotRequest{}); CodeOf(err) != apitypes.CodeConflict {
		t.Errorf("snapshot during a move: %v", err)
	}
}

func TestMoveEnvironmentRollsBack(t *testing.T) {
	p, lab, db, web, data := movePool(t)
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
		}
	}
	if _, err := p.c.MoveEnvironment(p.ctx, testSystem, staging, apitypes.MoveEnvironmentRequest{To: p.ids2name("cp")}); err != nil {
		t.Fatal(err)
	}
	m := p.waitMove(staging)
	if m.Status != apitypes.MoveFailed || !strings.Contains(m.Error, "health check") {
		t.Fatalf("move = %+v", m)
	}
	p.rt.FailHealthCheck(nil)
	assertStayed(t, p, lab, db, data)
	// web's route points at its container again, and the hold's port
	// closed after that.
	port := p.hostPort(web)
	if got := upstreamPort(t, lab.Routes(), "shop.example.com"); got != port {
		t.Errorf("after the rollback homelab routes web to port %d, want its container's %d", got, port)
	}
	for _, held := range []int{port, heldPort} {
		if lab.ForwardAddr(held) != "" {
			t.Errorf("homelab still listens on port %d after the rollback", held)
		}
	}
	// The move reads as failed just before its audit event is written.
	eventually(t, "the move_failed audit event", func() bool {
		evs, err := p.c.ListAudit(p.ctx, testSystem, AuditFilter{Action: "environment.move_failed"})
		if err != nil {
			t.Fatal(err)
		}
		return len(evs) == 1
	})
}

// A restore that holds its service's claim still refuses while the
// environment moves: a move hands its claims back while it waits for a
// server, and its rollback would start the service during the copy.
// Found in review.
func TestRestoreRefusesWhileAMoveIsOpen(t *testing.T) {
	p, _, db, _, _ := movePool(t)
	release := holdMoveAt(p, apitypes.MoveCopy)
	defer release()
	ss, err := p.c.scopeOf(p.ctx, p.serviceID(db))
	if err != nil {
		t.Fatal(err)
	}
	err = p.c.volumes.LockForRestore(p.ctx, ss.public(), snapshotRestore(1))
	if err == nil {
		p.c.volumes.Unlock(ss.svc.ID)
	}
	if CodeOf(err) != apitypes.CodeConflict || !strings.Contains(fmt.Sprint(err), "is moving") {
		t.Fatalf("LockForRestore during a move = %v", err)
	}
}

// A backup, snapshot or restore that gets its claim after a move began
// is refused before it records or makes anything: while the move waits
// for a server (it hands its claims back then), and once the move has
// finished, as the environment is no longer where the caller read it.
// Found in review.
func TestClaimRefusesAMoveSinceTheCallerLooked(t *testing.T) {
	p, _, db, _, _ := movePool(t)
	ss, err := p.c.scopeOf(p.ctx, p.serviceID(db))
	if err != nil {
		t.Fatal(err)
	}
	release := holdMoveAt(p, apitypes.MoveCopy)
	m, err := p.store.GetOpenEnvironmentMove(p.ctx, ss.env.ID)
	if err != nil {
		t.Fatal(err)
	}
	p.c.releaseMoving(m.ID) // as its driver does when it waits for a server
	err = p.c.claimWhere(p.ctx, ss, 0, errors.New("claimed"), "restore")
	if CodeOf(err) != apitypes.CodeConflict || !strings.Contains(fmt.Sprint(err), "is moving") {
		t.Fatalf("claimWhere during a move = %v", err)
	}
	release()
	if m := p.waitMove(EnvRef{"shop", "staging"}); m.Status != apitypes.MoveSucceeded {
		t.Fatalf("move = %+v", m)
	}
	err = p.c.claimWhere(p.ctx, ss, 0, errors.New("claimed"), "restore")
	if CodeOf(err) != apitypes.CodeConflict || !strings.Contains(fmt.Sprint(err), "moved to another server") {
		t.Fatalf("claimWhere after a move = %v", err)
	}
	if !p.c.claims.Claim(ss.svc.ID) {
		t.Fatal("a refused claim was kept")
	}
	p.c.claims.Release(ss.svc.ID)
}

// A move that rolled back stays rolled back when its driver is started
// once more: a resume lists the open moves and may get to one only after
// it ended.
func TestEndedMoveIsNotDrivenAgain(t *testing.T) {
	p, lab, db, _, data := movePool(t)
	staging := EnvRef{"shop", "staging"}
	p.rt.FailHealthCheck(func(spec node.ContainerSpec) error {
		if strings.HasPrefix(spec.Name, p.envPrefix(db)) {
			return errNotRunning
		}
		return nil
	})
	if _, err := p.c.MoveEnvironment(p.ctx, testSystem, staging, apitypes.MoveEnvironmentRequest{To: p.ids2name("cp")}); err != nil {
		t.Fatal(err)
	}
	if m := p.waitMove(staging); m.Status != apitypes.MoveFailed {
		t.Fatalf("move = %+v", m)
	}
	p.rt.FailHealthCheck(nil) // a second try would get through
	idle := func() bool {
		p.c.moves.mu.Lock()
		defer p.c.moves.mu.Unlock()
		return len(p.c.moves.driving) == 0
	}
	eventually(t, "the move's driver to end", idle)
	row, err := p.store.GetLatestEnvironmentMove(p.ctx, p.envID("staging"))
	if err != nil {
		t.Fatal(err)
	}
	p.c.startMoves([]int64{row.ID}, []func(){func() {}})
	eventually(t, "the second driver to end", idle)
	if m, err := p.c.EnvironmentMoveStatus(p.ctx, testSystem, staging); err != nil || m.Status != apitypes.MoveFailed {
		t.Fatalf("move after a second driver = %+v, %v", m, err)
	}
	assertStayed(t, p, lab, db, data)
}

// A daemon that dies at any step of a move finishes it on start: before
// the switch it rolls back, after it the clean-up goes on.
func TestMoveEnvironmentSurvivesACrashAtEveryStep(t *testing.T) {
	for _, step := range []apitypes.MoveStep{apitypes.MovePrepare, apitypes.MoveStop, apitypes.MoveCopy, apitypes.MoveStart, apitypes.MoveSwitch, apitypes.MoveCleanup} {
		t.Run(string(step), func(t *testing.T) {
			p, lab, db, web, data := movePool(t)
			staging := EnvRef{"shop", "staging"}
			reached, stuck := make(chan struct{}), make(chan struct{})
			p.c.moves.hook = func(_ int64, s apitypes.MoveStep) {
				if s == step {
					close(reached)
					<-stuck // the daemon dies here
				}
			}
			if _, err := p.c.MoveEnvironment(p.ctx, testSystem, staging, apitypes.MoveEnvironmentRequest{To: p.ids2name("cp")}); err != nil {
				t.Fatal(err)
			}
			<-reached
			p.crash()
			// Before the dead daemon's Close (cleanups run last first),
			// which waits for its move.
			t.Cleanup(func() { close(stuck) })
			m := p.waitMove(staging)
			if step == apitypes.MoveCleanup {
				if m.Status != apitypes.MoveSucceeded {
					t.Fatalf("move = %+v", m)
				}
				assertMoved(t, p, lab, db, web, data)
				return
			}
			if m.Status != apitypes.MoveFailed || !strings.Contains(m.Error, "restarted") {
				t.Fatalf("move = %+v", m)
			}
			assertStayed(t, p, lab, db, data)
		})
	}
}

// A move whose source goes offline waits for it, then goes on.
func TestMoveEnvironmentWaitsForAnOfflineServer(t *testing.T) {
	p, lab, db, web, data := movePool(t)
	staging := EnvRef{"shop", "staging"}
	reached, release := make(chan struct{}), make(chan struct{})
	p.c.moves.hook = func(_ int64, s apitypes.MoveStep) {
		if s == apitypes.MoveCleanup {
			close(reached)
			<-release
		}
	}
	if _, err := p.c.MoveEnvironment(p.ctx, testSystem, staging, apitypes.MoveEnvironmentRequest{To: p.ids2name("cp")}); err != nil {
		t.Fatal(err)
	}
	<-reached
	p.setOffline("homelab", true)
	p.c.moves.hook = nil
	close(release)
	eventually(t, "the move to wait", func() bool {
		p.c.moves.mu.Lock()
		defer p.c.moves.mu.Unlock()
		return len(p.c.moves.driving) == 0
	})
	if m, _ := p.c.EnvironmentMoveStatus(p.ctx, testSystem, staging); m.Status != apitypes.MoveRunning || m.Step != apitypes.MoveCleanup {
		t.Fatalf("move = %+v", m)
	}
	p.setOffline("homelab", false)
	p.c.NodeStatus(p.nodes.State(p.ids["homelab"]))
	if m := p.waitMove(staging); m.Status != apitypes.MoveSucceeded {
		t.Fatalf("move = %+v", m)
	}
	assertMoved(t, p, lab, db, web, data)
}

// A service stopped on purpose (ADR 0050) moves stopped: its data goes
// with it, nothing of it starts on the target, and it starts there when
// it is started again.
func TestMoveEnvironmentKeepsAStoppedServiceStopped(t *testing.T) {
	p, lab, db, web, data := movePool(t)
	if _, err := p.c.StopService(p.ctx, testSystem, db); err != nil {
		t.Fatal(err)
	}
	staging := EnvRef{"shop", "staging"}
	if _, err := p.c.MoveEnvironment(p.ctx, testSystem, staging, apitypes.MoveEnvironmentRequest{To: p.ids2name("cp")}); err != nil {
		t.Fatal(err)
	}
	if m := p.waitMove(staging); m.Status != apitypes.MoveSucceeded {
		t.Fatalf("move = %+v", m)
	}
	prefix := p.envPrefix(db)
	if got := envContainers(p.rt, prefix); len(got) != 1 || !slices.Contains(got, p.ctr(web, 1)) {
		t.Errorf("running on cp: %v, want web alone", got)
	}
	if got := envContainers(lab, prefix); len(got) != 0 {
		t.Errorf("left on homelab: %v", got)
	}
	if got := p.rt.VolumeData(p.volume(db, "data")); !bytes.Equal(got, data) {
		t.Errorf("db's data on cp = %q", got)
	}
	rel, err := p.c.StartService(p.ctx, testSystem, db)
	if err != nil {
		t.Fatal(err)
	}
	if r := p.wait(db, rel.Number); r.Status != apitypes.ReleaseActive || !slices.Contains(p.rt.Running(), p.ctr(db, rel.Number)) {
		t.Errorf("started again: %s, running %v", r.Status, p.rt.Running())
	}
}

// TestMoveWithoutDowntime: a write that lands while the move copies is
// on the target, requests are held during the switch and forwarded from
// the source after it, and a deploy during the move waits for it and
// runs on the target (ADR 0063).
func TestMoveWithoutDowntime(t *testing.T) {
	p, lab, db, web, _ := movePool(t)
	staging := EnvRef{"shop", "staging"}
	ss, err := p.c.serviceFor(p.ctx, testSystem, web, apitypes.ScopeRead, "testing")
	if err != nil {
		t.Fatal(err)
	}
	old, err := p.store.GetActiveRelease(p.ctx, ss.svc.ID)
	if err != nil || old.HostPort == 0 {
		t.Fatalf("web's release: %+v, %v", old, err)
	}
	echo, _ := echoServer(t)
	p.rt.DialTo(echo) // web's container on cp

	written := []byte("rows written while the copy ran")
	var held bool
	var restarted error
	// The deploy made during the move starts only once the move ended:
	// the order in which its environment as it was made is stale.
	moved := make(chan struct{})
	p.c.moves.deployHook = func() { <-moved }
	p.c.moves.hook = func(_ int64, s apitypes.MoveStep) {
		switch s {
		case apitypes.MoveStop: // after the live passes, before the fence
			lab.SetVolumeData(p.volume(db, "data"), written)
		case apitypes.MoveCopy: // in the hold
			i := slices.IndexFunc(lab.Routes(), func(r node.Route) bool { return slices.Contains(r.Hostnames, "shop.example.com") })
			held = i >= 0 && lab.Routes()[i].Hold
			_, restarted = p.c.Restart(p.ctx, testSystem, web)
		default:
		}
	}
	if _, err := p.c.MoveEnvironment(p.ctx, testSystem, staging, apitypes.MoveEnvironmentRequest{To: p.ids2name("cp")}); err != nil {
		t.Fatal(err)
	}
	m := p.waitMove(staging)
	close(moved)
	if m.Status != apitypes.MoveSucceeded || m.Services[0].Passes < 1 {
		t.Fatalf("move = %+v", m)
	}
	if got := p.rt.VolumeData(p.volume(db, "data")); !bytes.Equal(got, written) {
		t.Errorf("db's data on cp = %q, want the write made during the move", got)
	}
	if !held {
		t.Error("homelab didn't hold shop.example.com's requests during the switch")
	}
	if restarted != nil {
		t.Errorf("deploy during the move: %v", restarted)
	}
	if r := p.wait(web, 2); r.Status != apitypes.ReleaseActive || !slices.Contains(p.rt.Running(), p.ctr(web, 2)) {
		t.Errorf("the deploy made during the move: %s, on cp: %v", r.Status, p.rt.Running())
	}

	// A connection that still reaches homelab's route reaches web on cp,
	// through the hold's port, which isn't the release's.
	fwd := upstreamPort(t, lab.Routes(), "shop.example.com")
	if fwd == int(old.HostPort) {
		t.Errorf("homelab forwards web's release port %d, want the hold's own", fwd)
	}
	var addr string
	eventually(t, "homelab to forward web's route", func() bool { addr = lab.ForwardAddr(fwd); return addr != "" })
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.Write([]byte("GET /")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 5)
	if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != "GET /" {
		t.Fatalf("through the forward: %q, %v", buf, err)
	}
}

// TestMoveSwitchKeepsTheSourcesRoutes: the source's routes after the
// switch are the ones it held requests with, so Caddy has nothing to
// reload: a reload ends every held request with a 502. The moved service
// keeps its place before another service on the source, and its route
// is traced before the hold, in it and after the switch alike: a hold
// that changed the config would reload Caddy too, and that ends requests
// on idle keep-alive connections. Only the token differs once the
// service's release is the one on its new server, and tokens aren't in
// Caddy's config.
func TestMoveSwitchKeepsTheSourcesRoutes(t *testing.T) {
	p, lab, _, _, _ := movePool(t)
	p.mustEnv("shop", "qa", "", "homelab")
	docs := p.createService("qa", "docs", apitypes.CreateServiceRequest{Port: 8080})
	p.deploy(docs, "docs:1")
	if _, err := p.c.AddDomain(p.ctx, testSystem, docs, apitypes.AddDomainRequest{Hostname: "docs.example.com"}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.c.EnableTraces(p.ctx, testSystem); err != nil {
		t.Fatal(err)
	}
	// Whether a route is traced is in Caddy's config, its token isn't.
	shape := func(routes []node.Route) string {
		routes = slices.Clone(routes)
		for i := range routes {
			if routes[i].Trace != "" {
				routes[i].Trace = "traced"
			}
			// The hold itself is an upstream file, read per request
			// (ADR 0091), and the hold port is the route's from then on.
			routes[i].Hold, routes[i].Upstream = false, ""
		}
		return fmt.Sprint(routes)
	}
	before := lab.Routes()
	var inHold []node.Route
	p.c.moves.hook = func(_ int64, s apitypes.MoveStep) {
		if s == apitypes.MoveCopy {
			inHold = lab.Routes()
		}
	}
	staging := EnvRef{"shop", "staging"}
	if _, err := p.c.MoveEnvironment(p.ctx, testSystem, staging, apitypes.MoveEnvironmentRequest{To: p.ids2name("cp")}); err != nil {
		t.Fatal(err)
	}
	if m := p.waitMove(staging); m.Status != apitypes.MoveSucceeded {
		t.Fatalf("move = %+v", m)
	}
	after := lab.Routes()
	if i := slices.IndexFunc(after, func(r node.Route) bool { return slices.Contains(r.Hostnames, "shop.example.com") }); i < 0 || !after[i].Hold || after[i].Trace == "" {
		t.Fatalf("homelab's forwarded route: %+v", after)
	}
	if shape(before) != shape(inHold) {
		t.Errorf("homelab's routes changed when the hold began:\nbefore      %+v\nin the hold %+v", before, inHold)
	}
	for i := range inHold {
		if inHold[i].Trace != "" {
			inHold[i].Trace = "traced"
		}
	}
	for i := range after {
		if after[i].Trace != "" {
			after[i].Trace = "traced"
		}
	}
	if fmt.Sprint(inHold) != fmt.Sprint(after) {
		t.Errorf("homelab's routes changed at the switch:\nin the hold %+v\nafter       %+v", inHold, after)
	}
}

// heldConn connects to a port a server listens on for a move and sends
// a request, the way Caddy does for a held route.
func heldConn(t *testing.T, addr string) net.Conn {
	t.Helper()
	if addr == "" {
		t.Fatal("nothing listens on the held port")
	}
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if _, err := conn.Write([]byte("GET /")); err != nil {
		t.Fatal(err)
	}
	return conn
}

// readsBack checks that a held connection reached the echo server.
func readsBack(t *testing.T, conn net.Conn, what string) {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	buf := make([]byte, 5)
	if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != "GET /" {
		t.Errorf("%s: %q, %v", what, buf, err)
	}
}

// upstreamPort is the port of the route serving host.
func upstreamPort(t *testing.T, routes []node.Route, host string) int {
	t.Helper()
	i := slices.IndexFunc(routes, func(r node.Route) bool { return slices.Contains(r.Hostnames, host) })
	if i < 0 {
		t.Fatalf("no route for %s in %+v", host, routes)
	}
	_, port, _ := net.SplitHostPort(routes[i].Upstream)
	n, err := strconv.Atoi(port)
	if err != nil {
		t.Fatalf("route for %s: upstream %q", host, routes[i].Upstream)
	}
	return n
}

// TestMoveHoldsConnections: in the hold the source's route points at a
// fresh port the source listens on, before the service stops, so no
// request meets the stopping container (ADR 0091). Its connections wait
// for the switch, then reach the target. Moving back to a server that
// forwards the service, its forward's connections wait the same way and
// reach the new container there, not the one the forward pointed at, now
// stopped.
func TestMoveHoldsConnections(t *testing.T) {
	p, lab, _, web, _ := movePool(t)
	echo, _ := echoServer(t)
	p.rt.DialTo(echo)
	lab.DialTo(echo)
	labPort := p.hostPort(web)
	var conn net.Conn
	var heldPort int
	p.c.moves.hook = func(_ int64, s apitypes.MoveStep) {
		if s == apitypes.MoveCopy { // in the hold, web stopped on the source
			heldPort = upstreamPort(t, lab.Routes(), "shop.example.com")
			conn = heldConn(t, lab.ForwardAddr(heldPort))
		}
	}
	staging := EnvRef{"shop", "staging"}
	if _, err := p.c.MoveEnvironment(p.ctx, testSystem, staging, apitypes.MoveEnvironmentRequest{To: p.ids2name("cp")}); err != nil {
		t.Fatal(err)
	}
	if m := p.waitMove(staging); m.Status != apitypes.MoveSucceeded {
		t.Fatalf("move = %+v", m)
	}
	readsBack(t, conn, "a connection held on homelab")
	if heldPort == labPort {
		t.Errorf("homelab held web on its release's port %d, want a fresh one", labPort)
	}

	var back, forwarded net.Conn
	p.c.moves.hook = func(_ int64, s apitypes.MoveStep) {
		if s == apitypes.MoveCopy {
			back = heldConn(t, p.rt.ForwardAddr(upstreamPort(t, p.rt.Routes(), "shop.example.com")))
			forwarded = heldConn(t, lab.ForwardAddr(heldPort))
		}
	}
	if _, err := p.c.MoveEnvironment(p.ctx, testSystem, staging, apitypes.MoveEnvironmentRequest{To: "homelab"}); err != nil {
		t.Fatal(err)
	}
	if m := p.waitMove(staging); m.Status != apitypes.MoveSucceeded {
		t.Fatalf("move back = %+v", m)
	}
	readsBack(t, back, "a connection held on cp")
	readsBack(t, forwarded, "a connection to homelab's forward")
}

// TestMoveRefusesALongHold: data that keeps changing faster than the
// copy catches up fails the move before anything stops, instead of
// holding requests for longer than the budget.
func TestMoveRefusesALongHold(t *testing.T) {
	p, lab, db, _, data := movePool(t)
	staging := EnvRef{"shop", "staging"}
	lab.OnJob(func(spec node.JobSpec) (node.JobResult, error) {
		if spec.Script == moveSizeScript {
			return node.JobResult{Output: "dock-move: kib 4\n"}, nil
		}
		if strings.Contains(spec.Script, "send --live") {
			time.Sleep(40 * time.Millisecond) // a pass this slow, every time
		}
		return node.JobResult{}, fake.ErrDefault
	})
	p.c.moves.holdUnit = 10 * time.Millisecond // a hold of 5 is 50 ms
	if _, err := p.c.MoveEnvironment(p.ctx, testSystem, staging, apitypes.MoveEnvironmentRequest{To: p.ids2name("cp"), MaxHold: 5}); err != nil {
		t.Fatal(err)
	}
	m := p.waitMove(staging)
	if m.Status != apitypes.MoveFailed || m.Step != apitypes.MoveSync || !strings.Contains(m.Error, "--max-hold") || m.DowntimeFrom != nil {
		t.Fatalf("move = %+v", m)
	}
	assertStayed(t, p, lab, db, data)
}

// TestMoveKeepsOneGeneratedDomainPerServer: moving back and forth keeps
// one generated domain per server that serves the service (the one it is
// on, and the one forwarding it) instead of piling up new ones, moving
// back needs no DNS change for its own name, and removing a server drops
// the name under its base domain (ADR 0063).
func TestMoveKeepsOneGeneratedDomainPerServer(t *testing.T) {
	p, _, _, web, _ := movePool(t)
	staging := EnvRef{"shop", "staging"}
	cp := p.ids2name("cp")
	for name, base := range map[string]string{"homelab": "lab.example.dev", cp: "cp.example.dev"} {
		if _, err := p.c.UpdateServer(p.ctx, testSystem, name, apitypes.UpdateServerRequest{BaseDomain: new(base)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := p.c.GenerateDomain(p.ctx, testSystem, web); err != nil {
		t.Fatal(err)
	}
	ss, err := p.c.serviceFor(p.ctx, testSystem, web, apitypes.ScopeRead, "testing")
	if err != nil {
		t.Fatal(err)
	}
	// Its paths come along to each of them.
	api := p.createService("staging", "api", apitypes.CreateServiceRequest{Image: "app:1", Port: 8080})
	p.deploy(api, "app:1")
	first, err := p.store.ListDomainsByService(p.ctx, ss.svc.ID)
	if err != nil {
		t.Fatal(err)
	}
	host := first[slices.IndexFunc(first, func(d store.Domain) bool { return d.Generated })].Hostname
	if _, err := p.c.SetPath(p.ctx, testSystem, api, apitypes.SetPathRequest{Hostname: host, Path: "/api", StripPrefix: true}); err != nil {
		t.Fatal(err)
	}
	generated := func() []string {
		t.Helper()
		doms, err := p.store.ListDomainsByService(p.ctx, ss.svc.ID)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, d := range doms {
			if d.Generated {
				out = append(out, d.Hostname)
			}
		}
		slices.Sort(out)
		return out
	}
	move := func(to string) apitypes.EnvironmentMove {
		t.Helper()
		if _, err := p.c.MoveEnvironment(p.ctx, testSystem, staging, apitypes.MoveEnvironmentRequest{To: to}); err != nil {
			t.Fatal(err)
		}
		m := p.waitMove(staging)
		if m.Status != apitypes.MoveSucceeded {
			t.Fatalf("move to %s = %+v", to, m)
		}
		return m
	}
	// One under each base, kept from the first move on: moving back and
	// forth never makes a new hostname.
	var both []string
	var onCP string
	for i, to := range []string{cp, "homelab", cp} {
		m := move(to)
		got := generated()
		if i == 0 {
			both = got
			for _, host := range got {
				if generatedLike("web-shop-staging", "cp.example.dev").MatchString(host) {
					onCP = host
				}
			}
			if len(got) != 2 || onCP == "" || !slices.ContainsFunc(got, generatedLike("web-shop-staging", "lab.example.dev").MatchString) {
				t.Fatalf("after move 1: generated domains %v, want one under each base", got)
			}
		}
		if !slices.Equal(got, both) {
			t.Fatalf("after move %d (to %s): generated domains %v, want %v", i+1, to, got, both)
		}
		paths, err := p.c.ListPaths(p.ctx, testSystem, api)
		if err != nil || len(paths) != 2 || !paths[0].StripPrefix || !paths[1].StripPrefix || paths[0].Hostname == paths[1].Hostname {
			t.Errorf("after move %d: api's paths = %+v, %v", i+1, paths, err)
		}
		if notes := strings.Join(m.Notes, "\n"); strings.Contains(notes, "point the DNS of web-shop-staging") {
			t.Errorf("move %d asks to repoint a generated domain: %s", i+1, notes)
		}
	}
	if err := p.c.RemoveServer(p.ctx, testSystem, "homelab"); err != nil {
		t.Fatal(err)
	}
	if got := generated(); !slices.Equal(got, []string{onCP}) {
		t.Fatalf("after removing homelab: generated domains %v, want %v", got, onCP)
	}
}

// A server's base domain can be a parent of another's (example.dev and
// lab.example.dev): a name under the node's base isn't the control
// plane's, so moving to the control plane gives the service one there.
func TestMoveWithNestedBaseDomains(t *testing.T) {
	p, _, _, web, _ := movePool(t)
	staging := EnvRef{"shop", "staging"}
	cp := p.ids2name("cp")
	for name, base := range map[string]string{"homelab": "lab.example.dev", cp: "example.dev"} {
		if _, err := p.c.UpdateServer(p.ctx, testSystem, name, apitypes.UpdateServerRequest{BaseDomain: new(base)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := p.c.GenerateDomain(p.ctx, testSystem, web); err != nil {
		t.Fatal(err)
	}
	if _, err := p.c.MoveEnvironment(p.ctx, testSystem, staging, apitypes.MoveEnvironmentRequest{To: cp}); err != nil {
		t.Fatal(err)
	}
	if m := p.waitMove(staging); m.Status != apitypes.MoveSucceeded {
		t.Fatalf("move = %+v", m)
	}
	doms, err := p.c.ListDomains(p.ctx, testSystem, web)
	if err != nil {
		t.Fatal(err)
	}
	var bases []string
	for _, d := range doms {
		if d.Generated {
			_, base, _ := strings.Cut(d.Hostname, ".")
			bases = append(bases, base)
		}
	}
	slices.Sort(bases)
	if want := []string{"example.dev", "lab.example.dev"}; !slices.Equal(bases, want) {
		t.Errorf("generated domains under %v, want one under each of %v", bases, want)
	}
}

// TestMoveCopiesServicesSideBySide: in the hold, the final copies of an
// environment's stateful services run at the same time, so requests wait
// for the slowest copy rather than the sum of them.
func TestMoveCopiesServicesSideBySide(t *testing.T) {
	p, lab, db, _, data := movePool(t)
	cache := p.createService("staging", "cache", apitypes.CreateServiceRequest{Port: 6379})
	if _, err := p.c.AddVolume(p.ctx, testSystem, cache, apitypes.AddVolumeRequest{Name: "data", MountPath: "/data"}); err != nil {
		t.Fatal(err)
	}
	p.deploy(cache, "redis:8")
	both := make(chan struct{})
	var mu sync.Mutex
	finals, together := 0, false
	lab.OnJob(func(spec node.JobSpec) (node.JobResult, error) {
		if spec.Script == moveSizeScript {
			return node.JobResult{Output: "dock-move: kib 4\n"}, nil
		}
		// A final pass's sender: the first waits for the second.
		if strings.Contains(spec.Script, " send ") && !strings.Contains(spec.Script, string(syncLive)) && !strings.Contains(spec.Script, string(syncCheck)) {
			mu.Lock()
			finals++
			if finals == 2 {
				together = true
				close(both)
			}
			mu.Unlock()
			select {
			case <-both:
			case <-time.After(2 * time.Second):
			}
		}
		return node.JobResult{}, fake.ErrDefault
	})
	staging := EnvRef{"shop", "staging"}
	if _, err := p.c.MoveEnvironment(p.ctx, testSystem, staging, apitypes.MoveEnvironmentRequest{To: p.ids2name("cp")}); err != nil {
		t.Fatal(err)
	}
	if m := p.waitMove(staging); m.Status != apitypes.MoveSucceeded {
		t.Fatalf("move = %+v", m)
	}
	mu.Lock()
	defer mu.Unlock()
	if !together {
		t.Error("db's and cache's final copies ran one after the other")
	}
	if got := p.rt.VolumeData(p.volume(db, "data")); !bytes.Equal(got, data) {
		t.Errorf("db's data on cp = %q", got)
	}
}

// TestForwardLeavesOutOtherServersNames: the server a service moved away
// from forwards its own generated name and its custom domains, not the
// name the move made under the target's base: that would change its
// config, and the next move's hold would reload its Caddy.
func TestForwardLeavesOutOtherServersNames(t *testing.T) {
	p, lab, _, web, _ := movePool(t)
	cp := p.ids2name("cp")
	for name, base := range map[string]string{"homelab": "lab.example.dev", cp: "cp.example.dev"} {
		if _, err := p.c.UpdateServer(p.ctx, testSystem, name, apitypes.UpdateServerRequest{BaseDomain: new(base)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := p.c.GenerateDomain(p.ctx, testSystem, web); err != nil {
		t.Fatal(err)
	}
	staging := EnvRef{"shop", "staging"}
	if _, err := p.c.MoveEnvironment(p.ctx, testSystem, staging, apitypes.MoveEnvironmentRequest{To: cp}); err != nil {
		t.Fatal(err)
	}
	if m := p.waitMove(staging); m.Status != apitypes.MoveSucceeded {
		t.Fatalf("move = %+v", m)
	}
	// The next change on homelab (the hold of another move) renders its
	// routes again.
	if err := p.c.applyRoutes(p.ctx, p.ids["homelab"]); err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(lab.Routes(), func(r node.Route) bool { return slices.Contains(r.Hostnames, "shop.example.com") })
	if i < 0 {
		t.Fatalf("homelab doesn't forward web: %+v", lab.Routes())
	}
	hosts := lab.Routes()[i].Hostnames
	if !slices.ContainsFunc(hosts, generatedLike("web-shop-staging", "lab.example.dev").MatchString) {
		t.Errorf("homelab forwards %v, without web's name under its own base", hosts)
	}
	if slices.ContainsFunc(hosts, generatedLike("web-shop-staging", "cp.example.dev").MatchString) {
		t.Errorf("homelab forwards %v, with web's name under cp's base", hosts)
	}
}

// TestDeleteEnvironmentClosesItsForwards: deleting an environment that
// moved away takes its forward's row and closes the listener on the
// server it left. A listener left open holds a port the store reads as
// free, and the next release there given that port can't bind it.
func TestDeleteEnvironmentClosesItsForwards(t *testing.T) {
	p, lab, _, _, _ := movePool(t)
	staging := EnvRef{"shop", "staging"}
	if _, err := p.c.MoveEnvironment(p.ctx, testSystem, staging, apitypes.MoveEnvironmentRequest{To: p.ids2name("cp")}); err != nil {
		t.Fatal(err)
	}
	if m := p.waitMove(staging); m.Status != apitypes.MoveSucceeded {
		t.Fatalf("move = %+v", m)
	}
	fwd := upstreamPort(t, lab.Routes(), "shop.example.com")
	eventually(t, "homelab to forward web's port", func() bool { return lab.ForwardAddr(fwd) != "" })

	if _, err := p.c.DeleteEnvironment(p.ctx, testSystem, staging, apitypes.DeleteEnvironmentRequest{Confirm: "staging"}); err != nil {
		t.Fatal(err)
	}
	if lab.ForwardAddr(fwd) != "" {
		t.Errorf("homelab still listens on port %d after its environment was deleted", fwd)
	}
	used, err := p.store.ListUsedHostPorts(p.ctx, p.ids["homelab"])
	if err != nil || slices.Contains(used, int64(fwd)) {
		t.Errorf("ports used on homelab = %v, %v; want %d free", used, err, fwd)
	}
}

// A move frees the host ports its services' retired releases hold on the
// source: the source's sweep counts only the environments still there,
// so after the move nothing else would. Found by TestPropertyMovesAndDrains.
func TestMoveFreesRetiredPorts(t *testing.T) {
	p, lab, _, web, _ := movePool(t)
	// Release 1's container fails to stop once release 2 is live: it
	// keeps its port until a sweep sees the container gone.
	lab.FailStop(errors.New("daemon busy"))
	r2 := p.deploy(web, "app:2")
	// Release 1 retires after release 2 went live: wait for its failed
	// stop before the failure ends.
	eventually(t, "release 1's stop to fail", func() bool {
		events, _ := p.store.ListReleaseEvents(p.ctx, r2.ID)
		return slices.ContainsFunc(events, func(e store.ReleaseEvent) bool { return strings.HasPrefix(e.Message, "Could not stop release 1") })
	})
	lab.FailStop(nil)
	old, err := p.store.GetReleaseByNumber(p.ctx, store.GetReleaseByNumberParams{ServiceID: p.serviceID(web), Number: 1})
	if err != nil || old.Status != string(apitypes.ReleaseSuperseded) || old.HostPort == 0 {
		t.Fatalf("release 1 = %s holding port %d (%v); want superseded with its port", old.Status, old.HostPort, err)
	}
	if _, err := p.c.MoveEnvironment(p.ctx, testSystem, EnvRef{"shop", "staging"}, apitypes.MoveEnvironmentRequest{To: p.ids2name("cp")}); err != nil {
		t.Fatal(err)
	}
	if m := p.waitMove(EnvRef{"shop", "staging"}); m.Status != apitypes.MoveSucceeded {
		t.Fatalf("move = %+v", m)
	}
	if old, err = p.store.GetRelease(p.ctx, old.ID); err != nil || old.HostPort != 0 {
		t.Errorf("release 1 still holds port %d after the move (%v)", old.HostPort, err)
	}
}

// A release that goes live between a move's pre-flight and its start (a
// deploy quicker than the volumes' measuring) refuses the move, which a
// drain tries again: the move would start the release it read, which
// no longer serves, on the target, next to the one that does on the
// source. Found by TestPropertyMovesAndDrains.
func TestMoveRefusesAReleaseThatWentLiveMeanwhile(t *testing.T) {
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

// TestForwardKeepsCrawlerRules: the server a service moved away from
// still applies its site's crawler rules on the forward, which reaches
// the app without the new server's proxy, but counts nothing there
// (ADR 0123).
func TestForwardKeepsCrawlerRules(t *testing.T) {
	p, lab, _, web, _ := movePool(t)
	site, err := p.c.EnableServiceAnalytics(p.ctx, testSystem, web)
	if err != nil {
		t.Fatal(err)
	}
	block := map[string]string{"ai-training": "block"}
	if _, err := p.c.UpdateSite(p.ctx, testSystem, "shop", site.Name, apitypes.UpdateSiteRequest{Settings: apitypes.SiteSettings{Crawlers: &block}}); err != nil {
		t.Fatal(err)
	}
	staging := EnvRef{"shop", "staging"}
	if _, err := p.c.MoveEnvironment(p.ctx, testSystem, staging, apitypes.MoveEnvironmentRequest{To: p.ids2name("cp")}); err != nil {
		t.Fatal(err)
	}
	if m := p.waitMove(staging); m.Status != apitypes.MoveSucceeded {
		t.Fatalf("move = %+v", m)
	}
	if err := p.c.applyRoutes(p.ctx, p.ids["homelab"]); err != nil {
		t.Fatal(err)
	}
	route := func(rt *fake.Runtime) node.Route {
		i := slices.IndexFunc(rt.Routes(), func(r node.Route) bool { return slices.Contains(r.Hostnames, "shop.example.com") })
		if i < 0 {
			t.Fatalf("no route for shop.example.com: %+v", rt.Routes())
		}
		return rt.Routes()[i]
	}
	if r := route(lab); r.Crawlers["ai-training"] != bots.Block || len(r.Analytics) != 0 {
		t.Errorf("homelab's forward: crawlers %v, analytics %+v", r.Crawlers, r.Analytics)
	}
	if r := route(p.rt); r.Crawlers["ai-training"] != bots.Block || len(r.Analytics) == 0 {
		t.Errorf("cp's route: crawlers %v, analytics %+v", r.Crawlers, r.Analytics)
	}

	// Changing the rules, or turning analytics off, reaches the forward.
	slow := map[string]string{"ai-training": "slow"}
	if _, err := p.c.UpdateSite(p.ctx, testSystem, "shop", site.Name, apitypes.UpdateSiteRequest{Settings: apitypes.SiteSettings{Crawlers: &slow}}); err != nil {
		t.Fatal(err)
	}
	if r := route(lab); r.Crawlers["ai-training"] != bots.Slow {
		t.Errorf("homelab's forward after the change: crawlers %v", r.Crawlers)
	}
	if err := p.c.DisableServiceAnalytics(p.ctx, testSystem, web); err != nil {
		t.Fatal(err)
	}
	if r := route(lab); len(r.Crawlers) != 0 {
		t.Errorf("homelab's forward with analytics off: crawlers %v", r.Crawlers)
	}
}

func TestMoveEnvironmentOverMemory(t *testing.T) {
	p, _, _, _, _ := movePool(t)
	staging := EnvRef{"shop", "staging"}
	p.configure(p.ids["cp"], poolServer{"cp", true, true, 1})
	p.createService("staging", "big", apitypes.CreateServiceRequest{MemoryMB: 2048})
	req := apitypes.MoveEnvironmentRequest{To: p.ids2name("cp")}
	if _, err := p.c.MoveEnvironment(p.ctx, testSystem, staging, req); CodeOf(err) != apitypes.CodeConflict || !strings.Contains(err.Error(), "dock env move staging -p shop --to "+req.To+" --over-memory") {
		t.Fatalf("without over_memory: %v", err)
	}
	req.OverMemory = true
	// Everything else is still checked.
	p.rt.SetHostStats(node.HostStats{Disks: []node.Disk{{Total: 40 << 30, Used: 40 << 30}}})
	if _, err := p.c.MoveEnvironment(p.ctx, testSystem, staging, req); CodeOf(err) != apitypes.CodeConflict || !strings.Contains(err.Error(), "disk") {
		t.Fatalf("a full disk: %v", err)
	}
	p.rt.SetHostStats(node.HostStats{Disks: []node.Disk{{Total: 40 << 30, Used: 1 << 30}}})
	if _, err := p.c.MoveEnvironment(p.ctx, testSystem, staging, req); err != nil {
		t.Fatal(err)
	}
	if m := p.waitMove(staging); m.Status != apitypes.MoveSucceeded || m.To != p.ids2name("cp") {
		t.Fatalf("move: %+v", m)
	}
}

// Archiving waits for a move: it would go on with what it took along, and
// run it on the target.
func TestArchiveWaitsForAMove(t *testing.T) {
	p, lab, _, web, _ := movePool(t)
	release := holdMoveAt(p, apitypes.MoveSync)
	_, err := p.c.ArchiveService(p.ctx, testSystem, web)
	wantCode(t, "archiving a service during a move", err, apitypes.CodeConflict)
	_, err = p.c.ArchiveProject(p.ctx, testSystem, "shop")
	wantCode(t, "archiving a project during a move", err, apitypes.CodeConflict)
	release()
	if m := p.waitMove(web.Env()); m.Status != apitypes.MoveSucceeded {
		t.Fatalf("move = %+v", m)
	}
	if _, err := p.c.ArchiveProject(p.ctx, testSystem, "shop"); err != nil {
		t.Fatalf("archiving after the move: %v", err)
	}
	eventually(t, "nothing of the project to run", func() bool {
		return len(envContainers(lab, p.envPrefix(web)))+len(envContainers(p.rt, p.envPrefix(web))) == 0
	})
}

// A preview whose pull request closes during a move is archived once the
// move ended.
func TestPreviewClosedDuringAMoveIsArchivedAfter(t *testing.T) {
	p, lab, _, web, _ := movePool(t)
	ss, err := p.c.scopeOf(p.ctx, p.serviceID(web))
	if err != nil {
		t.Fatal(err)
	}
	pv, err := p.store.CreatePreview(p.ctx, store.CreatePreviewParams{
		ProjectID: ss.project.ID, EnvironmentID: ss.env.ID, BaseEnvironmentID: p.envID("production"),
		Repo: "acme/shop", Number: 7, PrUpdatedAt: now(), CreatedAt: now(), UpdatedAt: now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	release := holdMoveAt(p, apitypes.MoveSync)
	p.c.previews.mu.Lock()
	archived, err := p.c.closePreview(p.ctx, testSystem, ss.envScope, pv, now(), "closed")
	p.c.previews.mu.Unlock()
	if err != nil || archived {
		t.Fatalf("closed during a move: archived %v, %v", archived, err)
	}
	prefix := p.envPrefix(web)
	release()
	eventually(t, "the preview to be archived", func() bool {
		e, err := p.store.GetEnvironment(p.ctx, ss.env.ID)
		return err == nil && e.ArchivedAt != nil && len(envContainers(lab, prefix))+len(envContainers(p.rt, prefix)) == 0
	})
}

// Once a move switched, archiving goes on without the old server, which may
// never come back, and stops what runs on the new one, also for a caller
// that looked before the move.
func TestArchiveGoesOnAfterAMoveSwitched(t *testing.T) {
	p, lab, db, web, _ := movePool(t)
	before, err := p.c.scopeOf(p.ctx, p.serviceID(web))
	if err != nil {
		t.Fatal(err)
	}
	old, container := p.envPrefix(db), p.ctr(web, 1)
	holdMoveAt(p, apitypes.MoveCleanup)
	p.setOffline("homelab", true)
	if _, err := p.c.archiveAs(p.ctx, before, "web-old"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "web to stop", func() bool { return !slices.Contains(p.rt.Running(), container) })
	if _, err := p.c.ArchiveProject(p.ctx, testSystem, "shop"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "nothing of the project to run", func() bool {
		return len(envContainers(lab, old))+len(envContainers(p.rt, old)) == 0
	})
}
