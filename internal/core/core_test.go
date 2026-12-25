package core

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/config"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/node/fake"
	"github.com/NordTempo/tempoDock/internal/secrets"
	"github.com/NordTempo/tempoDock/internal/store"
	"github.com/NordTempo/tempoDock/internal/store/storetest"
)

// testSystem is the system actor in the test org, which newHarness creates
// first (ID 1), so tests can address projects by name.
var testSystem = System.InOrg(1)

// Waits whose length isn't what a test checks are a few milliseconds in
// tests: a drain's batch, a watched site's next load, a move's hold
// letting requests finish, a server drain trying a busy environment
// again.
func init() {
	drainBatchWait = 5 * time.Millisecond
	liveRefreshEvery = 5 * time.Millisecond
	moveDrain = 5 * time.Millisecond
	moveRemovalWait = 500 * time.Millisecond
	drainBusyWait = 20 * time.Millisecond
}

type harness struct {
	t     *testing.T
	ctx   context.Context
	c     *Core
	rt    *fake.Runtime
	store *store.Store
	opts  Options
	// nodes, when set, are plugged in with SetNodes on every start.
	nodes Nodes
	// dns answers custom domain verification's TXT lookups (ADR 0042).
	dns *fakeDNS
	// ca issues base domains' wildcard certificates (ADR 0090): no test
	// ever reaches a real CA.
	ca *fakeCA
}

// openTestStore opens a database with the test org (ID 1) in it.
func openTestStore(t testing.TB, path string) *store.Store {
	t.Helper()
	return storetest.Open(t, path)
}

// define adds environments to the test org, on any server.
func (h *harness) define(names ...string) {
	h.t.Helper()
	define(h.t, h.c, names...)
}

