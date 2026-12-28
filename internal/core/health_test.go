package core

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/alerts"
	"github.com/NordTempo/tempoDock/internal/node"
)

// ctrID is the fake runtime's container ID of a service's release.
func (h *harness) ctrID(ref ServiceRef, number int64) string {
	h.t.Helper()
	name := h.ctr(ref, number)
	cs, err := h.rt.List(h.ctx)
	if err != nil {
		h.t.Fatal(err)
	}
	for _, ct := range cs {
		if ct.Name == name {
			return ct.ID
		}
	}
	h.t.Fatalf("no container %s", name)
	return ""
}

// until waits for cond, failing with what after waitLimit.
func (h *harness) until(what string, cond func() bool) {
	h.t.Helper()
	deadline := time.Now().Add(waitLimit)
	for !cond() {
		if time.Now().After(deadline) {
			h.t.Fatal("timed out waiting: " + what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// restarts counts the fake runtime's restarts of container name.
func (h *harness) restarts(name string) int {
	n := 0
	for _, op := range h.rt.Ops() {
		if op == "restart "+name {
			n++
		}
	}
	return n
}

// healthSettled waits until no unhealthy service is being handled.
func (h *harness) healthSettled() {
	h.t.Helper()
	h.until("health handling done", func() bool {
		h.c.health.mu.Lock()
		defer h.c.health.mu.Unlock()
		for _, s := range h.c.health.svc {
			if s.busy {
				return false
			}
		}
		return true
	})
}

// A container whose health changes while its deploy reads it keeps the
// change, with its alert: Docker tells of it once.
func TestDeployKeepsAHealthChangeItDidNotRead(t *testing.T) {
	t.Parallel()
	deploy := func(t *testing.T, reads, then string) (h *harness, resume func()) {
		h = newHarness(t)
		read, goOn := make(chan struct{}), make(chan struct{})
		letGo := sync.OnceFunc(func() { close(goOn) })
		t.Cleanup(letGo)
		var held atomic.Bool
		h.opts.Runtime = inspectRuntime{h.rt, func(ctx context.Context, id string) (node.Container, error) {
			ct, err := h.rt.Inspect(ctx, id)
			if rel, relErr := h.opts.Store.GetActiveRelease(ctx, 1); relErr == nil && rel.ContainerID == id && held.CompareAndSwap(false, true) {
				ct.Health = reads
				close(read)
				<-goOn
			}
			return ct, err
		}}
		h.restart()
		web := h.service("web", apitypes.CreateServiceRequest{Port: 3000, HealthCheckPath: "/healthz"})
		h.deploy(web, "nginx:1")
		select {
		case <-read:
		case <-time.After(waitLimit):
			t.Fatal("the deploy never read its container's health")
		}
		h.rt.SetHealth(h.ctrID(web, 1), then, "")
		return h, func() {
			letGo()
			h.untilLive(web, 1)
		}
	}
	t.Run("healthy", func(t *testing.T) {
		t.Parallel()
		h, resume := deploy(t, node.HealthStarting, node.HealthHealthy)
		h.until("the healthy event", func() bool { return h.healthOf(1).Health == apitypes.HealthHealthy })
		resume()
		if got := h.healthOf(1).Health; got != apitypes.HealthHealthy {
			t.Errorf("health after the deploy = %q, want healthy", got)
		}
	})
	t.Run("unhealthy", func(t *testing.T) {
		t.Parallel()
		h, resume := deploy(t, node.HealthHealthy, node.HealthUnhealthy)
		h.openAlert(healthAlertKey(1), true)
		h.healthSettled()
		resume()
		if _, open := h.c.alerting.Open(healthAlertKey(1)); !open {
			t.Error("the deploy resolved the alert, though no check passed since")
		}
	})
}

// deployHealthy deploys ref and has its container report healthy, once the
// deploy, which ends by taking over the container's health, is through.
func (h *harness) deployHealthy(ref ServiceRef) svcScope {
	h.t.Helper()
	h.deploy(ref, "nginx:1")
	h.untilLive(ref, 1)
	ss, err := h.c.loadService(h.ctx, 1, ref)
	if err != nil {
		h.t.Fatal(err)
	}
	h.rt.SetHealth(h.ctrID(ref, 1), node.HealthHealthy, "")
	h.until("healthy", func() bool { return h.healthOf(ss.svc.ID).Health == apitypes.HealthHealthy })
	return ss
}

// untilLive waits until release number's deploy has taken over its
// container's health: h.deploy returns once it serves, which is before that.
func (h *harness) untilLive(ref ServiceRef, number int64) {
	h.t.Helper()
	live := fmt.Sprintf("Release %d is live", number)
	h.until(live, func() bool {
		rel, err := h.c.GetRelease(h.ctx, testSystem, ref, number)
		return err == nil && slices.ContainsFunc(rel.Events, func(e apitypes.ReleaseEvent) bool { return e.Message == live })
	})
}

// healthOf is a service's current health status.
func (h *harness) healthOf(id int64) apitypes.ServiceStatus { return h.c.getStatus(id) }

// A running service whose check fails is restarted at once and alerted
// on; failing again within the backoff only escalates the alert, the tick
// makes the restart once it is due, and passing again resolves the alert.
// Health restarts don't count as crashes.
func TestUnhealthyServiceIsRestartedWithBackoff(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{Port: 3000, HealthCheckPath: "/healthz"})
	h.deploy(web, "nginx:1")
	h.untilLive(web, 1)
	ss, err := h.c.serviceFor(h.ctx, testSystem, web, apitypes.ScopeRead, "testing")
	if err != nil {
		t.Fatal(err)
	}
	id, name, key := h.ctrID(web, 1), h.ctr(web, 1), healthAlertKey(ss.svc.ID)
	if got := h.healthOf(ss.svc.ID).Health; got != apitypes.HealthStarting {
		t.Fatalf("health after deploy = %q, want starting", got)
	}
	h.rt.SetHealth(id, node.HealthHealthy, "")
	h.until("healthy", func() bool { return h.healthOf(ss.svc.ID).Health == apitypes.HealthHealthy })

	h.rt.SetHealth(id, node.HealthUnhealthy, "GET /healthz: timed out")
	h.until("first restart", func() bool { return h.restarts(name) == 1 })
	a := h.openAlert(key, true)
	if a.Kind != string(apitypes.AlertUnhealthy) || a.Severity != string(apitypes.SeverityWarning) || !strings.Contains(a.Message, "GET /healthz: timed out") {
		t.Fatalf("alert = %+v", a)
	}
	h.until("restart counted", func() bool {
		s := h.healthOf(ss.svc.ID)
		return s.HealthRestarts == 1 && s.Health == apitypes.HealthStarting
	})
	if s := h.healthOf(ss.svc.ID); s.State != apitypes.ServiceRunning || s.Health != apitypes.HealthStarting || s.RestartCount != 0 {
		t.Fatalf("status after restart = %+v", s)
	}

	// Failing again right away: the backoff holds the restart back.
	h.rt.SetHealth(id, node.HealthUnhealthy, "GET /healthz: timed out")
	h.until("critical", func() bool { return h.openAlert(key, true).Severity == string(apitypes.SeverityCritical) })
	h.c.healthTick(h.ctx, time.Now())
	h.healthSettled()
	if n := h.restarts(name); n != 1 {
		t.Fatalf("restarts within the backoff = %d, want 1", n)
	}
	h.c.healthTick(h.ctx, time.Now().Add(2*time.Minute))
	h.until("second restart", func() bool { return h.restarts(name) == 2 })

	h.rt.SetHealth(id, node.HealthHealthy, "")
	h.openAlert(key, false)
	h.until("healthy again", func() bool { return h.healthOf(ss.svc.ID).Health == apitypes.HealthHealthy })
	if _, open := h.c.alerting.Open("crash:" + alertServiceKey(ss.svc.ID, "", "", "")); open {
		t.Fatal("health restarts raised a crash loop alert")
	}
}

// Reading a server's containers again doesn't make a service that was healthy
// for hours a freshly recovered one: its next failure is a first one.
func TestReconcileKeepsHowLongAServiceWasHealthy(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{Port: 3000})
	ss, id := h.deployHealthy(web), h.ctrID(web, 1)
	h.c.health.mu.Lock()
	s := h.c.health.state(ss.svc.ID, id)
	s.streak, s.healthyAt, s.last = 1, time.Now().Add(-5*time.Hour), time.Now().Add(-6*time.Hour)
	h.c.health.mu.Unlock()

	if err := h.c.reconcileServer(h.ctx, ss.env.ServerID, h.rt, false); err != nil {
		t.Fatal(err)
	}
	h.rt.SetHealth(id, node.HealthUnhealthy, "timed out")
	if a := h.openAlert(healthAlertKey(ss.svc.ID), true); a.Severity != string(apitypes.SeverityWarning) {
		t.Fatalf("alert = %+v, want a first failure's warning", a)
	}
}

// A service that ran well for hours before it broke for good gets the
// backoff too: a restart that didn't help makes the alert critical, and the
// next one waits.
func TestBackoffAfterALongHealthyTime(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{Port: 3000})
	ss, id := h.deployHealthy(web), h.ctrID(web, 1)
	h.c.health.mu.Lock()
	h.c.health.state(ss.svc.ID, id).healthyAt = time.Now().Add(-5 * time.Hour)
	h.c.health.mu.Unlock()

	h.rt.SetHealth(id, node.HealthUnhealthy, "timed out")
	h.until("the first restart", func() bool { return h.restarts(h.ctr(web, 1)) == 1 })
	h.healthSettled()
	h.rt.SetHealth(id, node.HealthUnhealthy, "timed out")
	h.until("a critical alert", func() bool {
		return h.openAlert(healthAlertKey(ss.svc.ID), true).Severity == string(apitypes.SeverityCritical)
	})
	h.healthSettled()
	if n := h.restarts(h.ctr(web, 1)); n != 1 {
		t.Errorf("%d restarts, want the second to wait", n)
	}
}

// An unhealthy alert from before a daemon restart follows what happened
// meanwhile: it resolves when its service turned healthy, and says why the
// check fails now when it still does.
func TestUnhealthyAlertAcrossDaemonRestart(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{Port: 3000})
	api := h.service("api", apitypes.CreateServiceRequest{Port: 3001})
	key := map[ServiceRef]string{}
	for _, ref := range []ServiceRef{web, api} {
		key[ref] = healthAlertKey(h.deployHealthy(ref).svc.ID)
		h.rt.SetHealth(h.ctrID(ref, 1), node.HealthUnhealthy, "GET /: returned 500")
		h.openAlert(key[ref], true)
		h.until("restart", func() bool { return h.restarts(h.ctr(ref, 1)) == 1 })
	}
	h.healthSettled()

	h.c.Close()
	h.rt.SetHealth(h.ctrID(web, 1), node.HealthHealthy, "")
	h.rt.SetHealth(h.ctrID(api, 1), node.HealthUnhealthy, "GET /: timed out")
	h.c = h.start()

	h.openAlert(key[web], false)
	h.until("api's alert to be updated", func() bool {
		return strings.Contains(h.openAlert(key[api], true).Message, "GET /: timed out")
	})
}

