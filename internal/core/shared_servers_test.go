package core

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/shareddb"
	"github.com/NordTempo/tempoDock/internal/data"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/node/fake"
	"github.com/NordTempo/tempoDock/internal/store"
)

// sharedPool is movePool with a shared database main for staging, on
// homelab too, that shop's web and docs' web use.
type sharedPool struct {
	*pool
	lab           *fake.Runtime
	main          ServiceRef
	db, web, docs ServiceRef
	rows          []byte
}

var stagings = []EnvRef{{"main", "staging"}, {"shop", "staging"}, {"docs", "staging"}}

func newSharedPool(t *testing.T) *sharedPool {
	t.Helper()
	p, lab, db, web, _ := movePool(t)
	s := &sharedPool{pool: p, lab: lab, db: db, web: web, rows: []byte("every project's rows")}
	p.opts.DataEngines = []data.Engine{&shareEngine{plan: map[int64][]data.SharedDatabase{}, restoring: map[int64]bool{}, kept: map[int64][]string{}}}
	p.restart()
	s.atHomelab("docs")
	s.docs = ServiceRef{"docs", "staging", "web"}
	if _, err := p.c.CreateService(p.ctx, testSystem, s.docs.Env(), apitypes.CreateServiceRequest{Name: "web", Port: 8080}); err != nil {
		t.Fatal(err)
	}
	p.deploy(s.docs, "docs:1")
	svc, err := p.c.CreateSharedDatabase(p.ctx, testSystem, apitypes.CreateDatabaseRequest{Name: "main", Environment: "staging", Server: "homelab"})
	if err != nil {
		t.Fatal(err)
	}
	s.main = ServiceRef{svc.Project, svc.Environment, svc.Name}
	p.waitStatus(s.main, 1, apitypes.ReleaseActive)
	lab.SetVolumeData(p.volume(s.main, "data"), s.rows)
	for _, to := range []ServiceRef{s.web, s.docs} {
		if _, err := p.c.ConnectDatabase(p.ctx, testSystem, "main", apitypes.ConnectDatabaseRequest{Project: to.Project, Environment: "staging", Service: "web"}); err != nil {
			t.Fatal(err)
		}
		p.waitStatus(to, 2, apitypes.ReleaseActive)
	}
	return s
}

// atHomelab makes a project with a staging environment on homelab.
func (s *sharedPool) atHomelab(project string) {
	s.t.Helper()
	s.runsOn("staging", "homelab")
	s.project(project)
	s.mustEnv(project, "staging", "", "homelab")
	s.runsOn("staging")
}

// on fails unless main and both projects run on server and nowhere else,
// with main's data there and main in both projects' networks.
func (s *sharedPool) on(server string) {
	s.t.Helper()
	here, there := s.lab, s.rt
	if server != "homelab" {
		here, there = s.rt, s.lab
	}
	for ref, n := range map[ServiceRef]int{s.main: 1, s.web: 2, s.docs: 1} {
		if at := s.server(ref.Project, "staging"); at != server {
			s.t.Errorf("%s is on %s, want %s", ref.Env(), at, server)
		}
		if got := envContainers(here, s.envPrefix(ref)); len(got) != n {
			s.t.Errorf("%s runs %v on %s, want %d", ref.Env(), got, server, n)
		}
		if got := envContainers(there, s.envPrefix(ref)); len(got) != 0 {
			s.t.Errorf("%s left %v on the other server", ref.Env(), got)
		}
	}
	if got := here.VolumeData(s.volume(s.main, "data")); !bytes.Equal(got, s.rows) {
		s.t.Errorf("main's data on %s = %q", server, got)
	}
	eventually(s.t, "main to be in its projects' networks", func() bool { return s.reached(here) == 2 })
}

