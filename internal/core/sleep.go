package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/relconfig"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/node/remote"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Sleeping environments (ADR 0070). An environment without
// requests for sleep_after_minutes stops its services' containers (kept,
// not removed: same release, port and volumes) and wakes on the next
// request to its domains, a deploy, a run or the Data panel. Sleeping is
// not a release: it changes whether a release runs, not what runs.
//
// Idle means idle: there is no timer. The minute statistics tick already
// drains every server's traffic counts; sleepTick notes which sleepable
// environments had requests and puts the ones idle for long enough to
// sleep, after asking Caddy whether requests (websockets, streams) are
// still open. environments.asleep_at is the target state: set before
// anything stops and cleared once every service is back or failed, so recovery
// converges to it after a crash (settleSleep).
//
// While an environment is asleep its routes carry a wake check
// (node.Route.Wake): Caddy asks its server's internal listener
// (caddy.WakeHandler) after the route's access check, which wakes the
// environment and holds the request until it is awake. On the control
// plane's own server RequestWaker wakes it; on another server the node
// asks over its link (an ActionWake event, wakeFromNode) and waits for
// routes that no longer hold it. Servers whose node predates
// remote.SleepProtocol don't sleep environments.

type sleepState struct {
	mu   sync.Mutex
	envs map[int64]*sleepEnv
}

type sleepEnv struct {
	serverID int64
	after    time.Duration
	asleep   bool

	lastActive, lastRequest time.Time

	busy int

	op *sleepOp
}

type sleepOp struct {
	waking bool
	done   chan struct{}
	err    error
}

func (c *Core) loadSleep(ctx context.Context) error {
	rows, err := c.store.ListSleepEnvironments(ctx)
	if err != nil {
		return err
	}
	s := &c.sleep
	s.mu.Lock()
	defer s.mu.Unlock()
	old := s.envs
	s.envs = make(map[int64]*sleepEnv, len(rows))
	t := time.Now()
	for _, r := range rows {
		e := old[r.ID]
		if e == nil {
			e = &sleepEnv{lastActive: t}
		}
		e.serverID, e.after, e.asleep = r.ServerID, time.Duration(r.SleepAfterMinutes)*time.Minute, r.AsleepAt != nil
		s.envs[r.ID] = e
	}

	for id, e := range old {
		if _, ok := s.envs[id]; !ok && e.op != nil {
			s.envs[id] = e
		}
	}
	return nil
}

func (c *Core) reloadSleep(ctx context.Context) {
	if err := c.loadSleep(ctx); err != nil {
		c.log.Error("sleep: load environments", "err", err)
	}
}

func (c *Core) touchSleep(envID int64) {
	s := &c.sleep
	s.mu.Lock()
	if e := s.envs[envID]; e != nil {
		e.lastActive = time.Now()
	}
	s.mu.Unlock()
}

func (c *Core) holdAwake(envID int64) (release func()) {
	s := &c.sleep
	s.mu.Lock()
	e := s.envs[envID]
	if e != nil {
		e.busy++
	}
	s.mu.Unlock()
	return sync.OnceFunc(func() {
		s.mu.Lock()
		if e != nil {
			e.busy--
			e.lastActive = time.Now()
		}
		s.mu.Unlock()
	})
}

func (c *Core) isAsleep(envID int64) bool {
	s := &c.sleep
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.envs[envID]
	return e != nil && (e.asleep || e.op != nil && !e.op.waking)
}

func (c *Core) sleepTick(now time.Time, active map[int64]*serviceTraffic) {
	s := &c.sleep
	s.mu.Lock()
	if len(s.envs) == 0 {
		s.mu.Unlock()
		return
	}
	for _, st := range active {
		if e := s.envs[st.host.EnvironmentID]; e != nil {
			e.lastActive, e.lastRequest = now, now
		}
	}
	var due []int64
	for id, e := range s.envs {
		if e.after > 0 && !e.asleep && e.op == nil && e.busy == 0 && now.Sub(e.lastActive) >= e.after && c.canSleepOn(e.serverID) == nil {
			due = append(due, id)
		}
	}
	s.mu.Unlock()
	for _, id := range due {
		c.goCounted("putting an idle environment to sleep", func() { c.sleepIdle(c.ctx, id) })
	}
}