// A container whose health changes while the daemon starts, after it read
// the containers, is followed too.
func TestHealthChangeDuringDaemonStart(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{Port: 3000})
	id := h.deployHealthy(web).svc.ID
	h.rt.SetHealth(h.ctrID(web, 1), node.HealthUnhealthy, "GET /: returned 500")
	h.openAlert(healthAlertKey(id), true)
	h.until("restart", func() bool { return h.restarts(h.ctr(web, 1)) == 1 })
	h.healthSettled()

	h.c.Close()
	ctr := h.ctrID(web, 1)
	held, release := h.rt.HoldApplyRoutes(func([]node.Route) bool { return true })
	defer release()
	go func() {
		<-held
		h.rt.SetHealth(ctr, node.HealthHealthy, "")
		release()
	}()
	h.c = h.start()

	h.openAlert(healthAlertKey(id), false)
	h.until("healthy", func() bool { return h.healthOf(id).Health == apitypes.HealthHealthy })
}

// A service with a deploy in flight isn't restarted: the deploy replaces
// its container (for a stateful service, after stopping this one).
func TestUnhealthyServiceDuringDeployIsLeftToTheDeploy(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{Port: 3000})
	h.deploy(web, "nginx:1")
	ss, err := h.c.serviceFor(h.ctx, testSystem, web, apitypes.ScopeRead, "testing")
	if err != nil {
		t.Fatal(err)
	}
	release := h.rt.HoldHealthChecks()
	defer release()
	if _, err := h.c.DeployImage(h.ctx, testSystem, web, apitypes.DeployImageRequest{Image: "nginx:2"}); err != nil {
		t.Fatal(err)
	}
	h.waitStatus(web, 2, apitypes.ReleaseHealthChecking)

	h.rt.SetHealth(h.ctrID(web, 1), node.HealthUnhealthy, "connect to port 3000: connection refused")
	a := h.openAlert(healthAlertKey(ss.svc.ID), true)
	if !strings.Contains(a.Message, "deploy is in progress") {
		t.Fatalf("alert = %+v", a)
	}
	h.healthSettled()
	if n := h.restarts(h.ctr(web, 1)); n != 0 {
		t.Fatalf("restarted %d times during a deploy", n)
	}
	// The new release going live resolves it.
	release()
	if r := h.wait(web, 2); r.Status != apitypes.ReleaseActive {
		t.Fatalf("release 2 %s", r.Status)
	}
	h.openAlert(healthAlertKey(ss.svc.ID), false)
}

