package core

import (
	"context"
	"errors"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/node/remote"
	"github.com/NordTempo/tempoDock/internal/store"
)

// sleepEnv makes shop/staging with a database (a volume) and a web
// service with a domain, both deployed, and returns them.
func (h *harness) sleepEnv() (db, web ServiceRef) {
	h.t.Helper()
	h.service("api", apitypes.CreateServiceRequest{}) // creates shop
	if _, err := h.c.CreateEnvironment(h.ctx, testSystem, "shop", apitypes.CreateEnvironmentRequest{Name: "staging"}); err != nil {
		h.t.Fatal(err)
	}
	staging := EnvRef{"shop", "staging"}
	for _, name := range []string{"db", "web"} {
		if _, err := h.c.CreateService(h.ctx, testSystem, staging, apitypes.CreateServiceRequest{Name: name, Port: 8080}); err != nil {
			h.t.Fatal(err)
		}
	}
	db, web = ServiceRef{"shop", "staging", "db"}, ServiceRef{"shop", "staging", "web"}
	if _, err := h.c.AddVolume(h.ctx, testSystem, db, apitypes.AddVolumeRequest{Name: "data", MountPath: "/data"}); err != nil {
		h.t.Fatal(err)
	}
	if _, err := h.c.GenerateDomain(h.ctx, testSystem, web); err != nil {
		h.t.Fatal(err)
	}
	h.deploy(db, "postgres:17")
	h.deploy(web, "app:1")
	return db, web
}

// state is a service's state as the API shows it.
func (h *harness) state(ref ServiceRef) apitypes.ServiceState {
	h.t.Helper()
	v, err := h.c.GetService(h.ctx, testSystem, ref)
	if err != nil {
		h.t.Fatal(err)
	}
	return v.Status.State
}

// wakeKey is the wake key of web's route, "" when it has none.
func (h *harness) wakeKey(host string) string {
	for _, r := range h.rt.Routes() {
		if slices.Contains(r.Hostnames, host) {
			return r.Wake
		}
	}
	h.t.Fatalf("no route for %s in %+v", host, h.rt.Routes())
	return ""
}

// Sleeping stops an environment's containers without removing them,
// switches its routes to the wake check and leaves its services asleep;
// waking starts the same containers again (no new release) and routes
// them as before.
func TestSleepAndWake(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	db, web := h.sleepEnv()
	host := h.generatedHost(web)
	staging := EnvRef{"shop", "staging"}
	running := h.rt.Running()

	e, err := h.c.SleepEnvironment(h.ctx, testSystem, staging)
	if err != nil {
		t.Fatal(err)
	}
	if e.Sleep == nil || e.Sleep.State != apitypes.SleepAsleep || e.Sleep.SleptBy != testSystem.Name {
		t.Fatalf("sleep = %+v", e.Sleep)
	}
	h.waitRunning()
	for _, ref := range []ServiceRef{db, web} {
		if s := h.state(ref); s != apitypes.ServiceAsleep {
			t.Fatalf("%s is %s, want asleep", ref.Service, s)
		}
		if h.status(ref, 1) != apitypes.ReleaseActive {
			t.Fatalf("%s's release isn't active any more", ref.Service)
		}
	}
	if slices.ContainsFunc(h.rt.Ops(), func(op string) bool { return op == "remove "+h.ctr(web, 1) }) {
		t.Fatal("sleep removed the container")
	}
	if h.wakeKey(host) == "" {
		t.Fatal("asleep route has no wake check")
	}

	if _, err := h.c.WakeEnvironment(h.ctx, testSystem, staging); err != nil {
		t.Fatal(err)
	}
	if got := h.rt.Running(); !slices.Equal(got, running) {
		t.Fatalf("running after wake = %v, want %v", got, running)
	}
	ops := h.rt.Ops()
	if d, w := indexOf(ops, "resume "+h.ctr(db, 1)), indexOf(ops, "resume "+h.ctr(web, 1)); d < 0 || w < 0 || d > w {
		t.Fatalf("the database must wake first: %v", ops)
	}
	if s := h.state(web); s != apitypes.ServiceRunning {
		t.Fatalf("web is %s after wake", s)
	}
	if h.wakeKey(host) != "" {
		t.Fatal("awake route still asks the wake check")
	}
	if r, err := h.c.GetRelease(h.ctx, testSystem, web, 2); err == nil {
		t.Fatalf("waking made release %d", r.Number)
	}
}

