package core

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

type storedStatus struct {
	apitypes.ServiceStatus
	set uint64
}

func (c *Core) getStatus(serviceID int64) apitypes.ServiceStatus {
	c.statusMu.Lock()
	defer c.statusMu.Unlock()
	if s, ok := c.status[serviceID]; ok {
		return s.ServiceStatus
	}
	return apitypes.ServiceStatus{State: apitypes.ServiceNone}
}

type serverLink struct {
	name     string
	status   apitypes.ServerStatus
	updating bool
}

func (c *Core) linkOf(ctx context.Context, a Actor, serverID int64) serverLink {
	if c.online(serverID) {
		return serverLink{status: apitypes.ServerOnline, updating: c.updates.Updating(serverID)}
	}
	s, err := c.store.GetServer(ctx, serverID)
	if err != nil {
		return serverLink{status: apitypes.ServerOffline}
	}
	return c.linkOfServer(a, s)
}

func (c *Core) linkOfServer(a Actor, s store.Server) serverLink {
	return serverLink{name: a.serverName(s.Name), status: c.serverStatus(s), updating: c.updates.Updating(s.ID)}
}

func (l serverLink) mark(s apitypes.ServiceStatus) apitypes.ServiceStatus {
	if l.status != apitypes.ServerOnline {
		s.ServerOffline, s.Server, s.ServerStatus, s.ServerUpdating = true, l.name, l.status, l.updating
	}
	return s
}

// serverLinkChanged tells the members of every environment on a server
// that its link or update changed, so their pages stop (or start) showing
// what the server last reported.
func (c *Core) serverLinkChanged(ctx context.Context, serverID int64) {
	srv, err := c.store.GetServer(ctx, serverID)
	if err != nil {
		return
	}
	envs, err := c.store.ListServerEnvironments(ctx, serverID)
	if err != nil {
		c.log.Warn("publish a server's link", "server", srv.Name, "err", err)
		return
	}
	l := c.linkOfServer(System, srv)
	link := &apitypes.ServerLink{Status: l.status, Updating: l.updating}
	for _, e := range envs {
		c.bus.publish(busEvent{orgID: e.OrgID, projectID: e.ProjectID, envID: e.ID, ev: apitypes.Event{
			Type: apitypes.EventServerLink, Project: e.ProjectName, Environment: e.Name, ServerLink: link,
		}})
	}
}

func (c *Core) setStatus(ss svcScope, s apitypes.ServiceStatus) {
	c.statusMu.Lock()
	prev, had := c.status[ss.svc.ID]
	changed := !had || !sameStatus(prev.ServiceStatus, s)
	t := now()
	s.UpdatedAt = &t
	c.statusSets++
	c.status[ss.svc.ID] = storedStatus{s, c.statusSets}
	c.statusMu.Unlock()
	if changed {
		c.publish(ss, apitypes.Event{Type: apitypes.EventServiceStatus, ServiceStatus: &s})
	}
}

func sameStatus(a, b apitypes.ServiceStatus) bool {
	if (a.StartedAt == nil) != (b.StartedAt == nil) || a.StartedAt != nil && !a.StartedAt.Equal(*b.StartedAt) {
		return false
	}
	a.UpdatedAt, b.UpdatedAt, a.StartedAt, b.StartedAt = nil, nil, nil, nil
	return a == b
}

func (c *Core) changeStatus(ss svcScope, fn func(*apitypes.ServiceStatus)) {
	c.changeStatusSince(ss, math.MaxUint64, fn)
}

func (c *Core) statusClock() uint64 {
	c.statusMu.Lock()
	defer c.statusMu.Unlock()
	return c.statusSets
}

func (c *Core) changeStatusSince(ss svcScope, since uint64, fn func(*apitypes.ServiceStatus)) bool {
	c.statusMu.Lock()
	cur, ok := c.status[ss.svc.ID]
	if ok && cur.set > since {
		c.statusMu.Unlock()
		return false
	}
	s := cur.ServiceStatus
	if !ok {
		s = apitypes.ServiceStatus{State: apitypes.ServiceNone}
	}
	fn(&s)
	if ok && sameStatus(s, cur.ServiceStatus) {
		c.statusMu.Unlock()
		return true
	}
	t := now()
	s.UpdatedAt = &t
	c.statusSets++
	c.status[ss.svc.ID] = storedStatus{s, c.statusSets}
	c.statusMu.Unlock()
	c.publish(ss, apitypes.Event{Type: apitypes.EventServiceStatus, ServiceStatus: &s})
	return true
}

