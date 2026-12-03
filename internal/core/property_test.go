package core

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/node/fake"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Property tests: random sequences of operations on a few services
// (deploys, cancels, rollbacks, stops, snapshots, in-place restores,
// environment moves, server drains, daemon restarts and the fake
// runtime's failures), with invariants the code promises checked after
// every step and whenever everything settled. Example tests cover the
// paths someone thought of; these look for the interleavings nobody did.
//
// They run only when asked, so `make test` and the race shards don't get
// longer: `make test-property` (CI's property job, a few seconds) and the
// nightly's long run set DOCK_PROPERTY_RUNS.
//
//	DOCK_PROPERTY_RUNS=50 go test ./internal/core -run Property     # 50 sequences each
//	DOCK_PROPERTY_SEED=123 go test ./internal/core -run Property -v # replay one
//	DOCK_PROPERTY_OPS=80                                            # steps per sequence
//
// A failure prints its seed and every step with its outcome. A seed
// replays the same steps; goroutines may interleave differently, so turn a
// failure into a plain test of the steps that matter.

// propertySeeds is the sequences to run: the one in DOCK_PROPERTY_SEED,
// or DOCK_PROPERTY_RUNS seeds from a random start. Neither set: none.
func propertySeeds(t *testing.T) []uint64 {
	t.Helper()
	if s := os.Getenv("DOCK_PROPERTY_SEED"); s != "" {
		seed, err := strconv.ParseUint(s, 10, 64)
		if err != nil {
			t.Fatalf("DOCK_PROPERTY_SEED=%q: %v", s, err)
		}
		return []uint64{seed}
	}
	runs, _ := strconv.Atoi(os.Getenv("DOCK_PROPERTY_RUNS"))
	if runs <= 0 {
		t.Skip("property tests run with DOCK_PROPERTY_RUNS or DOCK_PROPERTY_SEED set (make test-property)")
	}
	start := rand.Uint64() >> 1
	seeds := make([]uint64, runs)
	for i := range seeds {
		seeds[i] = start + uint64(i)
	}
	return seeds
}

// propertySteps is how many steps a sequence takes (DOCK_PROPERTY_OPS).
func propertySteps() int {
	if n, err := strconv.Atoi(os.Getenv("DOCK_PROPERTY_OPS")); err == nil && n > 0 {
		return n
	}
	return 40
}

// TestPropertyDeploysRestoresAndRestarts drives random sequences through
// the deploy state machine, stops, snapshots and in-place restores of two
// services on one server, with daemon restarts in between.
func TestPropertyDeploysRestoresAndRestarts(t *testing.T) {
	runProperty(t, func(t *testing.T, seed uint64) *world {
		h := newHarness(t)
		w := newWorld(h, seed, map[int64]*fake.Runtime{h.c.localID: h.rt})
		web := h.service("web", apitypes.CreateServiceRequest{Port: 8080})
		if _, err := h.c.AddDomain(h.ctx, testSystem, web, apitypes.AddDomainRequest{Hostname: "shop.example.com"}); err != nil {
			t.Fatal(err)
		}
		db := h.service("db", apitypes.CreateServiceRequest{Port: 5432})
		if _, err := h.c.AddVolume(h.ctx, testSystem, db, apitypes.AddVolumeRequest{Name: "data", MountPath: "/data"}); err != nil {
			t.Fatal(err)
		}
		w.setServices(web, db)
		w.ops = w.serviceOps(2)
		return w
	})
}

// TestPropertyMovesAndDrains drives random sequences of environment
// moves and server drains between two servers through the same steps,
// with the database's data checked after each settles.
func TestPropertyMovesAndDrains(t *testing.T) {
	runProperty(t, func(t *testing.T, seed uint64) *world {
		p, _, db, web, data := movePool(t)
		rts := maps.Clone(p.rts)
		rts[p.c.localID] = p.rt
		w := newWorld(p.harness, seed, rts)
		w.pool, w.data = p, data
		w.setServices(web, db)
		w.ops = append(w.serviceOps(1),
			op{4, (*world).moveStep},
			op{2, (*world).drainStep},
			op{1, (*world).cancelDrainStep},
			op{1, (*world).resumeDrainStep},
			op{1, (*world).placeAgainStep},
			op{1, (*world).failMovesStep},
		)
		return w
	})
}

// sequenceLimit bounds one sequence, which takes seconds: one that takes
// longer is stuck (a claim or hold never released, a wait that never
// ends), and stuck stops the run with its seed and steps.
const sequenceLimit = 2 * time.Minute