// sleepWithoutContainer puts ref's environment to sleep with the container
// of its release 1 removed outside Dock, and returns that container's ID.
func (h *harness) sleepWithoutContainer(ref ServiceRef) (gone string) {
	h.t.Helper()
	gone = h.ctrID(ref, 1)
	if err := h.rt.Stop(h.ctx, gone, time.Second); err != nil {
		h.t.Fatal(err)
	}
	if err := h.rt.Remove(h.ctx, gone, node.RemoveOptions{}); err != nil {
		h.t.Fatal(err)
	}
	if _, err := h.c.SleepEnvironment(h.ctx, testSystem, EnvRef{ref.Project, ref.Environment}); err != nil {
		h.t.Fatal(err)
	}
	return gone
}

// A container that is gone by the time its environment wakes is made again
// from its release.
func TestWakeStartsAGoneContainerAgain(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	_, web := h.sleepEnv()
	staging := EnvRef{"shop", "staging"}
	gone := h.sleepWithoutContainer(web)
	if _, err := h.c.WakeEnvironment(h.ctx, testSystem, staging); err != nil {
		t.Fatal(err)
	}
	if s := h.state(web); s != apitypes.ServiceRunning {
		t.Fatalf("web is %s after wake", s)
	}
	ss, err := h.c.loadService(h.ctx, 1, web)
	if err != nil {
		t.Fatal(err)
	}
	rel, err := h.store.GetActiveRelease(h.ctx, ss.svc.ID)
	if err != nil || rel.Number != 1 || rel.ContainerID == gone {
		t.Fatalf("active release = %d on container %s, %v; want release 1 on a new one", rel.Number, rel.ContainerID, err)
	}
	if ct, err := h.rt.Inspect(h.ctx, rel.ContainerID); err != nil || ct.State != node.StateRunning || ct.HostPort != int(rel.HostPort) {
		t.Fatalf("its container = %+v, %v", ct, err)
	}
}

// A service stopped while a wake is about to make its container again stays
// stopped, without one.
func TestWakeLeavesAServiceStoppedMeanwhile(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	_, web := h.sleepEnv()
	h.sleepWithoutContainer(web)
	ss, err := h.c.loadService(h.ctx, 1, web)
	if err != nil {
		t.Fatal(err)
	}
	waits := h.startWaits()
	release, ok := h.c.volumes.TryHoldStart(ss.svc.ID)
	if !ok {
		t.Fatal("web's start hold is taken")
	}
	woke := make(chan error, 1)
	go func() {
		_, err := h.c.WakeEnvironment(h.ctx, testSystem, EnvRef{"shop", "staging"})
		woke <- err
	}()
	waitedFor(t, waits, ss.svc.ID)
	_, err = h.store.StopService(h.ctx, store.StopServiceParams{StoppedAt: new(now()), StoppedBy: "ada", ID: ss.svc.ID})
	release()
	if err != nil {
		t.Fatal(err)
	}
	if err := <-woke; err != nil {
		t.Fatal(err)
	}
	if ctrs := h.ctrsOf(ss); len(ctrs) != 0 {
		t.Fatalf("the stopped service has containers %+v", ctrs)
	}
}