func statusOf(ct node.Container) apitypes.ServiceStatus {
	s := apitypes.ServiceStatus{RestartCount: ct.RestartCount, OOMKilled: ct.OOMKilled, ExitCode: ct.ExitCode, Health: apitypes.HealthState(ct.Health)}
	switch ct.State {
	case node.StateRunning, node.StatePaused:
		// Dock pauses a service only while a snapshot copies its volumes
		// (ADR 0047): seconds, with its connections kept.
		s.State, s.StartedAt = apitypes.ServiceRunning, startedAt(ct)
	case node.StateRestarting:
		s.State = apitypes.ServiceRestarting
	case node.StateExited, node.StateDead:
		s.State = apitypes.ServiceCrashed
	default:
		// Created or paused: it serves nothing, and Dock didn't stop it
		// (ServiceStopped is a service stopped on purpose, ADR 0050).
		s.State = apitypes.ServiceNone
	}
	return s
}

func startedAt(ct node.Container) *time.Time {
	if ct.StartedAt.IsZero() {
		return nil
	}
	t := ct.StartedAt
	return &t
}

func (c *Core) memoryLimitMB(rel store.Release) int {
	cfg, err := c.openConfig(rel)
	if err != nil {
		return 0
	}
	return cfg.MemoryMB
}

func (c *Core) scopeOf(ctx context.Context, serviceID int64) (svcScope, error) {
	s, err := c.store.GetService(ctx, serviceID)
	if err != nil {
		return svcScope{}, err
	}
	e, err := c.store.GetEnvironment(ctx, s.EnvironmentID)
	if err != nil {
		return svcScope{}, err
	}
	p, err := c.store.GetProject(ctx, e.ProjectID)
	if err != nil {
		return svcScope{}, err
	}
	return svcScope{envScope{p, e}, s}, nil
}

func (c *Core) watchRuntime(events <-chan node.ContainerEvent) {
	defer c.wg.Done()
	for ev := range events {
		c.containerEvent(c.ctx, c.localID, ev)
	}
}

func (c *Core) containerEvent(ctx context.Context, serverID int64, ev node.ContainerEvent) {
	defer recovered(c.log, "handling a container event")
	c.onContainerEvent(ctx, serverID, ev)
}

func (c *Core) foreign(l node.Labels) bool {
	return l.ControlPlane != "" && l.ControlPlane != c.install
}