// reached is how many projects' networks main's container on rt is in.
func (s *sharedPool) reached(rt *fake.Runtime) int {
	ctrs, err := rt.List(s.ctx)
	if err != nil {
		s.t.Fatal(err)
	}
	for _, ct := range ctrs {
		if strings.HasPrefix(ct.Name, s.envPrefix(s.main)) {
			return len(rt.NetworkJoins(ct.ID))
		}
	}
	return 0
}

func (s *sharedPool) moveTogether(to string) {
	s.t.Helper()
	if _, err := s.c.MoveEnvironment(s.ctx, testSystem, EnvRef{"docs", "staging"}, apitypes.MoveEnvironmentRequest{To: s.ids2name(to), Together: true}); err != nil {
		s.t.Fatal(err)
	}
}

func (s *sharedPool) ended(want apitypes.MoveStatus) {
	s.t.Helper()
	for _, env := range stagings {
		if m := s.waitMove(env); m.Status != want {
			s.t.Fatalf("the move of %s: %s at %s: %s", env, m.Status, m.Step, m.Error)
		}
	}
}

func TestEnvironmentsThatShareADatabaseMoveTogether(t *testing.T) {
	t.Parallel()
	s := newSharedPool(t)
	for _, env := range stagings {
		_, err := s.c.MoveEnvironment(s.ctx, testSystem, env, apitypes.MoveEnvironmentRequest{To: s.ids2name("cp")})
		wantCode(t, "moving "+env.Project+" alone", err, apitypes.CodeMovesTogether)
		if !strings.Contains(err.Error(), "main/staging, shop/staging, docs/staging") {
			t.Errorf("moving %s alone: %v", env, err)
		}
	}

	var started []string
	var reached int
	s.rt.FailHealthCheck(func(spec node.ContainerSpec) error {
		for _, ref := range []ServiceRef{s.main, s.web, s.docs} {
			if strings.HasPrefix(spec.Name, s.envPrefix(ref)) {
				started = append(started, ref.Project)
			}
		}
		return nil
	})
	s.c.moves.hook = func(_ int64, step apitypes.MoveStep) {
		if step == apitypes.MoveSwitch {
			reached = s.reached(s.rt)
		}
		if step != apitypes.MoveCopy {
			return
		}
		for _, ref := range []ServiceRef{s.main, s.web, s.docs} {
			if got := envContainers(s.lab, s.envPrefix(ref)); len(got) != 0 {
				t.Errorf("%v still run while the last changes copy", got)
			}
		}
	}
	s.moveTogether("cp")
	s.ended(apitypes.MoveSucceeded)
	s.on(s.ids2name("cp"))
	if len(started) != 4 || started[0] != "main" {
		t.Errorf("started %v, want main first", started)
	}
	if reached != 2 {
		t.Errorf("main was in %d projects' networks before the switch, want 2", reached)
	}
}

func TestNobodyConnectsToADatabaseThatMoves(t *testing.T) {
	t.Parallel()
	s := newSharedPool(t)
	s.atHomelab("notes")
	at, gate := make(chan struct{}), make(chan struct{})
	goOn := sync.OnceFunc(func() { close(gate) })
	t.Cleanup(goOn)
	s.c.moves.hook = func(_ int64, step apitypes.MoveStep) {
		if step == apitypes.MoveSync {
			select {
			case <-at:
			default:
				close(at)
				<-gate
			}
		}
	}
	s.moveTogether("cp")
	<-at
	main, err := s.c.loadService(s.ctx, testSystem.OrgID, s.main)
	if err != nil {
		t.Fatal(err)
	}
	notes, err := s.c.loadEnv(s.ctx, testSystem.OrgID, EnvRef{"notes", "staging"})
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = s.c.shared.Add(s.ctx, s.store.Queries, main.public(), notes.public(), shareddb.Request{})
	wantCode(t, "connecting while it moves", err, apitypes.CodeConflict)
	_, err = s.c.DisconnectDatabase(s.ctx, testSystem, "main", s.docs.Env(), "", "")
	wantCode(t, "disconnecting while it moves", err, apitypes.CodeConflict)
	goOn()
	s.ended(apitypes.MoveSucceeded)
	if _, _, err = s.c.shared.Add(s.ctx, s.store.Queries, main.public(), notes.public(), shareddb.Request{}); err == nil || !strings.Contains(err.Error(), "moved to another server meanwhile") {
		t.Errorf("connecting to a database that has moved: %v", err)
	}
}