// runProperty runs each seed's sequence in a world newWorld makes.
func runProperty(t *testing.T, newWorld func(t *testing.T, seed uint64) *world) {
	steps := propertySteps()
	for _, seed := range propertySeeds(t) {
		t.Run("seed="+strconv.FormatUint(seed, 10), func(t *testing.T) {
			w := newWorld(t, seed)
			stuck := time.AfterFunc(sequenceLimit, w.stuck)
			defer stuck.Stop()
			for range steps {
				w.step()
			}
			w.step((*world).settleStep)
		})
	}
}

// world is one sequence's daemon, servers and services, what the test
// drove into the fake runtimes, and the steps taken so far.
type world struct {
	*harness
	// pool is the move test's servers; nil in the one-server test.
	pool *pool
	// rts are every server's runtimes, by server ID.
	rts  map[int64]*fake.Runtime
	seed uint64
	rng  *rand.Rand
	ops  []op
	// steps are the steps taken, under stepsMu (stuck reads them).
	stepsMu sync.Mutex
	steps   []string
	// taken counts the steps taken, for the background's timeline.
	taken atomic.Int64
	web   ServiceRef // stateless, with a domain
	db    ServiceRef // stateful: a volume
	// data is what db's volume holds (the move test); a move or drain
	// must never lose it.
	data  []byte
	image int // images deployed so far, for fresh tags

	// healthHeld release the held health checks; nil when they pass.
	healthHeld []func()
	// failHealth fails every health check: a move's start on its
	// target too, so it rolls back.
	failHealth atomic.Bool
	// pullsFail is set while pulls fail: a move's pre-flight pulls the
	// tool image it measures the volumes with.
	pullsFail bool
	// jobs holds jobs (snapshot copies, restores, a move's copies) while
	// set: they stay half done until released or the daemon stops.
	jobsMu sync.Mutex
	jobs   chan struct{}

	// downAfterRestore is the active release, per service, of a service
	// whose in-place restore a daemon restart interrupted: it is left
	// stopped on purpose ("restore in place again"), until a newer
	// release of it goes live.
	downAfterRestore map[string]int64

	// dbRunning is db's running containers on each server, and overlap
	// the first time two ran at once on one server, which must never
	// happen: they would write the same volume. (On two servers they
	// may: a rolled back move starts the source again before it removes
	// the target's container, which has a copy of its own.)
	overlapMu sync.Mutex
	dbRunning map[int64][]string
	overlap   string
	dbID      atomic.Int64
	// timeline is when db's containers started and stopped, on which
	// server; a failure prints its end.
	timeline []string
}

// note adds to the timeline (overlapMu held).
func (w *world) noteLocked(format string, args ...any) {
	w.timeline = append(w.timeline, fmt.Sprintf("step %d: ", w.taken.Load()+1)+fmt.Sprintf(format, args...))
}

// setServices sets the services the steps act on.
func (w *world) setServices(web, db ServiceRef) {
	w.t.Helper()
	w.web, w.db = web, db
	ss, err := w.c.serviceFor(w.ctx, testSystem, db, apitypes.ScopeRead, "testing")
	if err != nil {
		w.t.Fatal(err)
	}
	w.dbID.Store(ss.svc.ID)
}

// newWorld sets up rts for a sequence: health checks of images tagged
// :bad fail, jobs answer as their scripts would, and db's containers are
// watched.
func newWorld(h *harness, seed uint64, rts map[int64]*fake.Runtime) *world {
	t := h.t
	w := &world{harness: h, rts: rts, seed: seed, rng: rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15)),
		downAfterRestore: map[string]int64{}, dbRunning: map[int64][]string{}}
	t.Cleanup(func() {
		// A replay (one seed, -v) shows its steps when it passes too.
		if t.Failed() || (testing.Verbose() && os.Getenv("DOCK_PROPERTY_SEED") != "") {
			t.Logf("seed %d; replay with DOCK_PROPERTY_SEED=%d go test ./internal/core -run '%s' -v\nsteps:\n  %s",
				seed, seed, strings.Split(t.Name(), "/")[0], strings.Join(w.steps, "\n  "))
			w.overlapMu.Lock()
			t.Logf("db's containers:\n  %s", strings.Join(w.timeline[max(0, len(w.timeline)-60):], "\n  "))
			w.overlapMu.Unlock()
			w.logEvents()
		}
	})
	// Released before the daemon closes (cleanups run last first), so a
	// held job or check never holds up Close.
	t.Cleanup(w.releaseHolds)
	for id, rt := range rts {
		rt.FailHealthCheck(func(s node.ContainerSpec) error {
			if strings.Contains(s.Image, ":bad") || w.failHealth.Load() {
				return errors.New("GET /: 500")
			}
			return nil
		})
		rt.OnJobContext(w.job)
		rt.WatchRunning(func(running []node.Container) { w.watchDB(id, running) })
	}
	return w
}