func (c *Core) onContainerEvent(ctx context.Context, serverID int64, ev node.ContainerEvent) {
	if c.foreign(ev.Labels) {
		return
	}
	if ev.Role == node.RoleSidecar {
		// A database's WAL archiver, not an app (ADR 0093).
		c.pitr.ArchiverEvent(ctx, serverID, ev)
		return
	}
	if ev.Action == node.ActionWake {
		// No container's: a node's wake check (ADR 0070).
		c.wakeFromNode(ctx, serverID, ev)
		return
	}
	c.drainContainerEvent(serverID, ev)
	own := c.ownRemoval(ev)
	since := c.statusClock()
	rel, ss, ok := c.eventTarget(ctx, serverID, ev)
	if !ok {
		return
	}
	if ev.Action == "die" || ev.Action == "destroy" {

		c.panel.Forget(ss.svc.ID)
	}
	if own || !followsRelease(rel, ss) {
		return
	}

	change := func(fn func(*apitypes.ServiceStatus)) {
		for !c.ofEarlierRun(ctx, ss, ev) && !c.changeStatusSince(ss, since, fn) {
			since = c.statusClock()
			if rel, ss, ok = c.eventTarget(ctx, serverID, ev); !ok || !followsRelease(rel, ss) {
				return
			}
		}
	}
	now := time.Now()
	if (ev.Action == "die" || ev.Action == "start" || ev.Action == "restart") && c.health.ownEvent(ev, now) {

		if ev.Action == "restart" {
			return
		}
		change(func(s *apitypes.ServiceStatus) {
			if ev.Action == "die" {
				s.State, s.StartedAt = apitypes.ServiceRestarting, nil
				return
			}
			started(s, ev)
			if s.Health != "" {
				s.Health = apitypes.HealthStarting
			}
		})
		return
	}
	var restarts, limitMB int
	switch ev.Action {
	case "start", "restart", "die", "destroy":
	case "health_status":
		restarts = c.onHealth(ss, ev.ContainerID, ev.Health, now)
	case "oom":
		limitMB = c.memoryLimitMB(rel)
	default:
		return
	}
	change(func(s *apitypes.ServiceStatus) {
		switch ev.Action {
		case "start", "restart":
			if s.State == apitypes.ServiceCrashed || s.State == apitypes.ServiceRestarting || ev.Action == "restart" {
				s.RestartCount++
			}
			started(s, ev)
			if ev.Action == "start" && s.Health != "" {
				s.Health = apitypes.HealthStarting
			}
		case "health_status":
			s.Health, s.HealthRestarts = apitypes.HealthState(ev.Health), restarts
		case "die":
			s.State, s.ExitCode, s.StartedAt = apitypes.ServiceCrashed, ev.ExitCode, nil
		case "oom":
			s.OOMKilled, s.MemoryLimitMB = true, limitMB
		case "destroy":
			// Not ServiceStopped: that is a service stopped on purpose
			// (ADR 0050).
			s.State, s.StartedAt = apitypes.ServiceNone, nil
		}
	})
	if ev.Action == "destroy" {
		c.drift(ctx, &ss, fmt.Sprintf("container of active release %d of %s was removed outside the platform", rel.Number, ss))
	}
}

func (c *Core) eventTarget(ctx context.Context, serverID int64, ev node.ContainerEvent) (store.Release, svcScope, bool) {
	id, err := strconv.ParseInt(ev.Labels.Release, 10, 64)
	if err != nil {
		return store.Release{}, svcScope{}, false
	}
	rel, err := c.store.GetRelease(ctx, id)
	if err != nil || rel.ContainerID == "" || rel.ContainerID != ev.ContainerID {
		return store.Release{}, svcScope{}, false
	}
	ss, err := c.scopeOf(ctx, rel.ServiceID)
	if err != nil || ss.env.ServerID != serverID {
		return store.Release{}, svcScope{}, false
	}
	return rel, ss, true
}

// followsRelease reports whether a release's container events set its
// service's status: it is the active release, the service isn't stopped
// on purpose (ADR 0050) and its environment doesn't sleep or wake
// (sleep.go), which set the status themselves.
func followsRelease(rel store.Release, ss svcScope) bool {
	return rel.Status == string(apitypes.ReleaseActive) && ss.svc.StoppedAt == nil && ss.env.AsleepAt == nil
}

// ofEarlierRun reports whether ev is from before the run ss's status
// describes. A container keeps its ID when it sleeps and wakes, so the die
// of its sleep can arrive once it runs again. A server's clock can be set
// back, so an event that looks old counts as such only while the container
// is still in that run; a destroyed one has no later run.
func (c *Core) ofEarlierRun(ctx context.Context, ss svcScope, ev node.ContainerEvent) bool {
	c.statusMu.Lock()
	started := c.status[ss.svc.ID].StartedAt
	c.statusMu.Unlock()
	if ev.Action == "destroy" || ev.Time.IsZero() || started == nil || !ev.Time.Before(*started) {
		return false
	}
	ct, err := c.runtime(ss.env.ServerID).Inspect(ctx, ev.ContainerID)
	return err == nil && ct.State == node.StateRunning && ct.StartedAt.Equal(*started)
}

func started(s *apitypes.ServiceStatus, ev node.ContainerEvent) {
	if s.State != apitypes.ServiceRunning || s.StartedAt == nil {
		t := ev.Time
		if t.IsZero() {
			t = time.Now()
		}
		s.StartedAt = &t
	}
	s.State = apitypes.ServiceRunning
}