// A request to change a locked environment is for that one only.
func TestAMoveTogetherNeedsEveryLockOpen(t *testing.T) {
	t.Parallel()
	s := newSharedPool(t)
	for _, env := range []EnvRef{{"main", "staging"}, {"docs", "staging"}} {
		if _, err := s.c.LockEnvironment(s.ctx, testSystem, env, apitypes.LockEnvironmentRequest{}); err != nil {
			t.Fatal(err)
		}
	}
	docs, err := s.c.loadEnv(s.ctx, testSystem.OrgID, EnvRef{"docs", "staging"})
	if err != nil {
		t.Fatal(err)
	}
	agent := Actor{Kind: "token", OrgID: testSystem.OrgID, Name: "ops", Scope: apitypes.ScopeAdmin, Platform: apitypes.PlatformOperator, granted: docs.env.ID}
	_, err = s.c.MoveEnvironment(s.ctx, agent, EnvRef{"docs", "staging"}, apitypes.MoveEnvironmentRequest{To: s.ids2name("cp"), Together: true})
	wantCode(t, "moving with a locked one", err, apitypes.CodeForbidden)
	if _, asks := errors.AsType[*LockedError](err); asks || !strings.Contains(err.Error(), "main/staging moves along and is locked") {
		t.Errorf("moving with a locked one: %v", err)
	}
}

// The database that doesn't start again is tried until it does, though its
// projects only wait for the server they were to move to.
func TestAMoveTogetherBringsAllBackWithoutItsTarget(t *testing.T) {
	t.Parallel()
	s := newSharedPool(t)
	s.moveTogether("cp")
	s.ended(apitypes.MoveSucceeded)
	ctrs, err := s.rt.List(s.ctx)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(ctrs, func(ct node.Container) bool { return strings.HasPrefix(ct.Name, s.envPrefix(s.main)) })
	s.c.moves.holdUnit = 100 * time.Millisecond
	var once sync.Once
	gone := make(chan struct{})
	var other node.Container
	s.c.moves.hook = func(_ int64, step apitypes.MoveStep) {
		if step != apitypes.MoveCopy {
			return
		}
		once.Do(func() {
			s.setOffline("homelab", true)
			s.lab.FailStart(errNotRunning)
			var err error
			if other, err = s.rt.Start(s.ctx, node.ContainerSpec{Name: ctrs[i].Name}); err != nil {
				t.Error(err)
			}
			close(gone)
		})
	}
	s.moveTogether("homelab")
	<-gone
	eventually(t, "docs to run again", func() bool { return len(envContainers(s.rt, s.envPrefix(s.docs))) == 1 })
	if err := errors.Join(s.rt.Stop(s.ctx, other.ID, 0), s.rt.Remove(s.ctx, other.ID, node.RemoveOptions{})); err != nil {
		t.Fatal(err)
	}
	eventually(t, "main to run again", func() bool { return len(envContainers(s.rt, s.envPrefix(s.main))) == 1 })
	s.setOffline("homelab", false)
	s.c.NodeStatus(s.nodes.State(s.ids["homelab"]))
	s.ended(apitypes.MoveFailed)
	s.on(s.ids2name("cp"))
}