// stuck stops a sequence that ran past sequenceLimit: a t.Fatal can't
// end it from another goroutine, so it prints the seed, the steps taken
// and every goroutine's stack (what is waiting on what), and panics.
func (w *world) stuck() {
	w.stepsMu.Lock()
	steps := slices.Clone(w.steps)
	w.stepsMu.Unlock()
	fmt.Fprintf(os.Stderr, "%s is stuck in step %d after %s; replay with DOCK_PROPERTY_SEED=%d\nsteps:\n  %s\n",
		w.t.Name(), len(steps)+1, sequenceLimit, w.seed, strings.Join(steps, "\n  "))
	debug.SetTraceback("all")
	panic(w.t.Name() + " is stuck")
}

// logEvents logs the events of the services' newest releases and each
// server's last container operations, for a failure.
func (w *world) logEvents() {
	for _, id := range slices.Sorted(maps.Keys(w.rts)) {
		ops := w.rts[id].Ops()
		w.t.Logf("server %d's last operations: %s", id, strings.Join(ops[max(0, len(ops)-30):], " | "))
	}
	for _, ref := range []ServiceRef{w.web, w.db} {
		for i, r := range w.releases(ref) {
			if i >= 3 && r.Status != apitypes.ReleaseActive {
				continue
			}
			rel, err := w.c.GetRelease(w.ctx, testSystem, ref, r.Number)
			if err != nil {
				continue
			}
			var lines []string
			for _, e := range rel.Events {
				lines = append(lines, e.Message)
			}
			w.t.Logf("%s release %d (%s): %s", ref.Service, r.Number, rel.Status, strings.Join(lines, " | "))
		}
	}
}

// job answers a job as its script would, once the held jobs go on.
func (w *world) job(ctx context.Context, spec node.JobSpec) (node.JobResult, error) {
	w.jobsMu.Lock()
	gate := w.jobs
	w.jobsMu.Unlock()
	// Not a move's measuring: its pre-flight runs it in the call that
	// starts the move or drain, the test's own.
	if gate != nil && spec.Script != moveSizeScript {
		select {
		case <-gate:
		case <-ctx.Done():
			return node.JobResult{}, ctx.Err()
		}
	}
	switch spec.Script {
	case snapshotScript:
		return node.JobResult{Output: "dock-snapshot: size 2048\n"}, nil
	case snapshotRestoreScript, snapshotDeleteScript:
		return node.JobResult{}, nil
	case moveSizeScript:
		return node.JobResult{Output: "dock-move: kib 4\n"}, nil
	}
	return node.JobResult{}, fake.ErrDefault
}

// watchDB records db's running containers on server id (WatchRunning).
func (w *world) watchDB(id int64, running []node.Container) {
	w.overlapMu.Lock()
	defer w.overlapMu.Unlock()
	db := strconv.FormatInt(w.dbID.Load(), 10)
	var names []string
	for _, c := range running {
		if c.Labels.Service == db && c.Labels.Release != "" {
			names = append(names, c.Name)
		}
	}
	if !slices.Equal(w.dbRunning[id], names) {
		w.noteLocked("db runs %v on server %d", names, id)
	}
	w.dbRunning[id] = names
	if len(names) > 1 && w.overlap == "" {
		w.overlap = fmt.Sprintf("%v ran at once on server %d (during step %d)", names, id, w.taken.Load()+1)
	}
}

// op is one kind of step, with how often it is picked: it acts and says
// what happened.
type op struct {
	weight int
	run    func(w *world) string
}

