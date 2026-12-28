package core

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/alerts"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Ongoing health checks (ADR 0043). Docker runs each active container's
// health probe (dock-probe, mounted into the container) and reports
// health_status events on the stream core already follows, so nothing
// here polls. When a running service turns unhealthy, core raises an
// unhealthy alert and restarts the container in place (same container,
// port and volumes, so a stateful service never has two containers on
// its volume), with backoff between restarts. The statistics tick makes
// restarts that were held back by the backoff once they are due. The
// alert resolves when the check passes again: that resolution is the
// recovered notice.

var healthBackoff = [...]time.Duration{0, time.Minute, 5 * time.Minute, 15 * time.Minute, 30 * time.Minute}

const healthCalm = 30 * time.Minute

const ownRestartWindow = stopTimeout + time.Minute

type healthWatch struct {
	// serving is held while another container starts to serve and the alert
	// about the one before resolves (goLive), and while an alert about the
	// one that serves is raised.
	serving sync.Mutex

	mu sync.Mutex

	svc map[int64]*serviceHealth

	own map[string]time.Time
}

type serviceHealth struct {
	container string
	unhealthy bool

	since, healthyAt time.Time

	streak int
	last   time.Time

	restarts int

	busy bool
}

func newHealthWatch() healthWatch {
	return healthWatch{svc: map[int64]*serviceHealth{}, own: map[string]time.Time{}}
}

func (w *healthWatch) state(serviceID int64, container string) *serviceHealth {
	h := w.svc[serviceID]
	if h == nil || h.container != container {
		h = &serviceHealth{container: container}
		w.svc[serviceID] = h
	}
	return h
}

func (w *healthWatch) restarts(serviceID int64, container string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	if h := w.svc[serviceID]; h != nil && h.container == container {
		return h.restarts
	}
	return 0
}

func (w *healthWatch) knownHealthy(serviceID int64, container string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	h := w.svc[serviceID]
	return h != nil && h.container == container && !h.healthyAt.IsZero() && h.since.IsZero()
}

func (w *healthWatch) forget(serviceID int64) {
	w.mu.Lock()
	delete(w.svc, serviceID)
	w.mu.Unlock()
}

func (w *healthWatch) ownEvent(ev node.ContainerEvent, now time.Time) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	until, ok := w.own[ev.ContainerID]
	if !ok {
		return false
	}
	if ev.Action == "restart" || now.After(until) {
		delete(w.own, ev.ContainerID)
		return now.Before(until)
	}
	return true
}

func (c *Core) onHealth(ss svcScope, containerID string, health string, now time.Time) int {
	w := &c.health
	w.mu.Lock()
	h := w.state(ss.svc.ID, containerID)
	restarts := h.restarts
	switch health {
	case node.HealthHealthy:
		h.unhealthy, h.healthyAt, h.since = false, now, time.Time{}
		w.mu.Unlock()
		c.alerting.Resolve(c.ctx, healthAlertKey(ss.svc.ID), now)
	case node.HealthUnhealthy:
		if !h.unhealthy {
			h.unhealthy = true
			if h.since.IsZero() {
				h.since = now
				if !h.healthyAt.IsZero() && now.Sub(h.healthyAt) >= healthCalm {
					h.streak = 0
				}
			}
		}
		start := !h.busy
		h.busy = true
		w.mu.Unlock()
		if start {
			c.wg.Add(1)
			c.goCaught("restarting an unhealthy service", func() { c.handleUnhealthy(ss, containerID, now) })
		}
	default:
		w.mu.Unlock()
	}
	return restarts
}

// catchUpHealth handles the health of ct, an active release's container, as
// its event would have been: for when its events weren't followed. A service
// known to be healthy stays healthy since then.
func (c *Core) catchUpHealth(ss svcScope, ct node.Container) {
	if ct.State != node.StateRunning || ct.Health == "" ||
		ct.Health == node.HealthHealthy && c.health.knownHealthy(ss.svc.ID, ct.ID) {
		return
	}
	c.onHealth(ss, ct.ID, ct.Health, time.Now())
}