// define gives the test's organization environments, on any server.
func define(tb testing.TB, c *Core, names ...string) {
	tb.Helper()
	for _, name := range names {
		if _, err := c.SetOrgEnvironment(tb.Context(), testSystem, name, apitypes.SetOrgEnvironmentRequest{AnyServer: true}); err != nil {
			tb.Fatal(err)
		}
	}
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	ctx := context.Background()
	// Cleanups run last first, so this one runs after t.TempDir's
	// RemoveAll: when that failed with "directory not empty" (seen in
	// CI's integration job only, never locally), it names what something
	// wrote there after Close.
	var dir string
	t.Cleanup(func() {
		_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err == nil && p != dir {
				t.Logf("left in the test's directory after Close: %s", p)
			}
			return nil
		})
	})
	dir = t.TempDir()
	st := openTestStore(t, filepath.Join(dir, "dock.db"))
	box, err := secrets.New(bytes.Repeat([]byte{7}, secrets.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.DataDir = dir
	cfg.BaseDomain = "apps.test"
	cfg.PublicIP = "203.0.113.10"
	// Alerts resolve the moment their condition clears, which is what
	// most tests are about; the settling tests turn it on (ADR 0097).
	cfg.Alerts.SettleMinutes = 0
	// The analytics store's binary: a development build has no release
	// to download it from.
	cfg.Analytics.StoreBinary = filepath.Join(dir, "dock-analytics")
	if err := os.WriteFile(cfg.Analytics.StoreBinary, []byte("store"), 0o755); err != nil {
		t.Fatal(err)
	}
	h := &harness{t: t, ctx: ctx, rt: fake.New(), store: st, dns: &fakeDNS{}, ca: newFakeCA(t)}
	// The registries tests pull from are public: servers may pull only
	// from registries that resolve to public addresses (checkRegistry).
	for _, registry := range []string{"ghcr.io", "quay.io", "registry.example.com"} {
		h.dns.setIP(registry, "203.0.113.20")
	}
	h.opts = Options{Config: cfg, Store: st, Secrets: box, Runtime: h.rt, Logger: slog.New(slog.DiscardHandler), CutoverDrain: time.Nanosecond, PasswordCost: bcrypt.MinCost, LookupTXT: h.dns.lookupTXT, LookupIP: h.dns.lookupIP,
		ObtainCertificate: h.ca.obtain, WaitTXT: h.ca.waitTXT}
	h.c = h.start()
	t.Cleanup(func() {
		h.c.Close()
		_ = st.Close()
	})
	return h
}

// start starts a daemon that ticks its statistics once, at its start. Later
// ticks are the test's own (statsTick, outgoingTick, trafficTick): the
// daemon's would race them for the state they share.
func (h *harness) start() *Core {
	h.t.Helper()
	c, err := New(h.ctx, h.opts)
	if err != nil {
		h.t.Fatal(err)
	}
	c.stats.untilNext = func(time.Time) time.Duration { return math.MaxInt64 }
	if h.nodes != nil {
		c.SetNodes(h.nodes)
	}
	if err := c.Start(h.ctx); err != nil {
		h.t.Fatal(err)
	}
	return c
}

// reconfigure restarts h's daemon with change made to its config. A test
// that writes h.c.cfg instead races the daemon's background work, which
// reads it.
func (h *harness) reconfigure(change func(*config.Config)) {
	h.t.Helper()
	change(&h.opts.Config)
	h.restart()
}

// restart stops the daemon gracefully and starts a new one on the same
// database and runtime.
func (h *harness) restart() {
	h.t.Helper()
	h.c.Close()
	h.c = h.start()
}

// crash starts a new daemon without stopping the current one, like a
// process that died mid-work: the old one's goroutines are abandoned (and
// closed at cleanup).
func (h *harness) crash() {
	h.t.Helper()
	h.t.Cleanup(h.c.Close)
	h.c = h.start()
}

// service creates project shop (with its production environment) if
// needed, and a service in it.
func (h *harness) service(name string, req apitypes.CreateServiceRequest) ServiceRef {
	h.t.Helper()
	if _, err := h.c.GetProject(h.ctx, testSystem, "shop"); err != nil {
		if _, err := h.c.CreateProject(h.ctx, testSystem, apitypes.CreateProjectRequest{Name: "shop"}); err != nil {
			h.t.Fatal(err)
		}
	}
	req.Name = name
	if _, err := h.c.CreateService(h.ctx, testSystem, EnvRef{"shop", "production"}, req); err != nil {
		h.t.Fatal(err)
	}
	return ServiceRef{"shop", "production", name}
}

func (h *harness) deploy(ref ServiceRef, image string) apitypes.Release {
	h.t.Helper()
	rel, err := h.c.DeployImage(h.ctx, testSystem, ref, apitypes.DeployImageRequest{Image: image})
	if err != nil {
		h.t.Fatal(err)
	}
	return h.wait(ref, rel.Number)
}

// wait waits until a release finishes deploying and returns it.
func (h *harness) wait(ref ServiceRef, number int64) apitypes.Release {
	h.t.Helper()
	return h.waitRelease(ref, number, "finished", func(s apitypes.ReleaseStatus) bool { return s.Done() })
}

// waitStatus waits until a release has status want.
func (h *harness) waitStatus(ref ServiceRef, number int64, want apitypes.ReleaseStatus) {
	h.t.Helper()
	h.waitRelease(ref, number, string(want), func(s apitypes.ReleaseStatus) bool { return s == want })
}

// waitRelease waits until a release's status satisfies ok and returns the
// release, failing the test after waitLimit. It doesn't poll: every
// release status change is followed by an event for its service on the
// bus, so it reads the release again after each of those. Subscribing
// before the first read means no change can fall in between.
func (h *harness) waitRelease(ref ServiceRef, number int64, want string, ok func(apitypes.ReleaseStatus) bool) apitypes.Release {
	h.t.Helper()
	sub := h.c.bus.subscribe(func(e busEvent) bool {
		return e.ev.Project == ref.Project && e.ev.Environment == ref.Environment && e.ev.Service == ref.Service
	})
	defer sub.close()
	timeout := time.NewTimer(waitLimit)
	defer timeout.Stop()
	for {
		rel, err := h.c.GetRelease(h.ctx, testSystem, ref, number)
		if err != nil {
			h.t.Fatal(err)
		}
		if ok(rel.Status) {
			return rel
		}
		select {
		case <-sub.ch:
		case <-timeout.C:
			h.t.Fatalf("release %d is %s, want %s", number, rel.Status, want)
		}
	}
}

func (h *harness) status(ref ServiceRef, number int64) apitypes.ReleaseStatus {
	h.t.Helper()
	rel, err := h.c.GetRelease(h.ctx, testSystem, ref, number)
	if err != nil {
		h.t.Fatal(err)
	}
	return rel.Status
}

// ctr is the container name of a service's release.
func (h *harness) ctr(ref ServiceRef, number int64) string {
	h.t.Helper()
	ss, err := h.c.serviceFor(h.ctx, testSystem, ref, apitypes.ScopeRead, "testing")
	if err != nil {
		h.t.Fatal(err)
	}
	return ss.public().Container(number)
}

func indexOf(ops []string, op string) int { return slices.Index(ops, op) }

// waitRunning waits for the set of running containers to settle on want;
// old containers are stopped after a release goes live.
func (h *harness) waitRunning(want ...string) {
	h.t.Helper()
	deadline := time.Now().Add(waitLimit)
	for !slices.Equal(h.rt.Running(), want) {
		if time.Now().After(deadline) {
			h.t.Fatalf("running = %v, want %v", h.rt.Running(), want)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func TestDeployActivatesAndSwitchesRoutes(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{Port: 3000})
	if _, err := h.c.AddDomain(h.ctx, testSystem, web, apitypes.AddDomainRequest{Hostname: "Shop.Example.com"}); err != nil {
		t.Fatal(err)
	}

	r1 := h.deploy(web, "nginx:1")
	if r1.Status != apitypes.ReleaseActive {
		t.Fatalf("release 1: %s (%s)", r1.Status, r1.Error)
	}
	routes := h.rt.Routes()
	if len(routes) != 1 || routes[0].Hostnames[0] != "shop.example.com" || routes[0].Upstream != "127.0.0.1:20000" {
		t.Fatalf("routes after release 1: %+v", routes)
	}

	r2 := h.deploy(web, "nginx:2")
	if r2.Status != apitypes.ReleaseActive || h.status(web, 1) != apitypes.ReleaseSuperseded {
		t.Fatalf("release 2 %s, release 1 %s", r2.Status, h.status(web, 1))
	}
	if routes := h.rt.Routes(); routes[0].Upstream != "127.0.0.1:20001" {
		t.Fatalf("routes after release 2: %+v", routes)
	}
	h.waitRunning(h.ctr(web, 2))
	// Zero downtime: the new container starts and gets traffic before the
	// old one stops.
	ops := h.rt.Ops()
	start, routed, stop := indexOf(ops, "start "+h.ctr(web, 2)), indexOf(ops, "routes shop.example.com->127.0.0.1:20001"), indexOf(ops, "stop "+h.ctr(web, 1))
	if start < 0 || start > routed || routed > stop {
		t.Fatalf("want start < routes < stop, ops = %v", ops)
	}
	spec, _ := h.rt.Spec(h.ctr(web, 2))
	if spec.Env["PORT"] != "3000" || spec.Env["DOCK_PUBLIC_DOMAIN"] != "shop.example.com" || spec.HostPort != 20001 {
		t.Fatalf("spec = %+v", spec)
	}
}

func TestFailedHealthCheckKeepsOldReleaseServing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{Port: 3000, HealthCheckPath: "/healthz"})
	h.deploy(web, "app:good")
	before := h.rt.Routes()

	h.rt.FailHealthCheck(func(s node.ContainerSpec) error {
		if s.Image == "app:bad" || strings.HasSuffix(s.Name, "_r2") {
			return errors.New("GET /healthz: 500")
		}
		return nil
	})
	r2 := h.deploy(web, "app:bad")
	if r2.Status != apitypes.ReleaseFailed || r2.ErrorCode != apitypes.CodeHealthCheckFailed {
		t.Fatalf("release 2: %s %s %q", r2.Status, r2.ErrorCode, r2.Error)
	}
	if !strings.Contains(r2.Error, "/healthz") {
		t.Fatalf("error should name the check: %q", r2.Error)
	}
	if h.status(web, 1) != apitypes.ReleaseActive {
		t.Fatal("release 1 should still be active")
	}
	if got := h.rt.Running(); !slices.Equal(got, []string{h.ctr(web, 1)}) {
		t.Fatalf("running = %v", got)
	}
	if !reflect.DeepEqual(h.rt.Routes(), before) {
		t.Fatalf("routes changed: %+v", h.rt.Routes())
	}
}

func TestCrashRecoveryFailsInFlightReleases(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	h.deploy(web, "app:1")

	release := h.rt.HoldHealthChecks()
	defer release()
	rel, err := h.c.DeployImage(h.ctx, testSystem, web, apitypes.DeployImageRequest{Image: "app:2"})
	if err != nil {
		t.Fatal(err)
	}
	h.waitStatus(web, rel.Number, apitypes.ReleaseHealthChecking)

	// Simulate a crash: the old process vanishes without cleaning up. Its
	// deploy goroutine stays blocked (and is abandoned) while a new process
	// starts on the same database and runtime.
	crashed := h.c
	h.c = h.start()
	defer func() { h.c = crashed }() // Cleanup closes the original

	r2, err := h.c.GetRelease(h.ctx, testSystem, web, rel.Number)
	if err != nil {
		t.Fatal(err)
	}
	if r2.Status != apitypes.ReleaseFailed || r2.Error != "daemon restarted during deploy" {
		t.Fatalf("release 2: %s %q", r2.Status, r2.Error)
	}
	if h.status(web, 1) != apitypes.ReleaseActive {
		t.Fatal("release 1 should still be active")
	}
	if got := h.rt.Running(); !slices.Equal(got, []string{h.ctr(web, 1)}) {
		t.Fatalf("running = %v", got)
	}
	h.c.Close()
}

func TestRollbackReusesImageAndConfig(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	if _, err := h.c.SetVariables(h.ctx, testSystem, web.Env(), apitypes.SetVariablesRequest{Service: "web", Set: map[string]string{"MODE": "one"}}); err != nil {
		t.Fatal(err)
	}
	h.deploy(web, "app:1")
	if _, err := h.c.SetVariables(h.ctx, testSystem, web.Env(), apitypes.SetVariablesRequest{Service: "web", Set: map[string]string{"MODE": "two"}}); err != nil {
		t.Fatal(err)
	}
	h.deploy(web, "app:2")

	rel, err := h.c.Rollback(h.ctx, testSystem, web, 1)
	if err != nil {
		t.Fatal(err)
	}
	r3 := h.wait(web, rel.Number)
	if r3.Status != apitypes.ReleaseActive || r3.Source != apitypes.SourceRollback || r3.FromRelease != 1 || r3.ImageRef != "app:1" {
		t.Fatalf("rollback release: %+v", r3)
	}
	spec, _ := h.rt.Spec(h.ctr(web, 3))
	if spec.Env["MODE"] != "one" {
		t.Fatalf("rollback should use release 1's config, MODE = %q", spec.Env["MODE"])
	}
	if _, err := h.c.Rollback(h.ctx, testSystem, web, 9); CodeOf(err) != apitypes.CodeNotFound {
		t.Fatalf("rollback to missing release: %v", err)
	}
}

func TestStatefulServiceIsRecreated(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	db := h.service("db", apitypes.CreateServiceRequest{Port: 5432})
	if _, err := h.c.AddVolume(h.ctx, testSystem, db, apitypes.AddVolumeRequest{Name: "data", MountPath: "/var/lib/postgresql/data"}); err != nil {
		t.Fatal(err)
	}
	h.deploy(db, "postgres:17") // applies the staged volume
	r2 := h.deploy(db, "postgres:17.1")
	if r2.Status != apitypes.ReleaseActive || len(r2.Config.Mounts) != 1 {
		t.Fatalf("release 2: %+v", r2)
	}
	ops := h.rt.Ops()
	if stop, start := indexOf(ops, "stop "+h.ctr(db, 1)), indexOf(ops, "start "+h.ctr(db, 2)); stop < 0 || stop > start {
		t.Fatalf("stateful deploy must stop the old container first, ops = %v", ops)
	}

	// A failed stateful deploy brings the previous release back.
	h.rt.FailHealthCheck(func(node.ContainerSpec) error { return errors.New("not ready") })
	r3 := h.deploy(db, "postgres:broken")
	h.rt.FailHealthCheck(nil)
	if r3.Status != apitypes.ReleaseFailed || h.status(db, 2) != apitypes.ReleaseActive {
		t.Fatalf("release 3 %s, release 2 %s", r3.Status, h.status(db, 2))
	}
	if got := h.rt.Running(); !slices.Equal(got, []string{h.ctr(db, 2)}) {
		t.Fatalf("running = %v", got)
	}
}

// settleEvents waits until the runtime events of every container the daemon
// removed (up to their destroy event) have been handled. In a synctest
// bubble, synctest.Wait does the same without polling.
func (h *harness) settleEvents() {
	h.t.Helper()
	eventually(h.t, "the removed containers' events to be handled", func() bool {
		h.c.statusMu.Lock()
		defer h.c.statusMu.Unlock()
		return len(h.c.removing) == 0
	})
}

// drift lists drift entries: the org's (in a project) and the platform's.
func (h *harness) drift() []apitypes.AuditEvent {
	h.t.Helper()
	var all []apitypes.AuditEvent
	for _, platform := range []bool{false, true} {
		evs, err := h.c.ListAudit(h.ctx, testSystem, AuditFilter{Action: "reconcile.drift", Platform: platform})
		if err != nil {
			h.t.Fatal(err)
		}
		all = append(all, evs...)
	}
	return all
}

// The die and destroy events of containers the daemon stops itself (the
// active one in a stateful recreate, an archived service's) are neither a
// crash nor drift. It runs in a synctest bubble: synctest.Wait returns once
// every daemon goroutine is idle, so all runtime events have been handled
// when the status and the drift log are checked.
func TestOwnRemovalsAreNotDrift(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t)
		db := h.service("db", apitypes.CreateServiceRequest{Port: 5432})
		if _, err := h.c.AddVolume(h.ctx, testSystem, db, apitypes.AddVolumeRequest{Name: "data", MountPath: "/data"}); err != nil {
			t.Fatal(err)
		}
		h.deploy(db, "postgres:17")
		h.deploy(db, "postgres:17.1")
		synctest.Wait()
		if svc, _ := h.c.GetService(h.ctx, testSystem, db); svc.Status.State != apitypes.ServiceRunning {
			t.Fatalf("status after recreate = %+v", svc.Status)
		}
		if _, err := h.c.ArchiveService(h.ctx, testSystem, db); err != nil {
			t.Fatal(err)
		}
		h.waitRunning()
		synctest.Wait()
		if svc, _ := h.c.GetService(h.ctx, testSystem, db); svc.Status.State != apitypes.ServiceNone {
			t.Fatalf("status after archive = %+v", svc.Status)
		}
		if d := h.drift(); len(d) > 0 {
			t.Fatalf("drift reported: %+v", d)
		}
	})
}