// serviceOps are the steps on the services themselves; restartWeight
// says how often the daemon restarts.
func (w *world) serviceOps(restartWeight int) []op {
	svc := func(w *world) ServiceRef {
		if w.rng.IntN(2) == 0 {
			return w.web
		}
		return w.db
	}
	return []op{
		{6, func(w *world) string { return w.deployStep(svc(w), false) }},
		{2, func(w *world) string { return w.deployStep(svc(w), true) }},
		{2, func(w *world) string { return w.rollbackStep(svc(w)) }},
		{2, func(w *world) string { return w.restartStep(svc(w)) }},
		{3, func(w *world) string { return w.cancelStep(svc(w)) }},
		{1, func(w *world) string { return w.stopStep(svc(w)) }},
		{1, func(w *world) string { return w.startStep(svc(w)) }},
		{2, (*world).snapshotStep},
		{2, (*world).restoreStep},
		{2, (*world).holdHealthStep},
		{1, (*world).holdJobsStep},
		{1, (*world).failPullsStep},
		{restartWeight, (*world).daemonRestartStep},
		{1, (*world).settleStep},
	}
}

// step runs one step, a random one unless given, records it and checks
// what must hold at any moment.
func (w *world) step(fixed ...func(*world) string) {
	w.t.Helper()
	var run func(*world) string
	if len(fixed) > 0 {
		run = fixed[0]
	} else {
		total := 0
		for _, o := range w.ops {
			total += o.weight
		}
		n := w.rng.IntN(total)
		for _, o := range w.ops {
			if n -= o.weight; n < 0 {
				run = o.run
				break
			}
		}
	}
	did := run(w)
	w.stepsMu.Lock()
	w.steps = append(w.steps, did)
	w.stepsMu.Unlock()
	w.taken.Add(1)
	w.checkAlways()
}

// outcome says how a call ended, failing the test unless the error is
// one of allowed: the refusals a busy or not-yet-deployed service gives.
func (w *world) outcome(what string, err error, allowed ...apitypes.ErrorCode) string {
	w.t.Helper()
	if err == nil {
		return what + ": ok"
	}
	if !slices.Contains(allowed, CodeOf(err)) {
		w.stepsMu.Lock()
		w.steps = append(w.steps, what+": "+err.Error())
		w.stepsMu.Unlock()
		w.t.Fatalf("%s: unexpected error (%s): %v", what, CodeOf(err), err)
	}
	return fmt.Sprintf("%s: refused (%s)", what, CodeOf(err))
}

// busyCodes are the refusals of a service that something else works on.
var busyCodes = []apitypes.ErrorCode{apitypes.CodeDeployInProgress, apitypes.CodeConflict}

func (w *world) deployStep(ref ServiceRef, bad bool) string {
	w.image++
	image := fmt.Sprintf("app:%d", w.image)
	if bad {
		image = fmt.Sprintf("app:bad%d", w.image)
	}
	rel, err := w.c.DeployImage(w.ctx, testSystem, ref, apitypes.DeployImageRequest{Image: image})
	return w.outcome(fmt.Sprintf("deploy %s %s -> release %d", ref.Service, image, rel.Number), err, busyCodes...)
}

func (w *world) rollbackStep(ref ServiceRef) string {
	latest := w.latest(ref)
	if latest == 0 {
		return "rollback " + ref.Service + ": nothing deployed"
	}
	to := 1 + w.rng.Int64N(latest)
	rel, err := w.c.Rollback(w.ctx, testSystem, ref, to)
	return w.outcome(fmt.Sprintf("rollback %s to %d -> release %d", ref.Service, to, rel.Number), err,
		append(busyCodes, apitypes.CodeValidation)...)
}

func (w *world) restartStep(ref ServiceRef) string {
	rel, err := w.c.Restart(w.ctx, testSystem, ref)
	return w.outcome(fmt.Sprintf("restart %s -> release %d", ref.Service, rel.Number), err, append(busyCodes, apitypes.CodeValidation)...)
}

// cancelStep cancels ref's deploy, which ends canceled (or finished
// first) by the time CancelRelease returns.
func (w *world) cancelStep(ref ServiceRef) string {
	ctx, cancel := context.WithTimeout(w.ctx, 5*time.Second)
	defer cancel()
	rel, err := w.c.CancelRelease(ctx, testSystem, ref, 0)
	if err == nil && !rel.Status.Done() {
		w.t.Fatalf("cancel %s: release %d is %s once CancelRelease returned", ref.Service, rel.Number, rel.Status)
	}
	return w.outcome(fmt.Sprintf("cancel %s -> release %d %s", ref.Service, rel.Number, rel.Status), err, apitypes.CodeConflict)
}

func (w *world) stopStep(ref ServiceRef) string {
	_, err := w.c.StopService(w.ctx, testSystem, ref)
	return w.outcome("stop "+ref.Service, err, append(busyCodes, apitypes.CodeValidation)...)
}