func (c *Core) sleepIdle(ctx context.Context, envID int64) {
	env, err := c.store.GetEnvironment(ctx, envID)
	if err != nil || env.ArchivedAt != nil || env.AsleepAt != nil {
		return
	}
	p, err := c.store.GetProject(ctx, env.ProjectID)
	if err != nil {
		return
	}
	es := envScope{p, env}
	if why := c.keepsAwake(ctx, es); why != "" {
		c.log.Debug("sleep: stays awake", "environment", es.String(), "why", why)
		c.touchSleep(envID)
		return
	}
	if err := c.putToSleep(ctx, es, ""); err != nil && !errors.Is(err, errAwakeAgain) {
		c.log.Warn("sleep: put to sleep", "environment", es.String(), "err", err)
	}
}

func (c *Core) keepsAwake(ctx context.Context, es envScope) string {
	if n, err := c.store.CountEnvironmentInFlight(ctx, es.env.ID); err != nil || n > 0 {
		return "a deploy is in flight"
	}
	if _, err := c.store.GetOpenEnvironmentMove(ctx, es.env.ID); !store.IsNotFound(err) {
		return "it is moving"
	}
	ups, err := c.envUpstreams(ctx, es.env.ID)
	if err != nil {
		return "its routes could not be read"
	}
	if len(ups) > 0 {
		n, err := c.runtime(es.env.ServerID).OpenRequests(ctx, ups)
		if err != nil || n > 0 {
			return "requests are open"
		}
	}
	return ""
}

func (c *Core) envUpstreams(ctx context.Context, envID int64) ([]string, error) {
	rows, err := c.store.ListEnvironmentServiceReleases(ctx, envID)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, r := range rows {
		rel, err := c.store.GetRelease(ctx, r.ReleaseID)
		if err != nil {
			return nil, err
		}
		if rel.HostPort != 0 {
			out = append(out, "127.0.0.1:"+strconv.FormatInt(rel.HostPort, 10))
		}
	}
	return out, nil
}

var errAwakeAgain = errors.New("already asleep")

func (c *Core) beginOp(envID, serverID int64, waking bool) *sleepOp {
	s := &c.sleep
	for {
		s.mu.Lock()
		e := s.envs[envID]
		if e == nil {

			e = &sleepEnv{serverID: serverID, lastActive: time.Now()}
			s.envs[envID] = e
		}
		if op := e.op; op != nil {
			s.mu.Unlock()
			<-op.done
			continue
		}
		if e.asleep != waking {
			s.mu.Unlock()
			return nil
		}
		op := &sleepOp{waking: waking, done: make(chan struct{})}
		e.op = op
		s.mu.Unlock()
		return op
	}
}