func (c *Core) healthTick(ctx context.Context, now time.Time) {
	type due struct {
		service   int64
		container string
	}
	var todo []due
	w := &c.health
	w.mu.Lock()
	for id, h := range w.svc {
		if h.unhealthy && !h.busy && !now.Before(h.last.Add(backoffAfter(h.streak))) {
			h.busy = true
			todo = append(todo, due{id, h.container})
		}
	}
	w.mu.Unlock()
	for _, d := range todo {
		ss, err := c.scopeOf(ctx, d.service)
		if err != nil {
			c.healthDone(d.service, d.container, false, now)
			continue
		}
		c.wg.Add(1)
		c.goCaught("restarting an unhealthy service", func() { c.handleUnhealthy(ss, d.container, now) })
	}
}

func backoffAfter(streak int) time.Duration {
	return healthBackoff[min(streak, len(healthBackoff)-1)]
}

func (c *Core) handleUnhealthy(ss svcScope, containerID string, now time.Time) {
	defer c.wg.Done()
	ctx := c.ctx
	restarted := false
	defer func() { c.healthDone(ss.svc.ID, containerID, restarted, now) }()

	rel, err := c.store.GetActiveRelease(ctx, ss.svc.ID)
	if err != nil || rel.ContainerID != containerID {
		return
	}
	if svc, err := c.store.GetService(ctx, ss.svc.ID); err != nil || svc.StoppedAt != nil {
		return // stopped on purpose (ADR 0050): its container is going away
	}
	rt := c.runtime(ss.env.ServerID)
	ct, err := rt.Inspect(ctx, containerID)
	if err != nil {
		if !isOffline(err) && ctx.Err() == nil {
			c.log.Warn("health: inspect container", "service", ss.String(), "err", err)
		}
		return
	}
	switch {
	case ct.State != node.StateRunning:

		c.health.mu.Lock()
		c.health.state(ss.svc.ID, containerID).unhealthy = false
		c.health.mu.Unlock()
		return
	case ct.Health == node.HealthHealthy:

		restarts := c.onHealth(ss, containerID, ct.Health, now)
		c.changeStatus(ss, func(s *apitypes.ServiceStatus) {
			s.Health, s.HealthRestarts = apitypes.HealthHealthy, restarts
		})
		return
	case ct.Health != node.HealthUnhealthy:
		return
	}
	c.health.mu.Lock()
	h := c.health.state(ss.svc.ID, containerID)
	streak, dueAt, since := h.streak, h.last.Add(backoffAfter(h.streak)), h.since
	c.health.mu.Unlock()

	inflight := false
	if _, err := c.store.GetInFlightRelease(ctx, ss.svc.ID); err == nil {
		inflight = true
	} else if !store.IsNotFound(err) {
		c.log.Warn("health: read in-flight release", "service", ss.String(), "err", err)
		return
	}
	if c.isRemoving(containerID) {
		return
	}
	restart := !inflight && !now.Before(dueAt)
	next := dueAt
	if restart {
		next = now.Add(backoffAfter(streak + 1))
	}
	sig := unhealthyAlert(ss, ct.HealthOutput, since, streak, restart, inflight, next)
	var ref *apitypes.DiagnosisRef
	if streak > 0 && !c.alerting.HasCause(sig.Key) {
		// A restart didn't help: diagnosed once per alert (ADR 0071),
		// before the next restart, while its output is there.
		ref = c.diagnoseRunning(ctx, ss, apitypes.DiagnosisUnhealthy)
	}
	if !c.raiseUnhealthy(ctx, ss, containerID, sig, ref, now) || !restart {
		return
	}

	c.health.mu.Lock()
	c.health.own[containerID] = now.Add(ownRestartWindow)
	c.health.mu.Unlock()
	msg := "Health check failing; restarting the container"
	if ct.HealthOutput != "" {
		msg = fmt.Sprintf("Health check failing (%s); restarting the container", ct.HealthOutput)
	}
	c.releaseEvent(ctx, ss, rel, msg)
	c.audit(ctx, System, "service.health_restart", &ss.project, &ss.env, ss.String(), msg)
	if err := rt.Restart(ctx, containerID, stopTimeout); err != nil {
		c.health.mu.Lock()
		delete(c.health.own, containerID)
		c.health.mu.Unlock()
		if !errors.Is(err, node.ErrNotRunning) && ctx.Err() == nil {
			c.releaseEvent(ctx, ss, rel, "Could not restart the container: "+c.nodeErr(ss.env.ServerID, err).Error())
		}
		return
	}
	restarted = true
}