func (w *world) startStep(ref ServiceRef) string {
	rel, err := w.c.StartService(w.ctx, testSystem, ref)
	return w.outcome(fmt.Sprintf("start %s -> release %d", ref.Service, rel.Number), err, append(busyCodes, apitypes.CodeValidation)...)
}

func (w *world) snapshotStep() string {
	s, err := w.c.CreateSnapshot(w.ctx, testSystem, w.db, apitypes.CreateSnapshotRequest{})
	return w.outcome(fmt.Sprintf("snapshot db -> %d", s.ID), err, apitypes.CodeConflict, apitypes.CodeValidation)
}

// restoreStep restores db's newest ready snapshot in place.
func (w *world) restoreStep() string {
	list, err := w.c.ServiceSnapshots(w.ctx, testSystem, w.db)
	if err != nil {
		w.t.Fatal(err)
	}
	i := slices.IndexFunc(list.Snapshots, func(s apitypes.Snapshot) bool { return s.Status == apitypes.SnapshotReady })
	if i < 0 {
		return "restore db: no ready snapshot"
	}
	id := list.Snapshots[i].ID
	res, err := w.c.RestoreSnapshot(w.ctx, testSystem, w.db, id, apitypes.RestoreSnapshotRequest{InPlace: true})
	return w.outcome(fmt.Sprintf("restore db snapshot %d in place -> restore %d", id, res.Restore.ID), err,
		append(busyCodes, apitypes.CodeValidation)...)
}

func (w *world) holdHealthStep() string {
	if w.healthHeld != nil {
		for _, release := range w.healthHeld {
			release()
		}
		w.healthHeld = nil
		return "health checks pass again"
	}
	for _, rt := range w.rts {
		w.healthHeld = append(w.healthHeld, rt.HoldHealthChecks())
	}
	return "health checks held"
}

func (w *world) holdJobsStep() string {
	w.jobsMu.Lock()
	defer w.jobsMu.Unlock()
	if w.jobs != nil {
		close(w.jobs)
		w.jobs = nil
		return "jobs run again"
	}
	w.jobs = make(chan struct{})
	return "jobs held"
}

func (w *world) failPullsStep() string {
	var err error
	if w.rng.IntN(2) == 0 {
		err = errors.New("registry unreachable")
	}
	for _, rt := range w.rts {
		rt.FailPull(err)
	}
	w.pullsFail = err != nil
	if err != nil {
		return "pulls fail"
	}
	return "pulls work"
}

func (w *world) failMovesStep() string {
	if w.failHealth.CompareAndSwap(false, true) {
		return "every health check fails"
	}
	w.failHealth.Store(false)
	return "health checks pass on their own terms"
}

// releaseHolds lets every held check and job go on and every failure the
// test set end.
func (w *world) releaseHolds() {
	for _, release := range w.healthHeld {
		release()
	}
	w.healthHeld = nil
	w.jobsMu.Lock()
	if w.jobs != nil {
		close(w.jobs)
		w.jobs = nil
	}
	w.jobsMu.Unlock()
	w.failHealth.Store(false)
	for _, rt := range w.rts {
		rt.FailPull(nil)
	}
	w.pullsFail = false
}

// daemonRestartStep stops the daemon wherever its work is and starts a
// new one. Recovery must leave no release in flight.
func (w *world) daemonRestartStep() string {
	list, err := w.c.ServiceSnapshots(w.ctx, testSystem, w.db)
	if err != nil {
		w.t.Fatal(err)
	}
	if slices.ContainsFunc(list.Restores, func(r apitypes.SnapshotRestore) bool { return r.Status == apitypes.BackupRunning }) {
		w.downAfterRestore[w.db.Service] = w.activeNumber(w.db)
	}
	w.restart()
	inflight, err := w.store.ListInFlightReleases(w.ctx)
	if err != nil {
		w.t.Fatal(err)
	}
	if len(inflight) > 0 {
		w.t.Fatalf("after recovery, release %d of service %d is still %s", inflight[0].Number, inflight[0].ServiceID, inflight[0].Status)
	}
	return "daemon restarted"
}

// moveStep moves the services' environment to the other server.
func (w *world) moveStep() string {
	to := w.serverName(w.otherServer())
	_, err := w.c.MoveEnvironment(w.ctx, testSystem, w.web.Env(), apitypes.MoveEnvironmentRequest{To: to})
	return w.outcome("move to "+to, err, w.preflightCodes()...)
}