// What one environment fails at takes all of them back.
func TestAMoveTogetherRollsBackTogether(t *testing.T) {
	t.Parallel()
	s := newSharedPool(t)
	s.rt.FailHealthCheck(func(spec node.ContainerSpec) error {
		if strings.HasPrefix(spec.Name, s.envPrefix(s.docs)) {
			return errNotRunning
		}
		return nil
	})
	s.moveTogether("cp")
	s.ended(apitypes.MoveFailed)
	if m := s.waitMove(EnvRef{"main", "staging"}); !strings.Contains(m.Error, "docs/staging") {
		t.Errorf("main's move doesn't say what failed: %s", m.Error)
	}
	s.on("homelab")
	ops := s.lab.Ops()
	again := 0
	for i, op := range ops {
		if strings.HasPrefix(op, "start "+s.envPrefix(s.main)) {
			again = i
		}
	}
	joins := slices.IndexFunc(ops[again:], func(op string) bool { return strings.HasPrefix(op, "join networks "+s.envPrefix(s.main)) })
	docs := slices.IndexFunc(ops[again:], func(op string) bool { return strings.HasPrefix(op, "start "+s.envPrefix(s.docs)) })
	if joins < 0 || docs < joins {
		t.Errorf("projects start again before they reach main: %v", ops[again:])
	}
	// Docker keeps a network that main's container is in.
	ops = s.rt.Ops()
	gone := slices.IndexFunc(ops, func(op string) bool { return strings.HasPrefix(op, "remove "+s.envPrefix(s.main)) })
	network := slices.IndexFunc(ops, func(op string) bool { return strings.HasPrefix(op, "remove network ") })
	if gone < 0 || network < gone {
		t.Errorf("the target's networks go before main's container: %v", ops)
	}
}

// A server that comes back just before a move's driver leaves isn't missed.
func TestDrivenMovesAreLookedAtOnceMore(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	released := 0
	h.c.moves.driving[1] = func() { released++ }
	h.c.startMoves([]int64{1}, []func(){func() { released++ }})
	if h.c.leaveMoves([]int64{1}, false) || released != 0 {
		t.Error("the driver left a move that was to be looked at again")
	}
	if !h.c.leaveMoves([]int64{1}, false) || released != 2 || len(h.c.moves.driving) != 0 {
		t.Errorf("the driver didn't leave: %d released", released)
	}
}

func TestAMoveTogetherSurvivesACrashAtEveryStep(t *testing.T) {
	t.Parallel()
	for _, step := range []apitypes.MoveStep{apitypes.MovePrepare, apitypes.MoveStop, apitypes.MoveCopy, apitypes.MoveStart, apitypes.MoveSwitch, apitypes.MoveCleanup} {
		// Before the first of them is at the step, and once it is.
		for _, nth := range []int{1, 2} {
			t.Run(string(step)+" "+string(rune('0'+nth)), func(t *testing.T) {
				s := newSharedPool(t)
				reached, stuck := make(chan struct{}), make(chan struct{})
				seen := make(chan struct{}, 10)
				s.c.moves.hook = func(_ int64, at apitypes.MoveStep) {
					if at != step {
						return
					}
					seen <- struct{}{}
					if len(seen) == nth {
						close(reached)
						<-stuck
					}
				}
				s.moveTogether("cp")
				<-reached
				s.crash()
				t.Cleanup(func() { close(stuck) })
				if step == apitypes.MoveCleanup {
					s.ended(apitypes.MoveSucceeded)
					s.on(s.ids2name("cp"))
					return
				}
				s.ended(apitypes.MoveFailed)
				s.on("homelab")
			})
		}
	}
}