// A container that turned unhealthy while the daemon was down is handled
// on start; one that stopped is never started by a health restart.
func TestUnhealthyAfterDaemonRestart(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{Port: 3000})
	api := h.service("api", apitypes.CreateServiceRequest{Port: 3001})
	h.deploy(web, "nginx:1")
	h.deploy(api, "nginx:1")
	webID, apiID := h.ctrID(web, 1), h.ctrID(api, 1)

	h.c.Close()
	h.rt.SetHealth(webID, node.HealthUnhealthy, "GET /: returned 500")
	h.rt.SetHealth(apiID, node.HealthUnhealthy, "GET /: returned 500")
	if err := h.rt.Stop(h.ctx, apiID, 0); err != nil {
		t.Fatal(err)
	}
	h.c = h.start()

	h.until("restart after start", func() bool { return h.restarts(h.ctr(web, 1)) == 1 })
	h.healthSettled()
	if n := h.restarts(h.ctr(api, 1)); n != 0 {
		t.Fatalf("a stopped container was restarted %d times", n)
	}
	if !slices.Contains(h.rt.Running(), h.ctr(web, 1)) || slices.Contains(h.rt.Running(), h.ctr(api, 1)) {
		t.Fatalf("running = %v", h.rt.Running())
	}
}

// pausingLog is a log that, at the line msg, closes at and waits for goOn.
type pausingLog struct {
	slog.Handler
	msg      string
	at, goOn chan struct{}
}