// Containers labelled for another control plane on the same Docker host
// are never removed or reported as drift, even with the same IDs in their
// labels. This control plane's containers from before the label (all
// other labels matching) are still its own.
func TestOtherControlPlanesAreIgnored(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	r1 := h.deploy(web, "app:1")
	r2 := h.deploy(web, "app:2")
	if spec, _ := h.rt.Spec(h.ctr(web, 2)); spec.Labels.ControlPlane == "" || spec.Labels.ControlPlane != h.c.install {
		t.Fatalf("container labels = %+v, install ID %q", spec.Labels, h.c.install)
	}
	ss, err := h.c.loadService(h.ctx, 1, web)
	if err != nil {
		t.Fatal(err)
	}
	theirs := func(releaseID int64) node.Labels {
		l := h.c.labels(ss, releaseID)
		l.ControlPlane = "other"
		return l
	}
	legacy := h.c.labels(ss, r1.ID)
	legacy.ControlPlane = ""
	for _, ct := range []node.Container{
		{ID: "legacy", Name: "legacy", Labels: legacy},
		{ID: "theirs-1", Name: "theirs-1", Labels: theirs(r1.ID)},
		{ID: "theirs-2", Name: "theirs-2", Labels: theirs(r2.ID)},
		{ID: "theirs-x", Name: "theirs-x", Labels: node.Labels{ControlPlane: "other", Project: "9", Environment: "9", Service: "9", Release: "999"}},
	} {
		ct.State = node.StateRunning
		h.rt.AddContainer(ct)
	}
	h.restart() // removes leftovers of retired releases, reports drift
	h.deploy(web, "app:3")
	want := []string{h.ctr(web, 3), "theirs-1", "theirs-2", "theirs-x"}
	slices.Sort(want)
	h.waitRunning(want...)
	if d := h.drift(); len(d) > 0 {
		t.Fatalf("drift reported: %+v", d)
	}
}