func (c *Core) recover(ctx context.Context) error {
	inflight, err := c.store.ListInFlightReleases(ctx)
	if err != nil {
		return err
	}
	for _, r := range inflight {
		ss, err := c.scopeOf(ctx, r.ServiceID)
		if err != nil {
			return err
		}
		msg := "daemon restarted during deploy"
		err = c.store.Tx(ctx, func(q *store.Queries) error {
			if err := q.FailRelease(ctx, store.FailReleaseParams{Error: msg, ErrorCode: string(apitypes.CodeDeployFailed), FinishedAt: new(now()), ID: r.ID}); err != nil {
				return err
			}
			return q.AddEnsureRunning(ctx, r.ServiceID)
		})
		if err != nil {
			return err
		}
		c.releaseEvent(ctx, ss, r, fmt.Sprintf("Release %d failed: %s", r.Number, msg))
		c.restage(ctx, ss, r, "failed ("+msg+")")
		c.gitDeployInterrupted(ctx, ss, r, msg)
	}
	return c.startInterrupted(ctx, c.localID, c.rt)
}

func (c *Core) ensureLater(ctx context.Context, serviceID int64) {
	if err := c.store.AddEnsureRunning(ctx, serviceID); err != nil {
		c.log.Error("record release to start again", "service", serviceID, "err", err)
	}
}

func (c *Core) startInterrupted(ctx context.Context, serverID int64, rt node.Runtime) error {
	blocked, err := c.sweepRetired(ctx, serverID, rt)
	if err != nil {
		return err
	}
	ids, err := c.store.ListEnsureRunning(ctx, serverID)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if blocked[id] {
			continue
		}
		if err := c.startInterruptedService(ctx, id); err != nil {
			return err
		}
	}
	return nil
}

func (c *Core) startInterruptedService(ctx context.Context, id int64) error {
	release, ok := c.volumes.TryHoldStart(id)
	if !ok {
		c.goCounted("starting an interrupted service once its start hold ends", func() {
			release, ok := c.volumes.HoldStart(c.ctx, id)
			if !ok {
				return
			}
			defer release()
			if ss, err := c.scopeOf(c.ctx, id); err == nil {
				c.finishInterrupted(c.ctx, ss)
			}
		})
		return nil
	}
	defer release()
	return c.startInterruptedHeld(ctx, id)
}

func (c *Core) finishInterrupted(ctx context.Context, ss svcScope) {
	ids, err := c.store.ListEnsureRunning(ctx, ss.env.ServerID)
	if err != nil || !slices.Contains(ids, ss.svc.ID) {
		return
	}
	if err := c.startInterruptedHeld(ctx, ss.svc.ID); err != nil {
		c.log.Error("start an interrupted service again", "service", ss.String(), "err", err)
	}
}

func (c *Core) leftToDeploy(ctx context.Context, ss svcScope) bool {
	ids, err := c.store.ListEnsureRunning(ctx, ss.env.ServerID)
	if err != nil || !slices.Contains(ids, ss.svc.ID) {
		return false
	}
	_, err = c.store.GetOpenEnvironmentMove(ctx, ss.env.ID)
	return store.IsNotFound(err)
}

func (c *Core) startInterruptedHeld(ctx context.Context, id int64) error {
	if _, err := c.store.GetInFlightRelease(ctx, id); err == nil {

		return nil
	}
	ss, err := c.scopeOf(ctx, id)
	if err != nil {
		return err
	}
	if _, err := c.store.GetOpenEnvironmentMove(ctx, ss.env.ID); err == nil {

		return nil
	} else if !store.IsNotFound(err) {
		return err
	}
	if c.volumes.RestoreWriting(ss.public(), "start it") != nil {

		return nil
	}
	active, err := c.store.GetActiveRelease(ctx, id)
	switch {
	case err == nil:
		if isOffline(c.ensureRunning(ctx, ss, active)) {
			return nil
		}
	case !store.IsNotFound(err):
		return err
	}

	return c.store.DeleteEnsureRunning(ctx, id)
}