// raiseUnhealthy raises sig about containerID, with its diagnosis if there is
// one, unless another container serves ss by now.
func (c *Core) raiseUnhealthy(ctx context.Context, ss svcScope, containerID string, sig alerts.Signal, ref *apitypes.DiagnosisRef, now time.Time) bool {
	c.health.serving.Lock()
	defer c.health.serving.Unlock()
	if rel, err := c.store.GetActiveRelease(ctx, ss.svc.ID); err != nil || rel.ContainerID != containerID {
		return false
	}
	if ref != nil {
		c.alerting.SetCause(sig.Key, c.causeOf(ss, ref))
	}
	c.alerting.Raise(ctx, sig, now)
	return true
}

// goLive runs activate, which makes another container the one that serves
// ss, and resolves the health alert about the one before. An alert about the
// new one is raised after that, so it stays.
func (c *Core) goLive(ctx context.Context, ss svcScope, activate func() error) error {
	c.health.serving.Lock()
	defer c.health.serving.Unlock()
	if err := activate(); err != nil {
		return err
	}
	key := healthAlertKey(ss.svc.ID)
	c.alerting.ForgetCause(key)
	c.alerting.Resolve(ctx, key, time.Now())
	return nil
}

func (c *Core) healthDone(serviceID int64, containerID string, restarted bool, now time.Time) {
	w := &c.health
	w.mu.Lock()
	h := w.svc[serviceID]
	if h == nil || h.container != containerID {
		w.mu.Unlock()
		return
	}
	h.busy = false
	if !restarted {
		w.mu.Unlock()
		return
	}
	h.streak++
	h.restarts++
	h.last = now

	h.unhealthy = false
	n := h.restarts
	w.mu.Unlock()
	if ss, err := c.scopeOf(c.ctx, serviceID); err == nil {
		c.changeStatus(ss, func(s *apitypes.ServiceStatus) { s.HealthRestarts = n })
	}
}

// adoptHealth sets ss's health to what containerID reports. It reads again
// when the status changed since the read, so an event's news and alert stay.
func (c *Core) adoptHealth(ctx context.Context, ss svcScope, containerID string) {
	for {
		since := c.statusClock()
		ct, err := c.runtime(ss.env.ServerID).Inspect(ctx, containerID)
		if err != nil || ct.Health == "" {
			return
		}
		restarts := c.health.restarts(ss.svc.ID, containerID)
		if c.changeStatusSince(ss, since, func(s *apitypes.ServiceStatus) {
			s.Health, s.HealthRestarts = apitypes.HealthState(ct.Health), restarts
		}) {
			c.onHealth(ss, containerID, ct.Health, time.Now())
			return
		}
	}
}

func healthAlertKey(serviceID int64) string {
	return "health:" + alertServiceKey(serviceID, "", "", "")
}

func unhealthyAlert(ss svcScope, output string, since time.Time, streak int, restarting, inflight bool, next time.Time) alerts.Signal {
	msg := "Its health check keeps failing"
	if output != "" {
		msg += " (" + output + ")"
	}
	msg += " since " + since.UTC().Format("15:04 MST") + "."
	at := next.UTC().Format("15:04 MST")
	switch {
	case inflight:
		msg += " A deploy is in progress and replaces the container."
	case restarting && streak == 0:
		msg += " Restarting it."
	case restarting:
		msg += fmt.Sprintf(" Restarted %d times without recovering; restarting it again, then no sooner than %s.", streak, at)
	default:
		msg += fmt.Sprintf(" Restarted %d times without recovering; the next restart is at %s at the earliest.", streak, at)
	}
	msg += " Check its logs, or roll back if a release broke it."
	sev := apitypes.SeverityWarning
	if streak > 0 {
		sev = apitypes.SeverityCritical
	}
	return alerts.Signal{
		Key: healthAlertKey(ss.svc.ID), Kind: apitypes.AlertUnhealthy, Severity: sev,
		Title:   serviceKey(ss.project.Name, ss.env.Name, ss.svc.Name) + " is unhealthy",
		Message: msg, ProjectID: ss.project.ID, ServiceID: ss.svc.ID,
		Project: ss.project.Name, Environment: ss.env.Name, Service: ss.svc.Name,
	}
}