// Archiving answers without waiting for the container to stop: routes go
// first, the container is stopped in the background, and its port is only
// freed once it is gone.
func TestArchiveStopsInBackground(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	if _, err := h.c.AddDomain(h.ctx, testSystem, web, apitypes.AddDomainRequest{Hostname: "web.example.com"}); err != nil {
		t.Fatal(err)
	}
	h.deploy(web, "app:1")
	release := h.rt.HoldStops()
	defer release()

	svc, err := h.c.ArchiveService(h.ctx, testSystem, web)
	if err != nil {
		t.Fatal(err)
	}
	if svc.ArchivedAt == nil || svc.Status.State != apitypes.ServiceNone || svc.ActiveRelease != nil {
		t.Fatalf("archived service = %+v", svc)
	}
	if routes := h.rt.Routes(); len(routes) != 0 {
		t.Fatalf("routes = %+v", routes)
	}
	if got := h.rt.Running(); !slices.Equal(got, []string{h.ctr(web, 1)}) {
		t.Fatalf("running = %v; the stop should still be in progress", got)
	}
	ss, _ := h.c.loadService(h.ctx, 1, web)
	if ports, _ := h.c.store.ListUsedHostPorts(h.ctx, ss.env.ServerID); len(ports) != 1 {
		t.Fatalf("port freed while the container still runs: %v", ports)
	}

	release()
	h.waitRunning()
	// The port is freed before the stop is recorded as an event.
	deadline := time.Now().Add(waitLimit)
	for {
		ports, _ := h.c.store.ListUsedHostPorts(h.ctx, ss.env.ServerID)
		r1, _ := h.c.GetRelease(h.ctx, testSystem, web, 1)
		stopped := slices.ContainsFunc(r1.Events, func(e apitypes.ReleaseEvent) bool {
			return strings.HasPrefix(e.Message, "Stopped release 1")
		})
		if len(ports) == 0 && stopped {
			if r1.Status != apitypes.ReleaseSuperseded {
				t.Fatalf("release 1 = %s", r1.Status)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("ports %v, release 1 = %s, events %+v", ports, r1.Status, r1.Events)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// Archiving a project archives every service in every environment the same
// way (volumes kept), hides the project from lists and takes nothing new.
func TestArchiveProject(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	db := h.service("db", apitypes.CreateServiceRequest{})
	if _, err := h.c.AddVolume(h.ctx, testSystem, db, apitypes.AddVolumeRequest{Name: "data", MountPath: "/data"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.CreateEnvironment(h.ctx, testSystem, "shop", apitypes.CreateEnvironmentRequest{Name: "staging"}); err != nil {
		t.Fatal(err)
	}
	staging := ServiceRef{"shop", "staging", "web"}
	if _, err := h.c.CreateService(h.ctx, testSystem, staging.Env(), apitypes.CreateServiceRequest{Name: "web"}); err != nil {
		t.Fatal(err)
	}
	h.deploy(web, "app:1")
	h.deploy(db, "postgres:17")
	h.deploy(staging, "app:1")

	deployer := Actor{Name: "ci", Kind: "token", Scope: apitypes.ScopeDeploy}
	if _, err := h.c.ArchiveProject(h.ctx, deployer, "shop"); CodeOf(err) != apitypes.CodeForbidden {
		t.Fatalf("deploy scope archived a project: %v", err)
	}
	if nets := h.rt.Networks(); len(nets) != 2 {
		t.Fatalf("networks = %v", nets)
	}
	p, err := h.c.ArchiveProject(h.ctx, testSystem, "shop")
	if err != nil || p.ArchivedAt == nil {
		t.Fatalf("archive = %+v, %v", p, err)
	}
	h.waitRunning()
	// The environments' networks go once their containers are stopped, so
	// their subnets return to the pool.
	deadline := time.Now().Add(waitLimit)
	for len(h.rt.Networks()) > 0 {
		if time.Now().After(deadline) {
			t.Fatalf("networks left after the archive: %v", h.rt.Networks())
		}
		time.Sleep(2 * time.Millisecond)
	}
	for _, ref := range []ServiceRef{web, db, staging} {
		if svc, _ := h.c.GetService(h.ctx, testSystem, ref); svc.ArchivedAt == nil || svc.ActiveRelease != nil {
			t.Errorf("%s = %+v", ref, svc)
		}
	}
	if vols, _ := h.c.ListVolumes(h.ctx, testSystem, db); len(vols) != 1 {
		t.Errorf("volumes = %+v", vols)
	}
	if ps, _ := h.c.ListProjects(h.ctx, testSystem, false); len(ps) != 0 {
		t.Errorf("listed by default: %+v", ps)
	}
	if ps, _ := h.c.ListProjects(h.ctx, testSystem, true); len(ps) != 1 || ps[0].ArchivedAt == nil {
		t.Errorf("listed with archived: %+v", ps)
	}
	if _, err := h.c.CreateService(h.ctx, testSystem, web.Env(), apitypes.CreateServiceRequest{Name: "new"}); CodeOf(err) != apitypes.CodeValidation {
		t.Errorf("service created in archived project: %v", err)
	}
	if _, err := h.c.ArchiveProject(h.ctx, testSystem, "shop"); err != nil {
		t.Errorf("archiving again: %v", err)
	}
}

// An OOM kill of the running container shows in the service's status with
// the limit it hit.
func TestOOMKillStatusHasLimit(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	mem := 128
	web := h.service("web", apitypes.CreateServiceRequest{MemoryMB: mem})
	h.deploy(web, "app:1")
	ss, _ := h.c.loadService(h.ctx, 1, web)
	active, _ := h.c.store.GetActiveRelease(h.ctx, ss.svc.ID)
	h.rt.Emit(node.ContainerEvent{ContainerID: active.ContainerID, Action: "oom"})
	h.rt.Emit(node.ContainerEvent{ContainerID: active.ContainerID, Action: "die", ExitCode: 137})
	deadline := time.Now().Add(waitLimit)
	for {
		svc, _ := h.c.GetService(h.ctx, testSystem, web)
		if s := svc.Status; s.State == apitypes.ServiceCrashed {
			if !s.OOMKilled || s.MemoryLimitMB != mem || s.ExitCode != 137 {
				t.Fatalf("status = %+v", s)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("status = %+v", svc.Status)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// A running service's start time is its container's, so a daemon
// restart doesn't make every service read "up a few seconds".
func TestStatusStartedAtIsTheContainers(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	h.deploy(web, "app:1")
	ss, _ := h.c.loadService(h.ctx, 1, web)
	active, _ := h.c.store.GetActiveRelease(h.ctx, ss.svc.ID)
	ct, err := h.rt.Inspect(h.ctx, active.ContainerID)
	if err != nil {
		t.Fatal(err)
	}
	check := func(when string) {
		t.Helper()
		svc, err := h.c.GetService(h.ctx, testSystem, web)
		if s := svc.Status; err != nil || s.StartedAt == nil || !s.StartedAt.Equal(ct.StartedAt) {
			t.Fatalf("%s: status %+v, container started %s, %v", when, s, ct.StartedAt, err)
		}
	}
	check("deployed")
	h.restart()
	check("after a restart")
}

func TestVariableReferences(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	api := h.service("api", apitypes.CreateServiceRequest{})
	web := h.service("web", apitypes.CreateServiceRequest{})
	env := web.Env()
	set := func(service string, vars map[string]string) {
		t.Helper()
		if _, err := h.c.SetVariables(h.ctx, testSystem, env, apitypes.SetVariablesRequest{Service: service, Set: vars}); err != nil {
			t.Fatal(err)
		}
	}
	set("", map[string]string{"REGION": "eu"})
	set("api", map[string]string{"URL": "http://${{api.DOCK_PRIVATE_DOMAIN}}:${{ api.PORT }}"})
	set("web", map[string]string{"API_URL": "${{api.URL}}/v1", "WHERE": "${{shared.REGION}}"})
	if _, err := h.c.ApplyChanges(h.ctx, testSystem, env); err != nil {
		t.Fatal(err)
	}
	h.deploy(api, "api:1")
	h.deploy(web, "web:1")
	spec, _ := h.rt.Spec(h.ctr(web, 1))
	if spec.Env["API_URL"] != "http://api:8080/v1" || spec.Env["WHERE"] != "eu" || spec.Env["REGION"] != "eu" {
		t.Fatalf("env = %v", spec.Env)
	}

	// An unknown reference fails the apply, names the problem, and leaves
	// the change staged.
	set("web", map[string]string{"DB": "${{postgres.DATABASE_URL}}"})
	_, err := h.c.ApplyChanges(h.ctx, testSystem, env)
	if CodeOf(err) != apitypes.CodeValidation || !strings.Contains(err.Error(), `no service "postgres"`) || !strings.Contains(err.Error(), "DB") {
		t.Fatalf("apply with unknown reference: %v", err)
	}
	pending, _ := h.c.GetChanges(h.ctx, testSystem, env, false)
	if pending.Count != 1 {
		t.Fatalf("change should stay staged: %+v", pending)
	}
	set("web", map[string]string{"DB": "${{api.NOPE}}"})
	if _, err := h.c.ApplyChanges(h.ctx, testSystem, env); err == nil || !strings.Contains(err.Error(), "api has no variable NOPE") {
		t.Fatalf("apply with unknown key: %v", err)
	}
	// A missing shared value is named with the command that sets it.
	set("web", map[string]string{"DB": "${{shared.LOG_LEVEL}}"})
	if _, err := h.c.ApplyChanges(h.ctx, testSystem, env); err == nil ||
		!strings.Contains(err.Error(), "dock env set --shared LOG_LEVEL=... -p "+env.Project+" -e "+env.Environment) {
		t.Fatalf("apply with a missing shared value: %v", err)
	}
}

func TestOneDeployPerService(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	release := h.rt.HoldHealthChecks()
	rel, err := h.c.DeployImage(h.ctx, testSystem, web, apitypes.DeployImageRequest{Image: "app:1"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = h.c.DeployImage(h.ctx, testSystem, web, apitypes.DeployImageRequest{Image: "app:2"})
	if CodeOf(err) != apitypes.CodeDeployInProgress {
		t.Fatalf("second deploy: %v", err)
	}
	release()
	if r := h.wait(web, rel.Number); r.Status != apitypes.ReleaseActive {
		t.Fatalf("release 1: %s", r.Status)
	}
}

func TestStagedChangesCreateConfigRelease(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	h.deploy(web, "app:1")

	res, err := h.c.SetVariables(h.ctx, testSystem, web.Env(), apitypes.SetVariablesRequest{Service: "web", Set: map[string]string{"FOO": "bar"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Pending.Count != 1 || res.Applied != nil {
		t.Fatalf("staged: %+v", res)
	}
	if rels, _ := h.c.ListReleases(h.ctx, testSystem, web, 10); len(rels) != 1 {
		t.Fatalf("staging must not deploy, releases = %d", len(rels))
	}

	applied, err := h.c.ApplyChanges(h.ctx, testSystem, web.Env())
	if err != nil {
		t.Fatal(err)
	}
	if len(applied.Releases) != 1 || applied.Releases[0].Source != apitypes.SourceConfig {
		t.Fatalf("applied: %+v", applied)
	}
	r2 := h.wait(web, applied.Releases[0].Number)
	if r2.Status != apitypes.ReleaseActive || r2.ImageRef != "app:1" || !slices.Contains(r2.Config.VariableKeys, "FOO") {
		t.Fatalf("config release: %+v", r2)
	}

	// A deploy takes the service's staged settings with it.
	port := 4000
	if _, err := h.c.UpdateService(h.ctx, testSystem, web, apitypes.UpdateServiceRequest{Port: &port}); err != nil {
		t.Fatal(err)
	}
	r3 := h.deploy(web, "app:2")
	if r3.Config.Port != 4000 {
		t.Fatalf("deploy should apply staged port, got %d", r3.Config.Port)
	}
	if pending, _ := h.c.GetChanges(h.ctx, testSystem, web.Env(), false); pending.Count != 0 {
		t.Fatalf("nothing should be staged after deploy: %+v", pending)
	}
}

// TestStagingAgainReplacesTheStagedValue: editing a staged line (the
// UI's Edit on a pending row) stages over it: an add stays an add with
// the new value, a change takes the new value, and the live value again
// un-stages it.
func TestStagingAgainReplacesTheStagedValue(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	env := web.Env()
	set := func(kv map[string]string) {
		t.Helper()
		if _, err := h.c.SetVariables(h.ctx, testSystem, env, apitypes.SetVariablesRequest{Set: kv}); err != nil {
			t.Fatal(err)
		}
	}
	staged := func() map[string]apitypes.VariableChange {
		t.Helper()
		pending, err := h.c.GetChanges(h.ctx, testSystem, env, true)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]apitypes.VariableChange{}
		for _, c := range pending.Variables {
			out[c.Key] = c
		}
		return out
	}

	set(map[string]string{"LIVE": "one"})
	if _, err := h.c.ApplyChanges(h.ctx, testSystem, env); err != nil {
		t.Fatal(err)
	}
	set(map[string]string{"NEW": "a", "LIVE": "two"})
	set(map[string]string{"NEW": "b", "LIVE": "three"})
	got := staged()
	if c := got["NEW"]; c.Action != apitypes.ChangeAdd || c.New == nil || *c.New != "b" {
		t.Fatalf("NEW = %+v, want an add of b", c)
	}
	if c := got["LIVE"]; c.Action != apitypes.ChangeUpdate || c.Old == nil || *c.Old != "one" || c.New == nil || *c.New != "three" {
		t.Fatalf("LIVE = %+v, want one -> three", c)
	}

	set(map[string]string{"LIVE": "one"})
	if c, ok := staged()["LIVE"]; ok {
		t.Fatalf("LIVE back to its live value is still staged: %+v", c)
	}
}

func TestSourceDeployUsesRepoFile(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for name, body := range map[string]string{
		"dock.toml": "[deploy]\nport = 3000\nstart_command = \"node server.js\"\n",
		"server.js": "console.log('hi')",
	} {
		_ = tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg})
		_, _ = tw.Write([]byte(body))
	}
	_ = tw.Close()
	size := buf.Len()

	rel, err := h.c.DeploySource(h.ctx, testSystem, web, &buf, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	r := h.wait(web, rel.Number)
	// dock.toml is read on the way to disk; the build still gets it all.
	logs, err := h.c.BuildLog(h.ctx, testSystem, web, rel.Number)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := io.ReadAll(logs); !strings.Contains(string(b), fmt.Sprintf("Received %d bytes", size)) {
		t.Fatalf("build log: %s", b)
	}
	_ = logs.Close()
	if r.Status != apitypes.ReleaseActive || r.Config.Port != 3000 || r.Config.StartCommand != "node server.js" {
		t.Fatalf("release: %+v", r)
	}
	if !slices.Equal(r.Config.FromRepoFile, []string{"port", "start_command"}) {
		t.Fatalf("from_repo_file = %v", r.Config.FromRepoFile)
	}

	if _, err := h.c.DeploySource(h.ctx, testSystem, web, strings.NewReader(strings.Repeat("x", 100)), 10); CodeOf(err) != apitypes.CodeTooLarge {
		t.Fatalf("oversized upload: %v", err)
	}
	notTar := strings.NewReader(strings.Repeat("this is a zip file, honest\n", 40))
	if _, err := h.c.DeploySource(h.ctx, testSystem, web, notTar, 1<<20); CodeOf(err) != apitypes.CodeValidation || err.Error() != "upload is not a tar or tar.gz archive" {
		t.Fatalf("non-tar upload: %v", err)
	}
}

// /console is a page and /<org>/audit an org's page, so neither can be
// an org's or a project's address.
func TestNamesAvoidUIPages(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	if _, err := h.c.CreateProject(h.ctx, testSystem, apitypes.CreateProjectRequest{Name: "audit"}); CodeOf(err) != apitypes.CodeValidation {
		t.Fatalf("creating project audit: got %v, want a validation error", err)
	}
	ada := h.in(h.member("ada@x", map[string]apitypes.Scope{"test": apitypes.ScopeRead}), "")
	if _, err := h.c.CreateOrg(h.ctx, ada, apitypes.CreateOrgRequest{Slug: "console"}); CodeOf(err) != apitypes.CodeValidation {
		t.Fatalf("creating org console: got %v, want a validation error", err)
	}
}

// waitLimit is how long a test waits for something before it fails. It is
// for giving up on what hangs, not for checking that something is fast:
// tests share the CPUs, and the race detector slows them further.
const waitLimit = 30 * time.Second

// eventually fails the test unless ok becomes true within waitLimit.
func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(waitLimit); !ok(); {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// startWaits tells, on the channel it returns, the service of each start
// hold a path has to wait for: a barrier at the hold.
func (h *harness) startWaits() <-chan int64 {
	waits := make(chan int64, 64)
	h.c.volumes.OnStartWait(func(id int64) {
		select {
		case waits <- id:
		default:
		}
	})
	return waits
}

// waitedFor waits until a path waits for service id's start hold.
func waitedFor(t *testing.T, waits <-chan int64, id int64) {
	t.Helper()
	timeout := time.After(waitLimit)
	for {
		select {
		case got := <-waits:
			if got == id {
				return
			}
		case <-timeout:
			t.Fatalf("nothing waited for service %d's start hold", id)
		}
	}
}

// TestDeployPassesOverATakenPort: a host port something Dock doesn't
// track listens on fails the container's bind; the deploy starts it on
// another port, and later releases aren't handed that port again.
func TestDeployPassesOverATakenPort(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{Port: 8080})
	taken := int64(h.c.cfg.HostPorts.Min)
	h.rt.Occupy(int(taken))
	r1 := h.deploy(web, "app:1")
	if r1.Status != apitypes.ReleaseActive {
		t.Fatalf("release 1 = %s: %s", r1.Status, r1.Error)
	}
	want := fmt.Sprintf("Port %d on server %s is held by something Dock doesn't track; starting on port %d instead", taken, h.c.serverName(h.ctx, 1), taken+1)
	if !slices.ContainsFunc(r1.Events, func(e apitypes.ReleaseEvent) bool { return e.Message == want }) {
		t.Errorf("release 1's events = %+v, want %q", r1.Events, want)
	}
	// Release 1 holds the next port; release 2 is handed the one after,
	// never the taken one.
	r2 := h.deploy(web, "app:2")
	if r2.Status != apitypes.ReleaseActive || slices.ContainsFunc(r2.Events, func(e apitypes.ReleaseEvent) bool { return strings.HasPrefix(e.Message, "Port ") }) {
		t.Errorf("release 2 = %s, events %+v", r2.Status, r2.Events)
	}
}

// A stateful deploy removes its service's leftover containers before it
// starts its own. A restart leaves a cut-short deploy's container until
// its server's reconnect procedure removes it, which on a remote server
// runs in the background, so the next deploy may come first: it must not
// start a second container on the volumes. Found by
// TestPropertyMovesAndDrains.
func TestStatefulDeployRemovesLeftovers(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	db := h.service("db", apitypes.CreateServiceRequest{Port: 5432})
	if _, err := h.c.AddVolume(h.ctx, testSystem, db, apitypes.AddVolumeRequest{Name: "data", MountPath: "/data"}); err != nil {
		t.Fatal(err)
	}
	h.deploy(db, "postgres:17")
	h.rt.FailHealthCheck(func(node.ContainerSpec) error { return errors.New("not ready") })
	h.deploy(db, "postgres:broken")
	h.rt.FailHealthCheck(nil)
	// What a restart leaves of release 2 until the reconnect: its container.
	ss, err := h.c.serviceFor(h.ctx, testSystem, db, apitypes.ScopeRead, "testing")
	if err != nil {
		t.Fatal(err)
	}
	r2, err := h.store.GetReleaseByNumber(h.ctx, store.GetReleaseByNumberParams{ServiceID: ss.svc.ID, Number: 2})
	if err != nil {
		t.Fatal(err)
	}
	h.rt.AddContainer(node.Container{ID: "left", Name: h.ctr(db, 2), Labels: h.c.labels(ss, r2.ID), State: node.StateRunning})
	var mu sync.Mutex
	var both []string
	h.rt.WatchRunning(func(running []node.Container) {
		mu.Lock()
		defer mu.Unlock()
		if len(running) > 1 && both == nil {
			for _, c := range running {
				both = append(both, c.Name)
			}
		}
	})

	if r3 := h.deploy(db, "postgres:17.1"); r3.Status != apitypes.ReleaseActive {
		t.Fatalf("release 3 = %s: %s", r3.Status, r3.Error)
	}
	mu.Lock()
	defer mu.Unlock()
	if both != nil {
		t.Errorf("%v ran at once", both)
	}
	if got := h.rt.Running(); !slices.Equal(got, []string{h.ctr(db, 3)}) {
		t.Errorf("running = %v", got)
	}
}

// Two calls that remove the same container, as an archive and the delete
// right after it do, remove it once; the second waits for the first, and
// does it itself if the first failed.
func TestContainerIsRemovedOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	h.deploy(web, "app:1")
	id, name := h.ctrID(web, 1), h.ctr(web, 1)
	remove := func() error { return h.c.removeContainer(h.ctx, h.c.localID, id, keepData) }
	both := func() (errs []error) {
		release := h.rt.HoldStops()
		done := make(chan error, 2)
		for range 2 {
			go func() { done <- remove() }()
		}
		eventually(t, "the removal to start", func() bool { return h.c.isRemoving(id) })
		release()
		return []error{<-done, <-done}
	}

	h.rt.FailStop(errors.New("docker is busy"))
	if errs := both(); errs[0] == nil || errs[1] == nil {
		t.Fatalf("both removals failed to stop it, got %v", errs)
	}
	h.rt.FailStop(nil)
	before := len(h.rt.Ops())
	if errs := both(); errs[0] != nil || errs[1] != nil {
		t.Fatalf("remove = %v", errs)
	}
	stops := 0
	for _, op := range h.rt.Ops()[before:] {
		if op == "stop "+name {
			stops++
		}
	}
	if stops != 1 {
		t.Errorf("stopped %d times: %v", stops, h.rt.Ops()[before:])
	}
	h.settleEvents()
}

// A second claim on a container's removal waits while the first stops it
// and keeps its logs, however long both may take, and is the next to remove
// it only if the first failed.
func TestRemovalClaimWaitsForTheFirst(t *testing.T) {
	t.Parallel()
	for _, removed := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			c := &Core{removing: map[string]chan struct{}{}}
			finish, err := c.claimRemoval(t.Context(), "c1")
			if err != nil || finish == nil {
				t.Fatalf("first claim: %v", err)
			}
			answered, ours := false, false
			go func() {
				second, err := c.claimRemoval(t.Context(), "c1")
				if err != nil {
					t.Errorf("second claim: %v", err)
				}
				if answered = true; second != nil {
					ours = true
					second(true)
				}
			}()
			time.Sleep(stopTimeout + archiveTimeout)
			synctest.Wait()
			if answered {
				t.Fatal("the second claim didn't wait")
			}
			finish(removed)
			synctest.Wait()
			if !answered || ours == removed {
				t.Errorf("first removed it: %t; second answered: %t, and removes it: %t", removed, answered, ours)
			}
		})
	}
}

// A stateful deploy waits while recovery starts its service's active
// release again (startInterrupted, on a remote server's reconnect), then
// replaces it: it never starts its container next to the one recovery
// started on the same volumes. Found by TestPropertyMovesAndDrains.
func TestStatefulDeployWaitsForRecoveryStartingTheService(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	db := h.service("db", apitypes.CreateServiceRequest{Port: 5432})
	if _, err := h.c.AddVolume(h.ctx, testSystem, db, apitypes.AddVolumeRequest{Name: "data", MountPath: "/data"}); err != nil {
		t.Fatal(err)
	}
	h.deploy(db, "postgres:17")
	ss, err := h.c.serviceFor(h.ctx, testSystem, db, apitypes.ScopeRead, "testing")
	if err != nil {
		t.Fatal(err)
	}
	r1, err := h.store.GetActiveRelease(h.ctx, ss.svc.ID)
	if err != nil {
		t.Fatal(err)
	}
	// Recovery found release 1 cut short, and is about to start it again.
	if err := h.c.removeReleaseContainers(h.ctx, ss, r1.ID, keepData); err != nil {
		t.Fatal(err)
	}
	release, ok := h.c.volumes.HoldStart(h.ctx, ss.svc.ID)
	if !ok {
		t.Fatal("no hold")
	}
	var mu sync.Mutex
	var both []string
	h.rt.WatchRunning(func(running []node.Container) {
		mu.Lock()
		defer mu.Unlock()
		if len(running) > 1 && both == nil {
			for _, c := range running {
				both = append(both, c.Name)
			}
		}
	})

	waits := h.startWaits()
	rel, err := h.c.DeployImage(h.ctx, testSystem, db, apitypes.DeployImageRequest{Image: "postgres:17.1"})
	if err != nil {
		t.Fatal(err)
	}
	waitedFor(t, waits, ss.svc.ID) // the deploy, before it stops anything
	if err := h.c.restartRelease(h.ctx, ss, r1); err != nil {
		t.Fatal(err)
	}
	release()

	if r2 := h.wait(db, rel.Number); r2.Status != apitypes.ReleaseActive {
		t.Fatalf("release 2 = %s: %s", r2.Status, r2.Error)
	}
	mu.Lock()
	defer mu.Unlock()
	if both != nil {
		t.Errorf("%v ran at once", both)
	}
	if got := h.rt.Running(); !slices.Equal(got, []string{h.ctr(db, 2)}) {
		t.Errorf("running = %v", got)
	}
}

// A deploy that recovery left a service to (a remote server's reconnect
// procedure found it deploying) starts the service's release again when
// it fails before it replaced it, as recovery would have: a failed pull
// never stopped anything, and the release a restart cut short had.
// Found by TestPropertyMovesAndDrains.
func TestDeployFinishesWhatRecoveryLeftIt(t *testing.T) {
	t.Parallel()
	p, lab, db, _, _ := movePool(t)
	ss, err := p.c.serviceFor(p.ctx, testSystem, db, apitypes.ScopeRead, "testing")
	if err != nil {
		t.Fatal(err)
	}
	active, err := p.store.GetActiveRelease(p.ctx, ss.svc.ID)
	if err != nil {
		t.Fatal(err)
	}
	// A restart cut a deploy of db short after it stopped release 1, and
	// homelab's reconnect procedure hasn't come to it.
	if err := p.c.removeReleaseContainers(p.ctx, ss, active.ID, keepData); err != nil {
		t.Fatal(err)
	}
	if err := p.store.AddEnsureRunning(p.ctx, ss.svc.ID); err != nil {
		t.Fatal(err)
	}
	lab.FailPull(errors.New("registry unreachable"))
	if r := p.deploy(db, "postgres:18"); r.Status != apitypes.ReleaseFailed {
		t.Fatalf("release = %s", r.Status)
	}
	// The row goes once the release runs: wait for both.
	eventually(t, "release 1 running again, and no row left", func() bool {
		rows, err := p.store.ListEnsureRunning(p.ctx, p.ids["homelab"])
		return err == nil && len(rows) == 0 && slices.Contains(lab.Running(), p.ctr(db, 1))
	})
}

// Recovery that finds a service's start hold taken finishes the service
// once the hold ends: a stop canceled before it stopped anything leaves
// it to start again. Found in review.
func TestRecoveryStartsAServiceOnceItsHoldEnds(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	db := h.service("db", apitypes.CreateServiceRequest{Port: 5432})
	if _, err := h.c.AddVolume(h.ctx, testSystem, db, apitypes.AddVolumeRequest{Name: "data", MountPath: "/data"}); err != nil {
		t.Fatal(err)
	}
	h.deploy(db, "postgres:17")
	ss, err := h.c.serviceFor(h.ctx, testSystem, db, apitypes.ScopeRead, "testing")
	if err != nil {
		t.Fatal(err)
	}
	active, err := h.store.GetActiveRelease(h.ctx, ss.svc.ID)
	if err != nil {
		t.Fatal(err)
	}
	// A restart cut a deploy short after it stopped release 1.
	if err := h.c.removeReleaseContainers(h.ctx, ss, active.ID, keepData); err != nil {
		t.Fatal(err)
	}
	if err := h.store.AddEnsureRunning(h.ctx, ss.svc.ID); err != nil {
		t.Fatal(err)
	}
	stop, ok := h.c.volumes.HoldStart(h.ctx, ss.svc.ID) // a stop, about to be canceled
	if !ok {
		t.Fatal("no hold")
	}
	waits := h.startWaits()
	if err := h.c.startInterruptedService(h.ctx, ss.svc.ID); err != nil {
		t.Fatal(err)
	}
	waitedFor(t, waits, ss.svc.ID)
	stop()
	eventually(t, "release 1 running again, and no row left", func() bool {
		rows, err := h.store.ListEnsureRunning(h.ctx, ss.env.ServerID)
		return err == nil && len(rows) == 0 && slices.Contains(h.rt.Running(), h.ctr(db, 1))
	})
}