func (c *Core) sweepRetired(ctx context.Context, serverID int64, rt node.Runtime) (blocked map[int64]bool, err error) {
	ctrs, err := rt.List(ctx)
	if err != nil {
		return nil, err
	}
	byRelease := map[int64][]node.Container{}
	for _, ct := range ctrs {
		if c.foreign(ct.Labels) {
			continue
		}
		if id, err := strconv.ParseInt(ct.Labels.Release, 10, 64); err == nil {
			byRelease[id] = append(byRelease[id], ct)
		}
	}
	blocked = map[int64]bool{}
	remaining := map[int64]bool{}
	for id, cs := range byRelease {
		rel, err := c.store.GetRelease(ctx, id)
		if store.IsNotFound(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		why := rel.Status
		switch rel.Status {
		case string(apitypes.ReleaseFailed), string(apitypes.ReleaseSuperseded):
		case string(apitypes.ReleaseActive):
			// A stopped service's (ADR 0050), when its stop couldn't remove
			// the container, e.g. on a server that went offline.
			svc, err := c.store.GetService(ctx, rel.ServiceID)
			if err != nil {
				return nil, err
			}
			if svc.StoppedAt == nil {
				continue
			}
			why = "service stopped"
		default:
			continue
		}
		remaining[id] = true
		ss, err := c.scopeOf(ctx, rel.ServiceID)
		if err != nil {
			return nil, err
		}
		want := c.labels(ss, rel.ID)
		if ss.env.ServerID != serverID || slices.ContainsFunc(cs, func(ct node.Container) bool { return !ct.Labels.Matches(want) }) {
			continue
		}
		c.releaseEvent(ctx, ss, rel, fmt.Sprintf("Removing leftover container of release %d (%s)", rel.Number, why))
		opts := keepData
		if rel.Status == string(apitypes.ReleaseFailed) {
			opts = node.RemoveOptions{}
		}
		if err := c.removeContainers(ctx, ss.env.ServerID, cs, opts); err != nil {
			c.drift(ctx, &ss, fmt.Sprintf("could not remove leftover container of release %d of %s: %v", rel.Number, ss, err))
			blocked[ss.svc.ID] = true
			continue
		}
		remaining[id] = false
		if rel.Status == string(apitypes.ReleaseActive) {
			c.forgetContainer(ctx, rel.ID)
		}
	}
	holders, err := c.store.ListRetiredPortHolders(ctx, serverID)
	if err != nil {
		return nil, err
	}
	for _, id := range holders {
		if !remaining[id] {
			c.freePort(ctx, id)
		}
	}
	return blocked, nil
}

// ensureRunning makes sure an active release has a running container:
// one started just before a crash is adopted, a stopped or missing one is
// replaced (after an interrupted stateful recreate). A failure to start it
// is reported as drift; isOffline(err) says the server couldn't be
// reached. A service stopped on purpose (ADR 0050) is left alone, and so
// is one whose environment is asleep (its wake starts it).
func (c *Core) ensureRunning(ctx context.Context, ss svcScope, active store.Release) error {
	if ss.svc.StoppedAt != nil || ss.env.AsleepAt != nil {
		return nil
	}
	rt := c.runtime(ss.env.ServerID)
	ctrs, err := rt.List(ctx)
	if err != nil {
		c.log.Warn("list containers", "err", err)
		return err
	}
	if err := c.startActive(ctx, ss, active, ctrs); err != nil {
		c.drift(ctx, &ss, fmt.Sprintf("could not start release %d of %s again: %v", active.Number, ss, err))
		return err
	}
	return nil
}

func (c *Core) startActive(ctx context.Context, ss svcScope, active store.Release, ctrs []node.Container) error {
	var stopped []node.Container
	for _, ct := range c.ofRelease(ctrs, ss, active.ID) {
		if ct.State != node.StateRunning && ct.State != node.StateRestarting {
			stopped = append(stopped, ct)
			continue
		}
		if ct.ID != active.ContainerID {
			if err := c.store.SetReleaseContainer(ctx, store.SetReleaseContainerParams{ContainerID: ct.ID, ID: active.ID}); err != nil {
				c.log.Error("adopt container", "release", active.ID, "err", err)
			}
		}
		return nil
	}
	if err := c.removeContainers(ctx, ss.env.ServerID, stopped, keepData); err != nil {
		return err
	}
	c.releaseEvent(ctx, ss, active, fmt.Sprintf("Starting release %d again", active.Number))
	return c.restartRelease(ctx, ss, active)
}

// adoptContainer is a service's status as ct, its active release's
// container, is now, with its health handled as an event of it would be: for
// when its events weren't followed. The caller sets the status.
func (c *Core) adoptContainer(ss svcScope, rel store.Release, ct node.Container) apitypes.ServiceStatus {
	s := statusOf(ct)
	if s.OOMKilled {
		s.MemoryLimitMB = c.memoryLimitMB(rel)
	}
	s.HealthRestarts = c.health.restarts(ss.svc.ID, ct.ID)
	if ct.State == node.StateRunning && ct.Health != "" {
		c.onHealth(ss, ct.ID, ct.Health, time.Now())
	}
	return s
}

func (c *Core) reconcileServer(ctx context.Context, serverID int64, rt node.Runtime, report bool) error {
	ctrs, err := rt.List(ctx)
	if err != nil {
		return err
	}
	byID := map[string]node.Container{}
	for _, ct := range ctrs {
		byID[ct.ID] = ct
	}
	actives, err := c.store.ListActiveReleases(ctx)
	if err != nil {
		return err
	}
	activeIDs := map[string]bool{}
	for _, r := range actives {
		activeIDs[strconv.FormatInt(r.ID, 10)] = true
		ss, err := c.scopeOf(ctx, r.ServiceID)
		if err != nil {
			return err
		}
		if ss.env.ServerID != serverID {
			continue
		}
		if ss.svc.StoppedAt != nil {
			// Stopped on purpose (ADR 0050): no container is expected.
			c.setStatus(ss, apitypes.ServiceStatus{State: apitypes.ServiceStopped})
			continue
		}
		if ss.env.AsleepAt != nil {

			c.setStatus(ss, apitypes.ServiceStatus{State: apitypes.ServiceAsleep})
			continue
		}
		ct, ok := byID[r.ContainerID]
		if !ok {
			c.setStatus(ss, apitypes.ServiceStatus{State: apitypes.ServiceNone})
			if report {
				c.drift(ctx, &ss, fmt.Sprintf("container of active release %d of %s is missing; redeploy or roll back to start it", r.Number, ss))
			}
			continue
		}
		c.setStatus(ss, c.adoptContainer(ss, r, ct))
	}
	if !report {
		return nil
	}
	inflight, err := c.store.ListInFlightReleases(ctx)
	if err != nil {
		return err
	}
	for _, r := range inflight {
		activeIDs[strconv.FormatInt(r.ID, 10)] = true
	}

	var stray []string
	n := 0
	for _, ct := range ctrs {
		if !activeIDs[ct.Labels.Release] && !c.foreign(ct.Labels) {
			if n++; len(stray) < maxStrayNamed {
				stray = append(stray, fmt.Sprintf("%.64s (%.12s)", ct.Name, ct.ID))
			}
		}
	}
	switch {
	case n == 1:
		c.drift(ctx, nil, fmt.Sprintf("container %s is not part of any active release; leaving it alone", stray[0]))
	case n > 1:
		more := ""
		if n > len(stray) {
			more = fmt.Sprintf(" and %d more", n-len(stray))
		}
		c.drift(ctx, nil, fmt.Sprintf("%d containers are not part of any active release; leaving them alone: %s%s", n, strings.Join(stray, ", "), more))
	}
	return nil
}

const maxStrayNamed = 10

func (c *Core) drift(ctx context.Context, ss *svcScope, msg string) {
	c.log.Warn("drift: " + msg)
	ev := apitypes.Event{Type: apitypes.EventDrift, Message: msg}
	if ss == nil {
		c.audit(ctx, System, "reconcile.drift", nil, nil, "runtime", msg)
		c.bus.publish(busEvent{ev: ev})
		return
	}
	c.audit(ctx, System, "reconcile.drift", &ss.project, &ss.env, ss.String(), msg)
	c.publish(*ss, ev)
}