func TestDrainMovesWhatSharesADatabaseTogether(t *testing.T) {
	t.Parallel()
	s := newSharedPool(t)
	fails := true
	s.rt.FailHealthCheck(func(spec node.ContainerSpec) error {
		if fails && strings.HasPrefix(spec.Name, s.envPrefix(s.web)) {
			return errNotRunning
		}
		return nil
	})
	plan, err := s.c.DrainServer(s.ctx, testSystem, "homelab", apitypes.DrainServerRequest{DryRun: true})
	if err != nil || len(plan.Items) != 3 || len(plan.Problems) != 0 {
		t.Fatalf("plan = %+v, %v", plan, err)
	}
	if _, err := s.c.DrainServer(s.ctx, testSystem, "homelab", apitypes.DrainServerRequest{}); err != nil {
		t.Fatal(err)
	}
	statuses := func(d apitypes.ServerDrain) []apitypes.DrainItemStatus {
		out := make([]apitypes.DrainItemStatus, len(d.Items))
		for i, it := range d.Items {
			out[i] = it.Status
		}
		return slices.Compact(out)
	}
	if d := s.waitDrain("homelab"); d.Status != apitypes.DrainPaused || !slices.Equal(statuses(d), []apitypes.DrainItemStatus{apitypes.DrainFailed}) {
		t.Fatalf("a drain with one that can't move = %+v", d)
	}
	s.ended(apitypes.MoveFailed)
	s.on("homelab")

	// Refused before it starts, they are all to be skipped at once, and
	// the move that failed before doesn't come back.
	s.configure(s.ids["cp"], poolServer{"cp", true, true, 1})
	if _, err := s.c.ResumeServerDrain(s.ctx, testSystem, "homelab", apitypes.ResumeDrainRequest{}); err != nil {
		t.Fatal(err)
	}
	if d := s.waitDrain("homelab"); d.Status != apitypes.DrainPaused || !strings.Contains(d.Error, "less than a fifth of its memory free") || !slices.Equal(statuses(d), []apitypes.DrainItemStatus{apitypes.DrainFailed}) {
		t.Fatalf("a drain without room for them = %+v", d)
	}

	fails = false
	s.configure(s.ids["cp"], poolServer{"cp", true, true, 8})
	if _, err := s.c.ResumeServerDrain(s.ctx, testSystem, "homelab", apitypes.ResumeDrainRequest{}); err != nil {
		t.Fatal(err)
	}
	if d := s.waitDrain("homelab"); d.Status != apitypes.DrainSucceeded || !slices.Equal(statuses(d), []apitypes.DrainItemStatus{apitypes.DrainMoved}) {
		t.Fatalf("the resumed drain = %+v", d)
	}
	s.on(s.ids2name("cp"))
	if err := s.c.RemoveServer(s.ctx, testSystem, "homelab"); err != nil {
		t.Errorf("remove the drained server: %v", err)
	}
}