// drainStep drains the server the environment is on.
func (w *world) drainStep() string {
	name := w.serverName(w.envServer())
	_, err := w.c.DrainServer(w.ctx, testSystem, name, apitypes.DrainServerRequest{})
	return w.outcome("drain "+name, err, w.preflightCodes()...)
}

// preflightCodes are the refusals of a move's or drain's pre-flight.
func (w *world) preflightCodes() []apitypes.ErrorCode {
	codes := append(slices.Clone(busyCodes), apitypes.CodeValidation)
	if w.pullsFail {
		codes = append(codes, apitypes.CodeInternal) // its tool image
	}
	return codes
}

func (w *world) cancelDrainStep() string {
	name := w.serverName(w.randomServer())
	_, err := w.c.CancelServerDrain(w.ctx, testSystem, name)
	return w.outcome("cancel the drain of "+name, err, apitypes.CodeConflict, apitypes.CodeValidation, apitypes.CodeNotFound)
}

func (w *world) resumeDrainStep() string {
	name := w.serverName(w.randomServer())
	skip := w.rng.IntN(2) == 0
	_, err := w.c.ResumeServerDrain(w.ctx, testSystem, name, apitypes.ResumeDrainRequest{Skip: skip})
	return w.outcome(fmt.Sprintf("resume the drain of %s (skip %v)", name, skip), err, apitypes.CodeConflict, apitypes.CodeValidation, apitypes.CodeNotFound)
}

// placeAgainStep lets a drained server take environments again.
func (w *world) placeAgainStep() string {
	name := w.serverName(w.randomServer())
	off := false
	_, err := w.c.UpdateServer(w.ctx, testSystem, name, apitypes.UpdateServerRequest{DisabledForPlacement: &off})
	return w.outcome(name+" takes placements again", err, apitypes.CodeConflict)
}

// settleStep lets everything held go on, waits until nothing runs, and
// checks what must hold then (unsettled).
func (w *world) settleStep() string {
	w.releaseHolds()
	w.settle()
	// A remote server's reconnect procedure runs in the background, with
	// nothing to wait on: what it puts right gets a few seconds.
	var problem string
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if problem = w.unsettled(); problem == "" {
			return "settled"
		}
		if time.Now().After(deadline) {
			w.t.Fatal(problem)
		}
	}
}

// envServer is the server the services' environment is on.
func (w *world) envServer() int64 {
	w.t.Helper()
	ss, err := w.c.serviceFor(w.ctx, testSystem, w.web, apitypes.ScopeRead, "testing")
	if err != nil {
		w.t.Fatal(err)
	}
	return ss.env.ServerID
}

// otherServer is a server the environment isn't on.
func (w *world) otherServer() int64 {
	cur := w.envServer()
	for _, id := range slices.Sorted(maps.Keys(w.rts)) {
		if id != cur {
			return id
		}
	}
	return cur
}

func (w *world) randomServer() int64 {
	ids := slices.Sorted(maps.Keys(w.rts))
	return ids[w.rng.IntN(len(ids))]
}

func (w *world) serverName(id int64) string {
	w.t.Helper()
	srv, err := w.store.GetServer(w.ctx, id)
	if err != nil {
		w.t.Fatal(err)
	}
	return srv.Name
}

// latest is ref's newest release number, 0 without any.
func (w *world) latest(ref ServiceRef) int64 {
	rels := w.releases(ref)
	if len(rels) == 0 {
		return 0
	}
	return rels[0].Number
}

// releases lists ref's releases, newest first.
func (w *world) releases(ref ServiceRef) []apitypes.Release {
	w.t.Helper()
	rels, err := w.c.ListReleases(w.ctx, testSystem, ref, 1000)
	if err != nil {
		w.t.Fatal(err)
	}
	return rels
}

// activeNumber is ref's active release, 0 without one.
func (w *world) activeNumber(ref ServiceRef) int64 {
	for _, r := range w.releases(ref) {
		if r.Status == apitypes.ReleaseActive {
			return r.Number
		}
	}
	return 0
}

// checkAlways checks what holds at any moment: at most one release of a
// service in flight and one active, and never two containers of the
// stateful service running at once.
func (w *world) checkAlways() {
	w.t.Helper()
	for _, ref := range []ServiceRef{w.web, w.db} {
		var active, inflight []int64
		for _, r := range w.releases(ref) {
			switch {
			case r.Status == apitypes.ReleaseActive:
				active = append(active, r.Number)
			case !r.Status.Done():
				inflight = append(inflight, r.Number)
			}
		}
		if len(active) > 1 || len(inflight) > 1 {
			w.t.Fatalf("%s: releases %v active and %v in flight at once", ref.Service, active, inflight)
		}
	}
	w.overlapMu.Lock()
	defer w.overlapMu.Unlock()
	if w.overlap != "" {
		w.t.Fatalf("two containers of the stateful service: %s", w.overlap)
	}
}