func (l pausingLog) Enabled(context.Context, slog.Level) bool { return true }

func (l pausingLog) Handle(_ context.Context, r slog.Record) error {
	if r.Message == l.msg {
		close(l.at)
		<-l.goOn
	}
	return nil
}

// A deploy resolves the alert about the release it replaces, and not one
// about its own release that opens as soon as it serves.
func TestDeployResolvesOnlyTheOldReleasesHealthAlert(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	paused := pausingLog{slog.DiscardHandler, "Traffic switched to release 2", make(chan struct{}), make(chan struct{})}
	h.opts.Logger = slog.New(paused)
	h.opts.Config.Alerts.SettleMinutes = 3
	h.restart()
	goOn := sync.OnceFunc(func() { close(paused.goOn) })
	t.Cleanup(goOn)

	web := h.service("web", apitypes.CreateServiceRequest{Port: 3000, HealthCheckPath: "/healthz"})
	ss := h.deployHealthy(web)
	key, old := healthAlertKey(ss.svc.ID), h.ctrID(web, 1)
	h.rt.SetHealth(old, node.HealthUnhealthy, "the old release")
	h.openAlert(key, true)
	h.healthSettled()
	h.c.alerting.SetCause(key, alerts.Cause{Summary: "the old release's own", Release: 1})

	if _, err := h.c.DeployImage(h.ctx, testSystem, web, apitypes.DeployImageRequest{Image: "nginx:2"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-paused.at:
	case <-time.After(10 * time.Second):
		t.Fatal("the deploy never switched traffic to release 2")
	}
	h.rt.SetHealth(h.ctrID(web, 2), node.HealthUnhealthy, "the new release")
	h.until("the new release's restart", func() bool { return h.restarts(h.ctr(web, 2)) == 1 })
	goOn()
	h.untilLive(web, 2)
	if h.c.raiseUnhealthy(h.ctx, ss, old, alerts.Signal{Key: key, Message: "late"}, nil, now()) {
		t.Error("the replaced container raised an alert")
	}
	if a := h.openAlert(key, true); a.ClearedAt != nil || !strings.Contains(a.Message, "the new release") || strings.Contains(a.Message, "Likely cause") {
		t.Errorf("open alert after the deploy = %+v, want one about release 2 alone", a)
	}
}