// Environments that share a database go to one server, which has room for
// all of them.
func TestDrainFindsRoomForAllThatShareADatabase(t *testing.T) {
	t.Parallel()
	s := newSharedPool(t)
	disks := func(totalGiB uint64) {
		s.rt.SetHostStats(node.HostStats{Disks: []node.Disk{{Total: totalGiB << 30, Used: 1 << 30}}})
	}
	// Each of the two databases has 10 GiB.
	s.lab.OnJob(func(spec node.JobSpec) (node.JobResult, error) {
		if spec.Script == moveSizeScript {
			return node.JobResult{Output: fmt.Sprintf("dock-move: kib %d\n", len(spec.Mounts)*10<<20)}, nil
		}
		return node.JobResult{}, fake.ErrDefault
	})
	disks(20)
	plan, err := s.c.DrainServer(s.ctx, testSystem, "homelab", apitypes.DrainServerRequest{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Problems) != 3 || !strings.Contains(plan.Problems[0], "volumes take 20") {
		t.Fatalf("problems on a small disk = %q", plan.Problems)
	}
	disks(40)
	s.configure(s.ids["cp"], poolServer{"cp", true, true, 1})
	plan, err = s.c.DrainServer(s.ctx, testSystem, "homelab", apitypes.DrainServerRequest{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Problems) != 3 || !strings.Contains(plan.Problems[0], "with the 2.0 GB they need") {
		t.Fatalf("problems = %q", plan.Problems)
	}
	plan, err = s.c.DrainServer(s.ctx, testSystem, "homelab", apitypes.DrainServerRequest{DryRun: true, Targets: []apitypes.DrainTarget{{Project: "docs", To: s.ids2name("cp")}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Problems) == 0 || !strings.Contains(plan.Problems[0], "main/staging, shop/staging, docs/staging") {
		t.Fatalf("problems with a server that was picked = %q", plan.Problems)
	}
}

// Environments that share a database go only where the org runs every one
// of them.
func TestSharedDatabaseMovesWhereAllItsProjectsRun(t *testing.T) {
	t.Parallel()
	s := newSharedPool(t)
	cp := s.ids2name("cp")
	s.runsOn("qa", "homelab")
	if _, err := s.c.RenameEnvironment(s.ctx, testSystem, EnvRef{"docs", "staging"}, apitypes.RenameEnvironmentRequest{Name: "qa"}); err != nil {
		t.Fatal(err)
	}
	refused := func(env EnvRef) {
		t.Helper()
		_, err := s.c.MoveEnvironment(s.ctx, testSystem, env, apitypes.MoveEnvironmentRequest{To: cp, Together: true})
		wantCode(t, "moving "+env.Project, err, apitypes.CodeConflict)
		if !strings.Contains(err.Error(), "doesn't run qa on server "+cp) {
			t.Errorf("moving %s: %v", env.Project, err)
		}
	}
	refused(EnvRef{"main", "staging"})
	refused(EnvRef{"docs", "qa"})

	plan := func(problems int, servers ...string) apitypes.ServerDrain {
		t.Helper()
		d, err := s.c.DrainServer(s.ctx, testSystem, "homelab", apitypes.DrainServerRequest{DryRun: true})
		if err != nil || len(d.Items) != 3 || len(d.Problems) != problems {
			t.Fatalf("plan = %+v, %v", d, err)
		}
		for _, it := range d.Items {
			if !slices.Equal(it.Servers, servers) {
				t.Errorf("%s may go to %v, want %v", it.Project, it.Servers, servers)
			}
		}
		return d
	}
	noneForAll := func(where string) {
		t.Helper()
		if d := plan(3); !strings.Contains(d.Problems[0], "main/staging, shop/staging, docs/qa share a database") || !strings.Contains(d.Problems[0], where) {
			t.Errorf("problems = %q, want %s", d.Problems, where)
		}
	}
	noneForAll("staging on any server; qa on homelab)")
	s.runsOn("staging", "homelab", cp)
	noneForAll("staging on " + cp + ", homelab; qa on homelab)")
	s.runsOn("qa", "homelab", cp)
	for _, it := range plan(0, cp).Items {
		if it.To != cp {
			t.Errorf("%s goes to %q, want %s", it.Project, it.To, cp)
		}
	}
}

// A drain leaves what was skipped where it is, also when another
// environment starts to share its database.
func TestDrainLeavesWhatSharesADatabaseWithASkippedOne(t *testing.T) {
	t.Parallel()
	s := newSharedPool(t)
	s.atHomelab("notes")
	s.rt.FailHealthCheck(func(node.ContainerSpec) error { return errNotRunning })
	if _, err := s.c.DrainServer(s.ctx, testSystem, "homelab", apitypes.DrainServerRequest{}); err != nil {
		t.Fatal(err)
	}
	if d := s.waitDrain("homelab"); d.Status != apitypes.DrainPaused {
		t.Fatalf("drain = %+v", d)
	}
	s.rt.FailHealthCheck(nil)
	main, err := s.c.loadService(s.ctx, testSystem.OrgID, s.main)
	if err != nil {
		t.Fatal(err)
	}
	notes, err := s.c.loadEnv(s.ctx, testSystem.OrgID, EnvRef{"notes", "staging"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.store.Tx(s.ctx, func(q *store.Queries) error {
		_, _, err := s.c.shared.Add(s.ctx, q, main.public(), notes.public(), shareddb.Request{Limit: 1})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.c.ResumeServerDrain(s.ctx, testSystem, "homelab", apitypes.ResumeDrainRequest{Skip: true}); err != nil {
		t.Fatal(err)
	}
	d := s.waitDrain("homelab")
	for _, it := range d.Items {
		if it.Status != apitypes.DrainSkipped {
			t.Errorf("%s = %+v, want skipped", it.Project, it)
		}
	}
	if d.Status != apitypes.DrainSucceeded || len(d.Items) != 4 {
		t.Errorf("drain = %+v", d)
	}
	s.on("homelab")
}

// Those that come to a draining server and may run on no other pause the
// drain once, and are skipped at once.
func TestDrainArrivalsThatShareADatabase(t *testing.T) {
	t.Parallel()
	s := newSharedPool(t)
	s.atHomelab("notes")
	for _, env := range stagings {
		s.setServer(env.Project, env.Environment, "cp")
	}
	at, gate := make(chan struct{}), make(chan struct{})
	arrived := sync.OnceFunc(func() { close(gate) })
	t.Cleanup(arrived)
	reached := sync.OnceFunc(func() { close(at) })
	s.c.moves.hook = func(_ int64, step apitypes.MoveStep) {
		if step == apitypes.MovePrepare {
			reached()
			<-gate
		}
	}
	if _, err := s.c.DrainServer(s.ctx, testSystem, "homelab", apitypes.DrainServerRequest{}); err != nil {
		t.Fatal(err)
	}
	<-at
	for _, env := range stagings {
		s.setServer(env.Project, env.Environment, "homelab")
	}
	if _, err := s.c.UpdateServer(s.ctx, testSystem, "homelab", apitypes.UpdateServerRequest{AllOrgs: new(true)}); err != nil {
		t.Fatal(err)
	}
	s.runsOn("staging", "homelab")
	arrived()
	arrivals := func(want apitypes.DrainStatus, items apitypes.DrainItemStatus) {
		t.Helper()
		d := s.waitDrain("homelab")
		if d.Status != want || len(d.Items) != 4 {
			t.Fatalf("drain = %+v", d)
		}
		for _, it := range d.Items[1:] {
			if it.Status != items || it.To != "" {
				t.Errorf("%s = %+v, want %s", it.Project, it, items)
			}
		}
	}
	arrivals(apitypes.DrainPaused, apitypes.DrainFailed)
	for _, skip := range []bool{false, true} {
		if _, err := s.c.ResumeServerDrain(s.ctx, testSystem, "homelab", apitypes.ResumeDrainRequest{Skip: skip}); err != nil {
			t.Fatal(err)
		}
		if skip {
			arrivals(apitypes.DrainSucceeded, apitypes.DrainSkipped)
		} else {
			arrivals(apitypes.DrainPaused, apitypes.DrainFailed)
		}
	}
}

// A project that moves along with a shared database isn't archived
// meanwhile, and neither is the database.
func TestArchiveWaitsForAMoveTogether(t *testing.T) {
	t.Parallel()
	s := newSharedPool(t)
	at, gate := make(chan struct{}), make(chan struct{})
	goOn := sync.OnceFunc(func() { close(gate) })
	t.Cleanup(goOn)
	reached := sync.OnceFunc(func() { close(at); <-gate })
	s.c.moves.hook = func(_ int64, step apitypes.MoveStep) {
		if step == apitypes.MoveSync {
			reached()
		}
	}
	s.moveTogether("cp")
	<-at
	for _, project := range []string{"docs", "shop", "main"} {
		if _, err := s.c.ArchiveProject(s.ctx, testSystem, project); CodeOf(err) != apitypes.CodeConflict || !strings.Contains(err.Error(), "is moving") {
			t.Errorf("archiving %s during the move: %v", project, err)
		}
	}
	goOn()
	s.ended(apitypes.MoveSucceeded)
	s.on(s.ids2name("cp"))
}