// A container a wake made but couldn't record is the release's once a
// deploy ends or the daemon starts again, not a second one next to it.
func TestWakeRecoversAnUnrecordedContainer(t *testing.T) {
	t.Parallel()
	for name, recovers := range map[string]func(*harness, svcScope){
		"a restart":           func(h *harness, _ svcScope) { h.restart() },
		"the end of a deploy": func(h *harness, ss svcScope) { h.c.finishInterrupted(h.ctx, ss) },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			_, web := h.sleepEnv()
			h.sleepWithoutContainer(web)
			ss, err := h.c.loadService(h.ctx, 1, web)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := h.store.DB.ExecContext(h.ctx, `CREATE TRIGGER no_container BEFORE UPDATE OF container_id ON releases
				BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END`); err != nil {
				t.Fatal(err)
			}
			if _, err := h.c.WakeEnvironment(h.ctx, testSystem, EnvRef{"shop", "staging"}); err != nil {
				t.Fatal(err)
			}
			// A deploy that ends meanwhile can't record it either.
			h.c.finishInterrupted(h.ctx, ss)
			made := h.ctrsOf(ss)
			if len(made) != 1 {
				t.Fatalf("containers after the wake = %+v, want one", made)
			}
			if _, err := h.store.DB.ExecContext(h.ctx, `DROP TRIGGER no_container`); err != nil {
				t.Fatal(err)
			}
			recovers(h, ss)
			if s := h.state(web); s != apitypes.ServiceRunning {
				t.Fatalf("web is %s", s)
			}
			rel, err := h.store.GetActiveRelease(h.ctx, ss.svc.ID)
			if err != nil || rel.ContainerID != made[0].ID {
				t.Fatalf("release 1 is on container %s, %v; want %s", rel.ContainerID, err, made[0].ID)
			}
			if ctrs := h.ctrsOf(ss); len(ctrs) != 1 {
				t.Fatalf("containers once it recovered = %+v, want one", ctrs)
			}
		})
	}
}