// settle waits until nothing runs: no deploy, move or drain, no claim on
// a service, no snapshot or restore.
func (w *world) settle() {
	w.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for why := w.busy(); why != ""; why = w.busy() {
		if time.Now().After(deadline) {
			w.t.Fatalf("never settled: %s", why)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// busy says what still runs, "" when nothing does.
func (w *world) busy() string {
	if rels, err := w.store.ListInFlightReleases(w.ctx); err != nil || len(rels) > 0 {
		return fmt.Sprintf("releases in flight: %v %v", rels, err)
	}
	w.c.deploys.mu.Lock()
	deploys := len(w.c.deploys.runs)
	w.c.deploys.mu.Unlock()
	if deploys > 0 {
		return fmt.Sprintf("%d deploys running", deploys)
	}
	w.c.backups.mu.Lock()
	claims := len(w.c.backups.running)
	w.c.backups.mu.Unlock()
	if claims > 0 {
		return fmt.Sprintf("%d services claimed", claims)
	}
	w.c.volumes.mu.Lock()
	restoring, runs := len(w.c.volumes.restoring), len(w.c.volumes.running)
	w.c.volumes.mu.Unlock()
	if restoring+runs > 0 {
		return fmt.Sprintf("volumes locked: %d restoring, %d runs", restoring, runs)
	}
	list, err := w.c.ServiceSnapshots(w.ctx, testSystem, w.db)
	if err != nil {
		return err.Error()
	}
	for _, s := range list.Snapshots {
		if s.Status == apitypes.SnapshotRunning {
			return fmt.Sprintf("snapshot %d running", s.ID)
		}
	}
	for _, r := range list.Restores {
		if r.Status == apitypes.BackupRunning {
			return fmt.Sprintf("restore %d running", r.ID)
		}
	}
	if w.pool != nil {
		m, err := w.c.EnvironmentMoveStatus(w.ctx, testSystem, w.web.Env())
		if err != nil && CodeOf(err) != apitypes.CodeNotFound { // never moved
			return err.Error()
		}
		if m.Status == apitypes.MoveRunning || m.Status == apitypes.MoveRollingBack {
			return fmt.Sprintf("move %d %s at %s", m.ID, m.Status, m.Step)
		}
		for id := range w.rts {
			d, err := w.c.ServerDrainStatus(w.ctx, testSystem, w.serverName(id))
			if err != nil {
				return err.Error()
			}
			if d.Status == apitypes.DrainRunning {
				return fmt.Sprintf("drain %d of server %d running", d.ID, id)
			}
		}
	}
	// A removal during start-up never sees its destroy event (the
	// daemon subscribes after recovery), so only the removals of
	// containers that still exist count.
	w.c.statusMu.Lock()
	removing := slices.Collect(maps.Keys(w.c.removing))
	w.c.statusMu.Unlock()
	for _, id := range removing {
		for _, rt := range w.rts {
			if _, err := rt.Inspect(w.ctx, id); err == nil {
				return "the removal of container " + id + " never ended"
			}
		}
	}
	return ""
}

// unsettled says what doesn't hold once nothing runs, "" when all does:
// every release finished, a failed one says why, the active release is
// the newest that went live, and exactly its container runs, on the
// environment's server, and gets the traffic, unless the service is
// stopped. No release holds a port it doesn't use, and the database's
// data is where the environment is.
func (w *world) unsettled() string {
	w.t.Helper()
	server := w.envServer()
	for _, ref := range []ServiceRef{w.web, w.db} {
		active, problem := w.history(ref)
		if problem != "" {
			return problem
		}
		ss, err := w.c.serviceFor(w.ctx, testSystem, ref, apitypes.ScopeRead, "testing")
		if err != nil {
			w.t.Fatal(err)
		}
		if problem := w.leakedPort(ss); problem != "" {
			return problem
		}
		prefix := strings.TrimSuffix(containerName(ss, 0), "0")
		var want []string
		if active != nil && ss.svc.StoppedAt == nil {
			want = []string{containerName(ss, active.Number)}
		}
		for id, rt := range w.rts {
			var mine []string
			for _, name := range rt.Running() {
				if strings.HasPrefix(name, prefix) {
					mine = append(mine, name)
				}
			}
			want := want
			if id != server {
				want = nil
			} else if n, ok := w.downAfterRestore[ref.Service]; ok {
				if active != nil && active.Number != n {
					delete(w.downAfterRestore, ref.Service)
				} else if len(mine) == 0 {
					want = nil // left stopped by the interrupted restore, as it says
				}
			}
			if !slices.Equal(mine, want) {
				return fmt.Sprintf("%s: running %v on server %d, want %v (active %d, stopped %v, environment on server %d)",
					ref.Service, mine, id, want, activeNum(active), ss.svc.StoppedAt != nil, server)
			}
		}
		if ref == w.web && len(want) == 1 {
			row, err := w.store.GetActiveRelease(w.ctx, ss.svc.ID)
			if err != nil {
				w.t.Fatal(err)
			}
			upstream := "127.0.0.1:" + strconv.FormatInt(row.HostPort, 10)
			routes := w.rts[server].Routes()
			// Not Route.Hold: a move's switch renders the target's routes
			// while the hold lasts, and they keep it until the next apply.
			if !slices.ContainsFunc(routes, func(r node.Route) bool {
				return slices.Contains(r.Hostnames, "shop.example.com") && r.Upstream == upstream
			}) {
				return fmt.Sprintf("web: shop.example.com doesn't go to release %d at %s on server %d: %+v",
					active.Number, upstream, server, routes)
			}
		}
		if ref == w.db && w.data != nil {
			vol := volumeName(ss, "data")
			if got := w.rts[server].VolumeData(vol); !bytes.Equal(got, w.data) {
				return fmt.Sprintf("db's data on server %d = %q, want %q", server, got, w.data)
			}
		}
	}
	return ""
}

// history checks ref's releases once nothing runs and returns its active
// one (nil without one), or what is wrong with them.
func (w *world) history(ref ServiceRef) (*apitypes.Release, string) {
	w.t.Helper()
	rels := w.releases(ref)
	var active *apitypes.Release
	for i, r := range rels {
		switch {
		case !r.Status.Done():
			return nil, fmt.Sprintf("%s: release %d is %s with nothing running", ref.Service, r.Number, r.Status)
		case (r.Status == apitypes.ReleaseFailed || r.Status == apitypes.ReleaseCanceled) && (r.Error == "" || r.ErrorCode == ""):
			return nil, fmt.Sprintf("%s: release %d is %s without a reason: %+v", ref.Service, r.Number, r.Status, r)
		case r.Status == apitypes.ReleaseCanceled && r.ErrorCode != apitypes.CodeDeployCanceled:
			return nil, fmt.Sprintf("%s: release %d is canceled with code %s", ref.Service, r.Number, r.ErrorCode)
		case r.Status == apitypes.ReleaseActive:
			active = &rels[i]
		}
	}
	for _, r := range rels {
		switch {
		case active == nil && r.Status == apitypes.ReleaseSuperseded:
			return nil, fmt.Sprintf("%s: release %d is superseded, but none is active", ref.Service, r.Number)
		case active != nil && r.Number > active.Number && r.Status == apitypes.ReleaseSuperseded:
			return nil, fmt.Sprintf("%s: release %d is superseded, newer than active release %d", ref.Service, r.Number, active.Number)
		}
	}
	return active, ""
}

// leakedPort says which release holds a host port without a container
// to use it: neither the active one nor one whose container still exists
// (a removal that failed). No deploy gets that port again.
func (w *world) leakedPort(ss svcScope) string {
	w.t.Helper()
	rels, err := w.store.ListReleases(w.ctx, store.ListReleasesParams{ServiceID: ss.svc.ID, Limit: 1000})
	if err != nil {
		w.t.Fatal(err)
	}
	for _, r := range rels {
		if r.HostPort == 0 || r.Status == string(apitypes.ReleaseActive) {
			continue
		}
		if ids, err := w.rts[ss.env.ServerID].ReleaseContainers(w.ctx, w.c.labels(ss, r.ID)); err != nil || len(ids) == 0 {
			return fmt.Sprintf("%s: release %d is %s without a container but holds host port %d", ss.svc.Name, r.Number, r.Status, r.HostPort)
		}
	}
	return ""
}

func activeNum(r *apitypes.Release) int64 {
	if r == nil {
		return 0
	}
	return r.Number
}