func (c *Core) sleepSettled(ctx context.Context, envID int64) error {
	s := &c.sleep
	s.mu.Lock()
	var done chan struct{}
	if e := s.envs[envID]; e != nil && e.op != nil {
		done = e.op.done
	}
	s.mu.Unlock()
	if done == nil {
		return nil
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *Core) endOp(envID int64, op *sleepOp, asleep bool, err error) {
	s := &c.sleep
	s.mu.Lock()
	if e := s.envs[envID]; e != nil && e.op == op {
		e.op = nil
		e.asleep = asleep
		if !asleep {
			e.lastActive = time.Now()
		}
	}
	s.mu.Unlock()
	op.err = err
	close(op.done)
}

func (c *Core) sleepable(es envScope) error {
	switch {
	case es.env.Kind == string(apitypes.KindProduction):
		return invalid("%s is a production environment, which never sleeps", es)
	case es.env.ArchivedAt != nil:
		return invalid("%s is archived", es)
	}
	return notShared(es.project, "put to sleep")
}

func (c *Core) canSleepOn(serverID int64) error {
	switch {
	case serverID == c.localID:
		return nil
	case c.nodes == nil || c.connected(serverID) == nil:
		return errf(apitypes.CodeServerOffline, "its server is offline; it can sleep once the server is back")
	case c.nodes.State(serverID).Hello.Protocol < remote.SleepProtocol:
		return invalid("its server runs a dock too old to sleep environments; update dock on it (`dock update`)")
	}
	return nil
}

// putToSleep puts an environment to sleep: marked asleep (the target),
// its routes switched to the wake check, then every running service's
// container stopped, kept for its wake. by is who asked, "" when idle.
// Services stopped on purpose (ADR 0050) are left as they are.
func (c *Core) putToSleep(ctx context.Context, es envScope, by string) error {
	if err := c.sleepable(es); err != nil {
		return err
	}
	if err := c.canSleepOn(es.env.ServerID); err != nil {
		return err
	}
	if err := c.notMoving(ctx, es, "put it to sleep"); err != nil {
		return err
	}
	op := c.beginOp(es.env.ID, es.env.ServerID, false)
	if op == nil {
		return errAwakeAgain
	}
	asleep, err := c.sleepNow(ctx, es, by)
	c.endOp(es.env.ID, op, asleep, err)
	return err
}

func (c *Core) sleepNow(ctx context.Context, es envScope, by string) (asleep bool, err error) {
	rows, err := c.store.ListEnvironmentServiceReleases(ctx, es.env.ID)
	if err != nil {
		return false, err
	}
	var freed int64
	for _, r := range rows {
		if u, ok := c.stats.serviceUsage(r.ServiceID); ok {
			freed += u.MemoryBytes
		}
	}
	at := now()
	err = c.store.Tx(ctx, func(q *store.Queries) error {

		n, err := q.CountEnvironmentInFlight(ctx, es.env.ID)
		if err != nil {
			return err
		}
		if n > 0 {
			return conflict("%s has a deploy in flight; it can sleep once the deploy ends", es)
		}
		if m, err := q.SetEnvironmentAsleep(ctx, store.SetEnvironmentAsleepParams{AsleepAt: &at, SleptBy: by, FreedBytes: freed, ID: es.env.ID}); err != nil || m == 0 {
			return cmp.Or(err, errAwakeAgain)
		}
		es.env, err = q.GetEnvironment(ctx, es.env.ID)
		return err
	})
	if err != nil {
		return errors.Is(err, errAwakeAgain), err
	}
	c.publishSleep(es, apitypes.SleepGoing)

	if err := c.applyRoutes(ctx, es.env.ServerID); err != nil {
		c.log.Error("apply routes before sleep", "environment", es.String(), "err", err)
	}
	rt := c.runtime(es.env.ServerID)
	errs := make([]error, len(rows))
	var wg sync.WaitGroup
	for i, r := range rows {
		goErr(&wg, c.log, "stopping a container to sleep", &errs[i], func() error {
			if err := rt.Stop(ctx, r.ContainerID, stopTimeout); err != nil && !errors.Is(err, node.ErrNotFound) {
				return err
			}
			return nil
		})
	}
	wg.Wait()
	for i, r := range rows {

		c.uptime.Slept(ctx, r.ServiceID)
		ss, err := c.scopeOf(ctx, r.ServiceID)
		if err != nil {
			continue
		}
		if errs[i] != nil {
			c.log.Warn("sleep: stop container", "service", ss.String(), "err", errs[i])
			continue
		}
		c.setStatus(ss, apitypes.ServiceStatus{State: apitypes.ServiceAsleep})
	}
	c.publishSleep(es, apitypes.SleepAsleep)
	return true, errors.Join(errs...)
}

func (c *Core) wake(_ context.Context, es envScope, by string) error {
	if es.env.AsleepAt == nil && !c.isAsleep(es.env.ID) && !c.isWaking(es.env.ID) {
		return nil
	}
	op := c.beginOp(es.env.ID, es.env.ServerID, true)
	if op == nil {
		return nil
	}
	c.scans.Busy() // a running image scan gives way (ADR 0074)
	defer c.scans.Done()
	err := c.wakeNow(c.ctx, es, by)
	c.endOp(es.env.ID, op, err != nil, err)
	return err
}

func (c *Core) wakeFor(ctx context.Context, es envScope, by string) {
	if err := c.wake(ctx, es, by); err != nil {
		c.log.Warn("wake", "environment", es.String(), "by", by, "err", err)
	}
}

func (c *Core) wakeNow(ctx context.Context, es envScope, by string) error {
	env, err := c.store.GetEnvironment(ctx, es.env.ID)
	if err != nil {
		return err
	}
	if es.env = env; env.AsleepAt == nil {
		return nil
	}
	c.publishSleep(es, apitypes.SleepWaking)
	rows, err := c.store.ListEnvironmentServiceReleases(ctx, env.ID)
	if err != nil {
		return err
	}

	type waking struct {
		ss  svcScope
		rel store.Release
		cfg relconfig.Config
	}
	var levels [2][]waking
	for _, r := range rows {
		ss, err := c.scopeOf(ctx, r.ServiceID)
		if err != nil {
			return err
		}
		rel, err := c.store.GetRelease(ctx, r.ReleaseID)
		if err != nil {
			return err
		}
		cfg, err := c.openConfig(rel)
		if err != nil {
			return err
		}
		lvl := 1
		if len(cfg.Mounts) > 0 {
			lvl = 0
		}
		levels[lvl] = append(levels[lvl], waking{ss, rel, cfg})
	}
	rt := c.runtime(env.ServerID)
	for _, lvl := range levels {
		var wg sync.WaitGroup
		for _, w := range lvl {
			goIn(&wg, c.log, "waking a service", func() {
				err := c.resumeService(ctx, rt, w.ss, w.rel, w.cfg)
				if err != nil {
					c.log.Warn("wake: service didn't come back", "service", w.ss.String(), "err", err)
					c.releaseEvent(ctx, w.ss, w.rel, fmt.Sprintf("Waking %s: release %d didn't come back: %v", es.env.Name, w.rel.Number, err))
				}
			})
		}
		wg.Wait()
	}
	if _, err := c.store.SetEnvironmentAwake(ctx, store.SetEnvironmentAwakeParams{WokeAt: new(now()), WokeBy: by, ID: env.ID}); err != nil {
		return err
	}
	if es.env, err = c.store.GetEnvironment(ctx, env.ID); err != nil {
		return err
	}
	c.followWoken(ctx, rt, env.ID)
	if err := c.applyRoutes(ctx, env.ServerID); err != nil {
		c.log.Error("apply routes after wake", "environment", es.String(), "err", err)
	}
	c.endOpState(es.env.ID)
	c.publishSleep(es, apitypes.SleepAwake)
	return nil
}

// followWoken takes over from a wake: each service shows as its container
// is, and its health is handled, since container events don't count while an
// environment sleeps or wakes (followsRelease). They count again by now, so
// a service whose status changes meanwhile is read again.
func (c *Core) followWoken(ctx context.Context, rt node.Runtime, envID int64) {
	rows, err := c.store.ListEnvironmentServiceReleases(ctx, envID)
	if err != nil {
		c.log.Error("wake: follow the services", "environment", envID, "err", err)
		return
	}
	for _, r := range rows {
		for changed := true; changed; {
			changed = c.followWokenService(ctx, rt, r.ServiceID)
		}
	}
}

func (c *Core) followWokenService(ctx context.Context, rt node.Runtime, serviceID int64) (changed bool) {
	since := c.statusClock()
	ss, err := c.scopeOf(ctx, serviceID)
	if err != nil {
		return false
	}
	rel, err := c.store.GetActiveRelease(ctx, serviceID)
	if err != nil || !followsRelease(rel, ss) {
		return false
	}
	ct, err := rt.Inspect(ctx, rel.ContainerID)
	if err != nil && !errors.Is(err, node.ErrNotFound) && c.getStatus(serviceID).State != apitypes.ServiceAsleep {
		c.log.Warn("wake: inspect container", "service", ss.String(), "err", err)
		return false
	}
	serves := err == nil && !movedPort(rel, ct)
	s := apitypes.ServiceStatus{State: apitypes.ServiceNone}
	if serves {
		s = c.containerStatus(ss, rel, ct)
	}
	if !c.changeStatusSince(ss, since, func(cur *apitypes.ServiceStatus) { *cur = s }) {
		return true
	}
	if serves {
		c.catchUpHealth(ss, ct)
	}
	return false
}

// movedPort reports whether ct came back on another host port than the one
// its release's routes go to.
func movedPort(rel store.Release, ct node.Container) bool {
	return rel.HostPort != 0 && ct.State == node.StateRunning && ct.HostPort != int(rel.HostPort)
}

func (c *Core) endOpState(envID int64) {
	s := &c.sleep
	s.mu.Lock()
	if e := s.envs[envID]; e != nil {
		e.asleep = false
	}
	s.mu.Unlock()
}

func (c *Core) resumeService(ctx context.Context, rt node.Runtime, ss svcScope, rel store.Release, cfg relconfig.Config) error {
	err := rt.Resume(ctx, rel.ContainerID)
	if errors.Is(err, node.ErrNotFound) {
		var started bool
		if rel, started, err = c.startGone(ctx, rt, ss, rel); err == nil && !started {
			return nil
		}
	}
	if err != nil {
		return err
	}
	ct, err := rt.Inspect(ctx, rel.ContainerID)
	if err == nil && movedPort(rel, ct) {
		err = fmt.Errorf("its container came back on port %d instead of %d; redeploy it", ct.HostPort, rel.HostPort)
	}
	if err == nil {
		err = rt.HealthCheck(ctx, ct, cfg.HealthCheck(healthGrace))
	}
	if err != nil {
		return err
	}
	c.setStatus(ss, apitypes.ServiceStatus{State: apitypes.ServiceRunning, StartedAt: startedAt(ct)})
	c.alerting.Resolve(ctx, healthAlertKey(ss.svc.ID), time.Now())
	c.adoptHealth(ctx, ss, rel.ContainerID)
	return nil
}

func (c *Core) startGone(ctx context.Context, rt node.Runtime, ss svcScope, rel store.Release) (current store.Release, started bool, err error) {
	release, ok := c.volumes.HoldStartSoon(ctx, ss.svc.ID)
	if !ok {
		return rel, false, conflict("%s is being deployed or started again", ss)
	}
	defer release()
	svc, err := c.store.GetService(ctx, ss.svc.ID)
	if err != nil {
		return rel, false, err
	}
	active, err := c.store.GetActiveRelease(ctx, svc.ID)
	if err != nil {
		return rel, false, err
	}
	if svc.StoppedAt != nil || svc.ArchivedAt != nil || active.ID != rel.ID {
		return rel, false, nil
	}
	if err := c.volumes.RestoreWriting(ss.public(), "start it"); err != nil {
		return rel, false, err
	}
	ctrs, err := rt.ServiceContainers(ctx, c.labels(ss, active.ID))
	if err == nil {
		err = c.startActive(ctx, ss, active, ctrs)
	}
	if err != nil {
		c.ensureLater(ctx, svc.ID)
		return rel, false, err
	}
	rel, err = c.store.GetRelease(ctx, rel.ID)
	return rel, true, err
}

func (c *Core) settleSleep(ctx context.Context, serverID int64) {
	s := &c.sleep
	s.mu.Lock()
	var ids []int64
	for id, e := range s.envs {
		if e.asleep && e.serverID == serverID {
			ids = append(ids, id)
		}
	}
	s.mu.Unlock()
	rt := c.runtime(serverID)
	for _, id := range ids {
		rows, err := c.store.ListEnvironmentServiceReleases(ctx, id)
		if err != nil {
			c.log.Warn("sleep: settle", "environment", id, "err", err)
			continue
		}
		for _, r := range rows {
			ss, err := c.scopeOf(ctx, r.ServiceID)
			if err != nil {
				continue
			}
			if ct, err := rt.Inspect(ctx, r.ContainerID); err == nil && ct.State == node.StateRunning {
				if err := rt.Stop(ctx, r.ContainerID, stopTimeout); err != nil {
					c.log.Warn("sleep: stop a container of an asleep environment", "service", ss.String(), "err", err)
					continue
				}
			}
			c.setStatus(ss, apitypes.ServiceStatus{State: apitypes.ServiceAsleep})
		}
	}
}

func (c *Core) startSleep(ctx context.Context) error {
	if err := c.loadSleep(ctx); err != nil {
		return err
	}
	c.settleSleep(ctx, c.localID)
	return nil
}

func (c *Core) publishSleep(es envScope, state apitypes.SleepState) {
	sl := c.envSleep(es.env)
	if sl == nil {
		sl = &apitypes.EnvironmentSleep{}
	}
	sl.State = state
	c.bus.publish(busEvent{orgID: es.project.OrgID, projectID: es.project.ID, envID: es.env.ID, ev: apitypes.Event{
		Type: apitypes.EventSleep, Time: time.Now().UTC(), Project: es.project.Name, Environment: es.env.Name, Sleep: sl,
	}})
}

func (c *Core) envSleep(e store.Environment) *apitypes.EnvironmentSleep {
	if e.SleepAfterMinutes == 0 && e.AsleepAt == nil {
		return nil
	}
	sl := &apitypes.EnvironmentSleep{AfterMinutes: int(e.SleepAfterMinutes), State: apitypes.SleepAwake, WokeBy: e.WokeBy}
	if e.AsleepAt != nil {
		sl.State, sl.Since, sl.SleptBy, sl.FreedBytes = apitypes.SleepAsleep, e.AsleepAt, e.SleptBy, e.FreedBytes
	} else {
		sl.Since = e.WokeAt
	}
	s := &c.sleep
	s.mu.Lock()
	if m := s.envs[e.ID]; m != nil {
		if op := m.op; op != nil {
			sl.State = apitypes.SleepGoing
			if op.waking {
				sl.State = apitypes.SleepWaking
			}
		}
		if !m.lastRequest.IsZero() {
			sl.LastRequestAt = new(m.lastRequest.UTC())
		}
		if sl.State == apitypes.SleepAwake && m.after > 0 && m.busy == 0 {
			sl.SleepsAt = new(m.lastActive.Add(m.after).Truncate(time.Minute).Add(time.Minute).UTC())
		}
	}
	s.mu.Unlock()
	switch {
	case e.Kind == string(apitypes.KindProduction):
		sl.Blocked = "production environments never sleep"
	case e.ServerID != c.localID && c.nodes != nil && c.connected(e.ServerID) != nil && c.nodes.State(e.ServerID).Hello.Protocol < remote.SleepProtocol:
		sl.Blocked = "its server runs a dock too old to sleep environments; update dock on it"
	case e.ServerID == c.localID && c.cfg.Caddy.TrafficListen == "":
		sl.Blocked = "traffic counting is off on its server ([caddy] traffic_listen), so it can't tell when it is idle"
	}
	return sl
}

// RequestWaker wakes this control plane's own server's asleep
// environments for the requests Caddy holds at their wake check: the
// Waker of caddy.WakeHandler. Its key is the environment's ID
// (Route.Wake). Other servers' wake checks ask over the node link
// instead (wakeFromNode).
type RequestWaker struct{ c *Core }

// RequestWaker returns the control plane's Waker.
func (c *Core) RequestWaker() RequestWaker { return RequestWaker{c} }

// Asleep reports whether key's environment is asleep or waking here.
func (w RequestWaker) Asleep(key string) bool {
	id, err := strconv.ParseInt(key, 10, 64)
	return err == nil && w.c.onLocal(id) && (w.c.isAsleep(id) || w.c.isWaking(id))
}

// Wake wakes key's environment in the background, so a client that gives
// up doesn't stop it, and waits for it until ctx ends. A request that
// finds a wake in flight only waits for it: held requests, which give up
// after seconds while a wake can take its health checks' minutes, start
// no goroutine each.
func (w RequestWaker) Wake(ctx context.Context, key, request string) error {
	id, err := strconv.ParseInt(key, 10, 64)
	if err != nil {
		return err
	}
	if op := w.c.wakingOp(id); op != nil {
		select {
		case <-op.done:
			return op.err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	done := make(chan error, 1)

	w.c.goCounted("waking an environment", func() {
		done <- caughtErr(w.c.log, "waking an environment", func() error { return w.c.wakeByID(id, request) })
	})
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *Core) wakeFromNode(ctx context.Context, serverID int64, ev node.ContainerEvent) {
	id, err := strconv.ParseInt(ev.Labels.Environment, 10, 64)
	if err != nil {
		return
	}
	s := &c.sleep
	s.mu.Lock()
	e := s.envs[id]
	known := e != nil && e.serverID == serverID
	s.mu.Unlock()
	if !known {
		return
	}
	if !c.isAsleep(id) && !c.isWaking(id) {
		if err := c.applyRoutes(ctx, serverID); err != nil {
			c.log.Warn("wake: apply routes again", "server", serverID, "err", err)
		}
		return
	}
	request := ev.Request
	if len(request) > 200 {
		request = strings.ToValidUTF8(request[:200], "")
	}
	c.goCounted("waking an environment for a node", func() { _ = c.wakeByID(id, request) })
}

func (c *Core) onLocal(envID int64) bool {
	s := &c.sleep
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.envs[envID]
	return e != nil && e.serverID == c.localID
}

func (c *Core) wakeByID(envID int64, request string) error {
	env, err := c.store.GetEnvironment(c.ctx, envID)
	if err != nil {
		return err
	}
	p, err := c.store.GetProject(c.ctx, env.ProjectID)
	if err != nil {
		return err
	}
	err = c.wake(c.ctx, envScope{p, env}, request)
	if err != nil {
		c.log.Warn("wake for a request", "environment", envID, "err", err)
	}
	return err
}

func (c *Core) isWaking(envID int64) bool { return c.wakingOp(envID) != nil }

func (c *Core) wakingOp(envID int64) *sleepOp {
	s := &c.sleep
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.envs[envID]; e != nil && e.op != nil && e.op.waking {
		return e.op
	}
	return nil
}

// SleepEnvironment puts an environment to sleep now (deploy scope: it
// takes the environment away from whoever uses it). Production
// environments never sleep.
func (c *Core) SleepEnvironment(ctx context.Context, a Actor, ref EnvRef) (apitypes.Environment, error) {
	es, err := c.envFor(ctx, a, ref, apitypes.ScopeDeploy, "putting an environment to sleep")
	if err != nil {
		return apitypes.Environment{}, err
	}
	err = c.putToSleep(ctx, es, a.Name)
	switch {
	case errors.Is(err, errAwakeAgain):

	case err != nil && CodeOf(err) != "":
		return apitypes.Environment{}, err
	case err != nil:
		return apitypes.Environment{}, errf(apitypes.CodeConflict, "%s is asleep, but a container didn't stop: %v; it is stopped again when the daemon restarts, or put it to sleep again", es, err)
	default:
		c.audit(ctx, a, "environment.sleep", &es.project, &es.env, es.String(), "put to sleep")
	}
	if es.env, err = c.store.GetEnvironment(ctx, es.env.ID); err != nil {
		return apitypes.Environment{}, err
	}
	return c.toEnv(ctx, a, es)
}

// WakeEnvironment wakes an asleep environment and returns once it is
// awake. Read scope: anyone who can see it can wake it by opening its
// address anyway.
func (c *Core) WakeEnvironment(ctx context.Context, a Actor, ref EnvRef) (apitypes.Environment, error) {
	es, err := c.envFor(ctx, a, ref, apitypes.ScopeRead, "waking an environment")
	if err != nil {
		return apitypes.Environment{}, err
	}
	was := es.env.AsleepAt != nil
	if err := c.wake(ctx, es, a.Name); err != nil {
		return apitypes.Environment{}, err
	}
	if was {
		c.audit(ctx, a, "environment.wake", &es.project, &es.env, es.String(), "woke it")
	}
	if es.env, err = c.store.GetEnvironment(ctx, es.env.ID); err != nil {
		return apitypes.Environment{}, err
	}
	return c.toEnv(ctx, a, es)
}

// SetEnvironmentSleep changes how long a non-production environment may
// go without requests before it sleeps (admin of the project); 0 turns
// sleeping on its own off. A preview's comes from its project's preview
// settings, and a change there overrides it.
func (c *Core) SetEnvironmentSleep(ctx context.Context, a Actor, ref EnvRef, req apitypes.SetSleepRequest) (apitypes.Environment, error) {
	es, err := c.envFor(ctx, a, ref, apitypes.ScopeAdmin, "changing when an environment sleeps")
	if err != nil {
		return apitypes.Environment{}, err
	}
	if err := validSleepAfter(req.AfterMinutes); err != nil {
		return apitypes.Environment{}, err
	}
	if req.AfterMinutes > 0 {
		if err := c.sleepable(es); err != nil {
			return apitypes.Environment{}, err
		}
	}
	e, err := c.store.SetEnvironmentSleepAfter(ctx, store.SetEnvironmentSleepAfterParams{SleepAfterMinutes: int64(req.AfterMinutes), ID: es.env.ID})
	if err != nil {
		return apitypes.Environment{}, err
	}
	es.env = e
	c.reloadSleep(ctx)
	summary := fmt.Sprintf("sleeps after %d minutes without requests", req.AfterMinutes)
	if req.AfterMinutes == 0 {
		summary = "doesn't sleep on its own"
	}
	c.audit(ctx, a, "environment.sleep_settings", &es.project, &es.env, es.String(), summary)
	c.publishSleep(es, c.envSleepState(e))
	return c.toEnv(ctx, a, es)
}

func (c *Core) envSleepState(e store.Environment) apitypes.SleepState {
	if sl := c.envSleep(e); sl != nil {
		return sl.State
	}
	return apitypes.SleepAwake
}

func validSleepAfter(m int) error {
	if m != 0 && (m < apitypes.SleepAfterMin || m > apitypes.SleepAfterMax) {
		return invalid("an environment sleeps after %d to %d minutes without requests, or 0 for never; not %d", apitypes.SleepAfterMin, apitypes.SleepAfterMax, m)
	}
	return nil
}