// A deploy of a service that ends while its environment still wakes leaves
// the container the wake couldn't record to be taken over later.
func TestDeployEndingDuringAWakeKeepsAnUnrecordedContainer(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	_, web := h.sleepEnv()
	worker := ServiceRef{"shop", "staging", "worker"}
	if _, err := h.c.CreateService(h.ctx, testSystem, worker.Env(), apitypes.CreateServiceRequest{Name: worker.Service}); err != nil {
		t.Fatal(err)
	}
	h.deploy(worker, "app:1")
	for _, ref := range []ServiceRef{web, worker} {
		id := h.ctrID(ref, 1)
		if err := errors.Join(h.rt.Stop(h.ctx, id, time.Second), h.rt.Remove(h.ctx, id, node.RemoveOptions{})); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.c.SleepEnvironment(h.ctx, testSystem, web.Env()); err != nil {
		t.Fatal(err)
	}
	ss, err := h.c.loadService(h.ctx, 1, web)
	if err != nil {
		t.Fatal(err)
	}
	last, err := h.c.loadService(h.ctx, 1, worker)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.DB.ExecContext(h.ctx, `CREATE TRIGGER no_container BEFORE UPDATE OF container_id ON releases
		BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END`); err != nil {
		t.Fatal(err)
	}
	// The wake waits for worker once web runs.
	waits := h.startWaits()
	release, ok := h.c.volumes.TryHoldStart(last.svc.ID)
	if !ok {
		t.Fatal("worker's start hold is taken")
	}
	woke := make(chan error, 1)
	go func() {
		_, err := h.c.WakeEnvironment(h.ctx, testSystem, web.Env())
		woke <- err
	}()
	waitedFor(t, waits, last.svc.ID)
	h.until("web to be left to start again", func() bool { return h.c.leftToDeploy(h.ctx, ss) })
	h.c.finishInterrupted(h.ctx, ss)
	release()
	if err := <-woke; err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.DB.ExecContext(h.ctx, `DROP TRIGGER no_container`); err != nil {
		t.Fatal(err)
	}
	h.restart()
	if s := h.state(web); s != apitypes.ServiceRunning {
		t.Fatalf("web is %s", s)
	}
}

// ctrsOf is the containers of ss's active release.
func (h *harness) ctrsOf(ss svcScope) []node.Container {
	h.t.Helper()
	rel, err := h.store.GetActiveRelease(h.ctx, ss.svc.ID)
	if err != nil {
		h.t.Fatal(err)
	}
	ctrs, err := h.rt.ServiceContainers(h.ctx, h.c.labels(ss, rel.ID))
	if err != nil {
		h.t.Fatal(err)
	}
	return ctrs
}

// Services that fail their health check as they wake are followed like any
// running ones: a slow one shows as running and turns healthy, and one
// Docker found unhealthy during the wake is alerted on and restarted.
func TestWakeFollowsServicesThatFailTheirCheck(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	db, web := h.sleepEnv()
	// With a volume, web starts next to db instead of after it.
	if _, err := h.c.AddVolume(h.ctx, testSystem, web, apitypes.AddVolumeRequest{Name: "files", MountPath: "/files"}); err != nil {
		t.Fatal(err)
	}
	h.deploy(web, "app:2")
	api := ServiceRef{"shop", "production", "api"}
	h.deploy(api, "app:1")
	id := func(ref ServiceRef) int64 {
		ss, err := h.c.loadService(h.ctx, 1, ref)
		if err != nil {
			t.Fatal(err)
		}
		return ss.svc.ID
	}
	dbID, webID, apiID := id(db), id(web), id(api)
	staging := EnvRef{"shop", "staging"}
	if _, err := h.c.SleepEnvironment(h.ctx, testSystem, staging); err != nil {
		t.Fatal(err)
	}

	h.rt.FailHealthCheck(func(node.ContainerSpec) error { return errors.New("connection refused") })
	release := h.rt.HoldHealthChecks()
	defer release()
	woke := make(chan error, 1)
	go func() {
		_, err := h.c.WakeEnvironment(h.ctx, testSystem, staging)
		woke <- err
	}()
	h.until("db and web to start", func() bool {
		ops := h.rt.Ops()
		return slices.Contains(ops, "resume "+h.ctr(db, 1)) && slices.Contains(ops, "resume "+h.ctr(web, 2))
	})
	h.rt.SetHealth(h.ctrID(db, 1), node.HealthUnhealthy, "connection refused")
	// Events come in order: once api's is in, db's was handled too.
	h.rt.SetHealth(h.ctrID(api, 1), node.HealthHealthy, "")
	h.until("the events during the wake", func() bool { return h.healthOf(apiID).Health == apitypes.HealthHealthy })
	held, apply := h.rt.HoldApplyRoutes(func([]node.Route) bool { return true })
	defer apply()
	release()
	<-held
	if s := h.healthOf(webID); s.State != apitypes.ServiceRunning || s.StartedAt == nil {
		t.Errorf("web before it gets requests = %+v, want running", s)
	}
	apply()
	if err := <-woke; err != nil {
		t.Fatal(err)
	}
	h.rt.SetHealth(h.ctrID(web, 2), node.HealthHealthy, "")
	h.until("web to be healthy", func() bool { return h.healthOf(webID).Health == apitypes.HealthHealthy })

	h.until("db to be restarted", func() bool { return h.restarts(h.ctr(db, 1)) == 1 })
	h.openAlert(healthAlertKey(dbID), true)
}

// inspectRuntime is a runtime whose Inspect a test answers.
type inspectRuntime struct {
	node.Runtime
	inspect func(ctx context.Context, id string) (node.Container, error)
}

func (r inspectRuntime) Inspect(ctx context.Context, id string) (node.Container, error) {
	return r.inspect(ctx, id)
}

// What a wake reads of a container last never hides what is already known:
// a container that can't be read keeps its service's status, an event or a
// stop that comes in meanwhile counts, and only a check that passes since
// resolves its alert.
func TestWokenServiceKeepsWhatIsKnown(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	_, web := h.sleepEnv()
	ss, err := h.c.loadService(h.ctx, 1, web)
	if err != nil {
		t.Fatal(err)
	}
	id, key := h.ctrID(web, 1), healthAlertKey(ss.svc.ID)
	follow := func(inspect func(context.Context, string) (node.Container, error)) apitypes.ServiceStatus {
		h.c.followWoken(h.ctx, inspectRuntime{h.rt, inspect}, ss.env.ID)
		return h.healthOf(ss.svc.ID)
	}

	if s := follow(func(context.Context, string) (node.Container, error) {
		return node.Container{}, context.DeadlineExceeded
	}); s.State != apitypes.ServiceRunning {
		t.Errorf("status after a failed inspect = %+v, want running", s)
	}

	var once sync.Once
	if s := follow(func(ctx context.Context, cid string) (node.Container, error) {
		ct, err := h.rt.Inspect(ctx, cid)
		if cid == id {
			once.Do(func() {
				h.rt.SetHealth(id, node.HealthHealthy, "")
				h.until("the healthy event", func() bool { return h.healthOf(ss.svc.ID).Health == apitypes.HealthHealthy })
			})
		}
		return ct, err
	}); s.Health != apitypes.HealthHealthy {
		t.Errorf("status after an event during the inspect = %+v, want healthy", s)
	}

	stale := sync.OnceFunc(func() {
		h.rt.SetHealth(id, node.HealthUnhealthy, "timed out")
		h.openAlert(key, true)
		h.until("web to be restarted", func() bool { return h.restarts(h.ctr(web, 1)) == 1 })
		h.healthSettled()
	})
	follow(func(ctx context.Context, cid string) (node.Container, error) {
		ct, err := h.rt.Inspect(ctx, cid)
		if cid == id {
			stale()
		}
		return ct, err
	})
	h.openAlert(key, true)

	follow(func(ctx context.Context, cid string) (node.Container, error) {
		ct, err := h.rt.Inspect(ctx, cid)
		ct.Health = node.HealthHealthy
		return ct, err
	})
	h.openAlert(key, false)

	stop := sync.OnceFunc(func() {
		if _, err := h.c.StopService(h.ctx, testSystem, web); err != nil {
			t.Error(err)
		}
	})
	if s := follow(func(ctx context.Context, cid string) (node.Container, error) {
		if cid == id {
			stop()
		}
		return h.rt.Inspect(ctx, cid)
	}); s.State != apitypes.ServiceStopped {
		t.Errorf("status after a stop during the inspect = %+v, want stopped", s)
	}
}

// An environment idle for its setting goes to sleep on the tick, unless
// Caddy still proxies requests to it; one with requests stays awake, and
// production never sleeps.
func TestSleepWhenIdle(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	_, web := h.sleepEnv()
	staging := EnvRef{"shop", "staging"}
	if _, err := h.c.SetEnvironmentSleep(h.ctx, testSystem, EnvRef{"shop", "production"}, apitypes.SetSleepRequest{AfterMinutes: 30}); CodeOf(err) != apitypes.CodeValidation {
		t.Fatalf("production sleeps: %v", err)
	}
	if _, err := h.c.SetEnvironmentSleep(h.ctx, testSystem, staging, apitypes.SetSleepRequest{AfterMinutes: 2}); CodeOf(err) != apitypes.CodeValidation {
		t.Fatalf("2 minutes: %v", err)
	}
	if _, err := h.c.SetEnvironmentSleep(h.ctx, testSystem, staging, apitypes.SetSleepRequest{AfterMinutes: 30}); err != nil {
		t.Fatal(err)
	}
	es, err := h.c.loadEnv(h.ctx, 1, staging)
	if err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(31 * time.Minute)

	// Requests this minute: its idle time starts over.
	ss, err := h.c.serviceFor(h.ctx, testSystem, web, apitypes.ScopeRead, "testing")
	if err != nil {
		t.Fatal(err)
	}
	h.c.sleepTick(later, map[int64]*serviceTraffic{ss.svc.ID: {host: store.ListTrafficHostsRow{EnvironmentID: ss.env.ID}}})
	h.c.sleepTick(later.Add(time.Minute), nil)
	if h.c.isAsleep(es.env.ID) {
		t.Fatal("asleep a minute after a request")
	}

	// A websocket keeps it awake past the timeout.
	h.rt.SetOpenRequests(1)
	h.c.sleepIdle(h.ctx, es.env.ID)
	if h.c.isAsleep(es.env.ID) {
		t.Fatal("asleep with a request open")
	}
	h.rt.SetOpenRequests(0)
	h.c.sleepTick(time.Now().Add(62*time.Minute), nil)
	eventually(t, "staging to sleep", func() bool { return h.state(web) == apitypes.ServiceAsleep })
	env, err := h.c.store.GetEnvironment(h.ctx, es.env.ID)
	if err != nil || env.AsleepAt == nil || env.SleptBy != "" {
		t.Fatalf("environment after an idle sleep: %+v, %v", env, err)
	}
}

// A request to an asleep environment wakes it, through the control
// plane's Waker, and goes on once it is awake.
func TestWakeForRequest(t *testing.T) {
	h := newHarness(t)
	_, web := h.sleepEnv()
	host := h.generatedHost(web)
	staging := EnvRef{"shop", "staging"}
	if _, err := h.c.SetEnvironmentSleep(h.ctx, testSystem, staging, apitypes.SetSleepRequest{AfterMinutes: 30}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.SleepEnvironment(h.ctx, testSystem, staging); err != nil {
		t.Fatal(err)
	}
	key := h.wakeKey(host)
	w := h.c.RequestWaker()
	if !w.Asleep(key) || w.Asleep("999") {
		t.Fatalf("asleep: %v for %s, %v for 999", w.Asleep(key), key, w.Asleep("999"))
	}
	if err := w.Wake(h.ctx, key, "GET /orders/:id"); err != nil {
		t.Fatal(err)
	}
	if s, k := h.state(web), h.wakeKey(host); s != apitypes.ServiceRunning || k != "" {
		t.Fatalf("after the request: web %s, wake key %q", s, k)
	}
	v, err := h.c.GetEnvironment(h.ctx, testSystem, staging)
	if err != nil || v.Sleep == nil || v.Sleep.WokeBy != "GET /orders/:id" {
		t.Fatalf("woke by = %+v, %v", v.Sleep, err)
	}

	// Requests held while a wake is in flight wait for it, a goroutine
	// each no longer: a slow wake met a page's reloads by the thousand.
	if _, err := h.c.SleepEnvironment(h.ctx, testSystem, staging); err != nil {
		t.Fatal(err)
	}
	id, _ := strconv.ParseInt(key, 10, 64)
	op := h.c.beginOp(id, h.c.localID, true)
	before := runtime.NumGoroutine()
	for range 200 {
		ctx, cancel := context.WithTimeout(h.ctx, time.Millisecond)
		if err := w.Wake(ctx, key, "GET /"); err == nil {
			t.Fatal("woke while the wake is in flight")
		}
		cancel()
	}
	if n := runtime.NumGoroutine() - before; n > 20 {
		t.Errorf("%d goroutines left by 200 held requests", n)
	}
	h.c.endOp(id, op, true, nil)
}

// The die of a container's sleep, handled only once it woke, says nothing
// about the run it woke to: its service neither shows as crashed nor
// counts a restart.
func TestLateDieAfterWake(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	_, web := h.sleepEnv()
	staging := EnvRef{"shop", "staging"}
	if _, err := h.c.SleepEnvironment(h.ctx, testSystem, staging); err != nil {
		t.Fatal(err)
	}
	slept := time.Now()
	if _, err := h.c.WakeEnvironment(h.ctx, testSystem, staging); err != nil {
		t.Fatal(err)
	}
	ct, err := h.rt.Inspect(h.ctx, h.containerID(web, 1))
	if err != nil {
		t.Fatal(err)
	}
	h.rt.Emit(node.ContainerEvent{ContainerID: ct.ID, Action: "die", Time: slept})
	h.rt.Emit(node.ContainerEvent{ContainerID: ct.ID, Action: "start", Time: ct.StartedAt})
	h.rt.Emit(node.ContainerEvent{ContainerID: ct.ID, Action: "health_status", Health: node.HealthHealthy})
	var got apitypes.ServiceStatus
	eventually(t, "the events after the late die", func() bool {
		v, err := h.c.GetService(h.ctx, testSystem, web)
		if err != nil {
			t.Fatal(err)
		}
		got = v.Status
		return got.Health == apitypes.HealthHealthy
	})
	if got.State != apitypes.ServiceRunning || got.RestartCount != 0 {
		t.Fatalf("web is %s with %d restarts after its wake", got.State, got.RestartCount)
	}
}

// A crash counts after a server's clock was set back, though its event is
// then older than the run's start.
func TestCrashAfterTheClockIsSetBack(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	h.deploy(web, "app:1")
	ss, err := h.c.loadService(h.ctx, 1, web)
	if err != nil {
		t.Fatal(err)
	}
	h.c.changeStatus(ss, func(s *apitypes.ServiceStatus) { s.StartedAt = new(time.Now().Add(time.Hour)) })
	h.rt.Emit(node.ContainerEvent{ContainerID: h.containerID(web, 1), Action: "die", ExitCode: 7})
	eventually(t, "the crash", func() bool { return h.state(web) == apitypes.ServiceCrashed })
}

// Sleeping takes the environment from its users: deploy scope, refused to
// readers. Waking is read scope. Production never sleeps.
func TestSleepPermissions(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.sleepEnv()
	staging := EnvRef{"shop", "staging"}
	reader := Actor{Kind: "token", OrgID: 1, Name: "ro", TokenID: 1, Scope: apitypes.ScopeRead}
	if _, err := h.c.SleepEnvironment(h.ctx, reader, staging); CodeOf(err) != apitypes.CodeForbidden {
		t.Fatalf("read token sleeps: %v", err)
	}
	if _, err := h.c.SleepEnvironment(h.ctx, testSystem, EnvRef{"shop", "production"}); CodeOf(err) != apitypes.CodeValidation {
		t.Fatalf("production sleeps: %v", err)
	}
	if _, err := h.c.SleepEnvironment(h.ctx, testSystem, staging); err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.WakeEnvironment(h.ctx, reader, staging); err != nil {
		t.Fatalf("read token wakes: %v", err)
	}
}

// A deploy to an asleep environment wakes it first; a scheduled job is
// skipped while it sleeps.
func TestDeployWakes(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	db, web := h.sleepEnv()
	if _, err := h.c.SleepEnvironment(h.ctx, testSystem, EnvRef{"shop", "staging"}); err != nil {
		t.Fatal(err)
	}
	if r := h.deploy(web, "app:2"); r.Status != apitypes.ReleaseActive {
		t.Fatalf("deploy into an asleep environment: %s", r.Status)
	}
	if s := h.state(db); s != apitypes.ServiceRunning {
		t.Fatalf("db is %s after a deploy of web", s)
	}
}

// A daemon that crashed with an asleep environment's containers running
// again (a host reboot, a crash mid-wake) stops them on start: asleep_at
// is the target.
func TestSleepSettlesAfterCrash(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	_, web := h.sleepEnv()
	if _, err := h.c.SleepEnvironment(h.ctx, testSystem, EnvRef{"shop", "staging"}); err != nil {
		t.Fatal(err)
	}
	ctr := h.ctrID(web, 1)
	if err := h.rt.Resume(h.ctx, ctr); err != nil {
		t.Fatal(err)
	}
	h.crash()
	if ct, err := h.rt.Inspect(h.ctx, ctr); err != nil || ct.State == node.StateRunning {
		t.Fatalf("web after restart: %+v, %v", ct, err)
	}
	if s := h.state(web); s != apitypes.ServiceAsleep {
		t.Fatalf("web is %s after restart", s)
	}
}

// An environment on another server sleeps too, through the node link:
// its routes there carry the wake check, and the node's wake request (an
// ActionWake event) wakes it. A node too old for it refuses.
func TestSleepOnAnotherServer(t *testing.T) {
	t.Parallel()
	p := newPool(t, poolServer{"cp", true, false, 8}, poolServer{"homelab", false, true, 16})
	p.project("shop")
	p.mustEnv("shop", "staging", apitypes.KindNonProduction, "homelab")
	staging := EnvRef{"shop", "staging"}
	if _, err := p.c.CreateService(p.ctx, testSystem, staging, apitypes.CreateServiceRequest{Name: "web", Port: 8080}); err != nil {
		t.Fatal(err)
	}
	web := ServiceRef{"shop", "staging", "web"}
	if _, err := p.c.UpdateServer(p.ctx, testSystem, "homelab", apitypes.UpdateServerRequest{BaseDomain: new("lab.example.dev")}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.c.GenerateDomain(p.ctx, testSystem, web); err != nil {
		t.Fatal(err)
	}
	p.deploy(web, "app:1")
	lab := p.ids["homelab"]
	rt := p.rts[lab]
	wakeKey := func() string {
		for _, r := range rt.Routes() {
			if r.Wake != "" {
				return r.Wake
			}
		}
		return ""
	}

	e, err := p.c.SleepEnvironment(p.ctx, testSystem, staging)
	if err != nil || e.Sleep == nil || e.Sleep.State != apitypes.SleepAsleep {
		t.Fatalf("sleep on homelab: %+v, %v", e.Sleep, err)
	}
	if len(rt.Running()) != 0 || wakeKey() == "" {
		t.Fatalf("asleep on homelab: running %v, wake key %q", rt.Running(), wakeKey())
	}

	// The node's wake check asks over the link.
	rt.Emit(node.ContainerEvent{Action: node.ActionWake, Labels: node.Labels{Environment: wakeKey()}, Request: "GET /orders/:id"})
	eventually(t, "staging to wake from the node's request", func() bool { return p.state(web) == apitypes.ServiceRunning })
	eventually(t, "homelab's routes to drop the wake check", func() bool { return wakeKey() == "" })

	// An older node gets no sleeping environments.
	p.nodes.add(lab, rt, remote.Hello{Protocol: remote.SleepProtocol - 1, Ingress: remote.IngressDirect})
	if _, err := p.c.SleepEnvironment(p.ctx, testSystem, staging); CodeOf(err) != apitypes.CodeValidation {
		t.Fatalf("sleep on an older node: %v", err)
	}
	if v, err := p.c.GetEnvironment(p.ctx, testSystem, staging); err != nil || v.Sleep != nil && v.Sleep.Blocked == "" {
		t.Fatalf("an older node's environment: %+v, %v", v.Sleep, err)
	}
}

// Moving an asleep environment wakes it first, and sleep follows it to
// its new server: there it sleeps again and its wake check knows it.
func TestSleepFollowsMove(t *testing.T) {
	t.Parallel()
	p, _, _, web, _ := movePool(t)
	staging := EnvRef{"shop", "staging"}
	if _, err := p.c.SetEnvironmentSleep(p.ctx, testSystem, staging, apitypes.SetSleepRequest{AfterMinutes: 30}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.c.SleepEnvironment(p.ctx, testSystem, staging); err != nil {
		t.Fatal(err)
	}
	if _, err := p.c.MoveEnvironment(p.ctx, testSystem, staging, apitypes.MoveEnvironmentRequest{To: p.ids2name("cp")}); err != nil {
		t.Fatal(err)
	}
	if m := p.waitMove(staging); m.Status != apitypes.MoveSucceeded {
		t.Fatalf("move = %+v", m)
	}
	if e, err := p.c.GetEnvironment(p.ctx, testSystem, staging); err != nil || e.Sleep == nil || e.Sleep.State == apitypes.SleepAsleep || p.state(web) != apitypes.ServiceRunning {
		t.Fatalf("after the move: %+v %v, web %s", e.Sleep, err, p.state(web))
	}
	if _, err := p.c.SleepEnvironment(p.ctx, testSystem, staging); err != nil {
		t.Fatal(err)
	}
	es, err := p.c.loadEnv(p.ctx, 1, staging)
	if err != nil {
		t.Fatal(err)
	}
	if !p.c.RequestWaker().Asleep(strconv.FormatInt(es.env.ID, 10)) {
		t.Error("the control plane's wake check doesn't know the moved environment sleeps")
	}
}
