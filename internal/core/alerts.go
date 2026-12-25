package core

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/alerts"
	"github.com/NordTempo/tempoDock/internal/core/outgoing"
	"github.com/NordTempo/tempoDock/internal/core/perms"
	"github.com/NordTempo/tempoDock/internal/core/vulns"
	"github.com/NordTempo/tempoDock/internal/egress"
	"github.com/NordTempo/tempoDock/internal/mail"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Alerts (ADR 0020): what raises them and where they are sent. The
// alerts package keeps the open ones (c.alerting); the engine here turns
// what the daemon already observes into its signals. Events on the bus
// raise and resolve most of them as they happen (a release failed or went
// live, a container restarted, a domain's certificate failed, a server
// came back); the statistics tick adds what needs a clock (disk use, a
// server offline for minutes, a crash loop that calmed down, reminders).
// Nothing polls: between events and ticks the engine's goroutine sleeps
// on its bus subscription. Changes go to the channels (c.channels).

type alertEngine struct {
	mu sync.Mutex

	mailTested map[int64]time.Time

	sub *subscription

	restarts map[string]*restartLog

	failed map[string]int64

	offline map[int64]time.Time

	hot map[string]time.Time
	// diagnosing marks a crash loop whose diagnosis (ADR 0071) is being
	// captured, before its alert opens; c.alerting keeps the cause while
	// the alert is open. Bounded by services.
	diagnosing map[string]bool

	started time.Time

	expoURL string
	// client posts to the platform's channels (newChannelClient), never
	// to addresses guard refuses; orgClient to orgs' channels and status
	// page hooks, never to what orgGuard refuses, which also keeps
	// private addresses out (ADR 0062).
	client, orgClient *http.Client
	guard, orgGuard   egress.Guard
}

func (c *Core) diagnosedAlert(s alerts.Signal, kind apitypes.DiagnosisKind) {
	defer c.wg.Done()
	ctx := c.ctx
	var ref *apitypes.DiagnosisRef
	ss, err := c.scopeOf(ctx, s.ServiceID)
	if err == nil {
		ref = c.diagnoseRunning(ctx, ss, kind)
	}
	e := c.alerts
	e.mu.Lock()
	delete(e.diagnosing, s.Key)

	still := e.restarts[strings.TrimPrefix(s.Key, "crash:")] != nil
	if ref != nil && still {
		c.alerting.SetCause(s.Key, c.causeOf(ss, ref))
	}
	e.mu.Unlock()
	if still && ctx.Err() == nil {
		c.alerting.Raise(ctx, s, time.Now())
	}
}

func (c *Core) causeOf(ss svcScope, ref *apitypes.DiagnosisRef) alerts.Cause {
	cs := alerts.Cause{Command: fmt.Sprintf("dock diagnose %s", svcFlags(ss.project.Name, ss.env.Name, ss.svc.Name))}
	if ref.Rule != "" {
		cs.Summary = ref.Summary
	}
	if rel, err := c.store.GetActiveRelease(c.ctx, ss.svc.ID); err == nil {
		cs.Release = rel.Number
	}
	return cs
}

type restartLog struct {
	count int
	times []time.Time
}

func newAlertEngine(allow []netip.Prefix) *alertEngine {
	e := &alertEngine{
		restarts: map[string]*restartLog{}, failed: map[string]int64{}, offline: map[int64]time.Time{}, hot: map[string]time.Time{},
		diagnosing: map[string]bool{},
		expoURL:    defaultExpoURL,
	}
	e.guard.What = "alerts"
	e.orgGuard.What, e.orgGuard.Private, e.orgGuard.Allow = "alerts", true, allow
	e.client, e.orgClient = newChannelClient(&e.guard), newChannelClient(&e.orgGuard)
	return e
}

// startAlerts moves email channels onto Dock's email server (ADR 0079),
// makes the channel copies migration 0070 asked for, brings deploy and
// domain alerts in line with the DB (they may have changed while the daemon
// was down) and starts following the bus. Start calls it after recovery,
// which already raises and resolves alerts: Start loads them first.
func (c *Core) startAlerts(ctx context.Context) error {
	if err := c.moveEmailChannels(ctx); err != nil {
		return fmt.Errorf("move email channels onto Dock's email: %w", err)
	}
	if err := c.copyPlatformChannels(ctx); err != nil {
		return err
	}
	e := c.alerts
	e.mu.Lock()
	e.started = time.Now()
	e.mu.Unlock()
	sub := c.bus.subscribe(func(ev busEvent) bool {
		return ev.alert != nil || alertEventTypes[ev.ev.Type]
	})
	e.mu.Lock()
	e.sub = sub
	e.mu.Unlock()
	c.reconcileAlerts(ctx, time.Now())
	c.wg.Add(1)
	c.goCaught("watching for alerts", func() { c.watchAlerts(sub) })
	return nil
}

var alertEventTypes = map[apitypes.EventType]bool{
	apitypes.EventRelease: true, apitypes.EventServiceStatus: true, apitypes.EventDomain: true, apitypes.EventServer: true,
}

func (c *Core) watchAlerts(sub *subscription) {
	defer c.wg.Done()
	defer sub.close()
	for {
		select {
		case <-c.ctx.Done():
			return
		case ev := <-sub.ch:
			if ev.barrier != nil {
				close(ev.barrier)
				continue
			}
			c.alertEvent(sub, ev)
		}
	}
}

func (c *Core) alertEvent(sub *subscription, ev LiveEvent) {
	defer recovered(c.log, "applying an event to the alerts")
	if sub.takeLagged() {
		c.reconcileAlerts(c.ctx, time.Now())
	}
	c.onAlertEvent(c.ctx, ev, time.Now())
}

func (c *Core) alertsHandled(ctx context.Context) bool {
	e := c.alerts
	e.mu.Lock()
	sub := e.sub
	e.mu.Unlock()
	if sub == nil {
		return false
	}
	done := make(chan struct{})
	select {
	case sub.ch <- LiveEvent{&liveEvent{barrier: done}}:
	case <-ctx.Done():
		return false
	}
	select {
	case <-done:
		return true
	case <-ctx.Done():
		return false
	}
}

func serviceKey(project, env, service string) string { return project + "/" + env + "/" + service }

func alertServiceKey(id int64, project, env, service string) string {
	if id != 0 {
		return "service:" + strconv.FormatInt(id, 10)
	}
	return serviceKey(project, env, service)
}

func (c *Core) onAlertEvent(ctx context.Context, ev LiveEvent, now time.Time) {
	if s := ev.signal; s != nil {
		c.alerting.Apply(ctx, *s, now)
	}
	svc := alertServiceKey(ev.serviceID, ev.Project, ev.Environment, ev.Service)
	switch ev.Type {
	case apitypes.EventRelease:
		r := ev.Release
		if r == nil {
			return
		}
		switch r.Status {
		case apitypes.ReleaseFailed:
			c.alerts.mu.Lock()
			c.alerts.failed[svc] = max(c.alerts.failed[svc], r.Number)
			c.alerts.mu.Unlock()
			cause := ""
			if d := r.Diagnosis; d != nil && d.Rule != "" {
				cause = d.Summary
			}
			s := deployFailed(ev.Project, ev.Environment, ev.Service, r.Number, r.Error, cause, ev.serviceID, c.releaseServes(ctx, ev.serviceID))
			s.ProjectID = ev.projectID
			c.alerting.Raise(ctx, s, now)
		case apitypes.ReleaseActive:

			c.alerts.mu.Lock()
			stale := r.Number < c.alerts.failed[svc]
			if !stale {
				delete(c.alerts.failed, svc)
			}
			c.alerts.mu.Unlock()
			if !stale {
				c.alerting.Resolve(ctx, "deploy:"+svc, now)
			}
			c.alerting.Resolve(ctx, "crash:"+svc, now)

			c.alerts.mu.Lock()
			delete(c.alerts.restarts, svc)
			c.alerts.mu.Unlock()
		default:
		}
	case apitypes.EventServiceStatus:
		if st := ev.ServiceStatus; st != nil {
			c.onServiceStatus(ctx, ev, svc, *st, now)
		}
	case apitypes.EventDomain:
		d := ev.Domain
		if d == nil {
			return
		}
		switch {
		case ev.Message == "removed" || d.Status == apitypes.DomainActive || d.Private:
			c.alerting.Resolve(ctx, "domain:"+d.Hostname, now)
		case d.Status == apitypes.DomainError:
			s := domainError(ev.Project, ev.Environment, ev.Service, d.Hostname, d.StatusReason)
			s.ProjectID, s.ServiceID = ev.projectID, ev.serviceID
			c.alerting.Raise(ctx, s, now)
		}
	case apitypes.EventServer:
		s := ev.Server
		if s == nil {
			return
		}
		id := strconv.FormatInt(s.ID, 10)
		if ev.Message == "removed" {
			for _, k := range []string{"disk:", "memory:", "cpu:", "update:", "firewall:", "hostchecks:"} {
				c.alerting.Resolve(ctx, k+id, now)
			}
			c.alerts.mu.Lock()
			delete(c.alerts.hot, "memory:"+id)
			delete(c.alerts.hot, "cpu:"+id)
			c.alerts.mu.Unlock()
		}
		if ev.Message == "removed" || s.Status == apitypes.ServerOnline || s.Status == apitypes.ServerRevoked {

			if s.Status == apitypes.ServerOnline && ev.Message != "removed" {
				c.alerting.Resolve(ctx, "server:"+id, now)
			} else {
				c.alerting.ResolveNow(ctx, "server:"+id, now)
			}
			c.alerts.mu.Lock()
			delete(c.alerts.offline, s.ID)
			c.alerts.mu.Unlock()
		}
	default:
	}
}

// deployFailed is the alert for a service whose newest release failed;
// cause is its diagnosis's likely cause (ADR 0071), empty when none;
// serving says an earlier release is active, the one a failed deploy
// leaves serving (releaseServes).
func deployFailed(project, env, service string, number int64, reason, cause string, serviceID int64, serving bool) alerts.Signal {
	svc := serviceKey(project, env, service)
	msg := fmt.Sprintf("Release %d failed: %s. The release before it keeps serving.", number, reason)
	if !serving {
		msg = fmt.Sprintf("Release %d failed: %s. Nothing served before it, so the service has no running release.", number, reason)
	}
	cmd := fmt.Sprintf("dock release show %d %s", number, svcFlags(project, env, service))
	if cause != "" {
		msg += " Likely cause: " + cause + "."
		cmd = fmt.Sprintf("dock diagnose -r %d %s", number, svcFlags(project, env, service))
	}
	return alerts.Signal{
		Key: "deploy:" + alertServiceKey(serviceID, project, env, service), ServiceID: serviceID, Kind: apitypes.AlertDeployFailed, Severity: apitypes.SeverityWarning,
		Title:   "Deploy of " + svc + " failed",
		Message: msg,
		Command: cmd,
		Target:  &apitypes.AlertTarget{Release: number},
		Project: project, Environment: env, Service: service,
	}
}

func (c *Core) releaseServes(ctx context.Context, serviceID int64) bool {
	if serviceID == 0 {
		return false
	}
	_, err := c.store.GetActiveRelease(ctx, serviceID)
	return err == nil
}

func backupFailed(project, env, service string, id int64, reason string, serviceID int64) alerts.Signal {
	svc := serviceKey(project, env, service)
	return alerts.Signal{
		Key: "backup:" + alertServiceKey(serviceID, project, env, service), ServiceID: serviceID, Kind: apitypes.AlertBackupFailed, Severity: apitypes.SeverityWarning,
		Title:   "Backup of " + svc + " failed",
		Message: fmt.Sprintf("Backup %d failed: %s.", id, strings.TrimRight(strings.TrimSpace(reason), ".:; ")),
		Command: fmt.Sprintf("dock backup log %d %s", id, svcFlags(project, env, service)),
		Target:  &apitypes.AlertTarget{Backup: id},
		Project: project, Environment: env, Service: service,
	}
}

func domainError(project, env, service, hostname, reason string) alerts.Signal {
	return alerts.Signal{
		Key: "domain:" + hostname, Kind: apitypes.AlertDomain, Severity: apitypes.SeverityWarning,
		Title: "No certificate for " + hostname, Message: reason,
		Project: project, Environment: env, Service: service,
	}
}

func noContainer(s apitypes.ServiceState) bool {
	return s == apitypes.ServiceNone || s == apitypes.ServiceStopped || s == apitypes.ServiceAsleep
}

// onServiceStatus counts a service's restarts and raises a crash loop
// alert when [alerts] crash_loop_restarts fall within crash_loop_minutes.
// A service without a container (nothing deployed, archived, stopped
// on purpose, ADR 0050, or asleep) resolves it at once, without settling.
func (c *Core) onServiceStatus(ctx context.Context, ev LiveEvent, svc string, st apitypes.ServiceStatus, now time.Time) {
	if noContainer(st.State) {
		c.alerts.mu.Lock()
		delete(c.alerts.restarts, svc)
		c.alerts.mu.Unlock()
		c.alerting.ResolveNow(ctx, "crash:"+svc, now)

		if s := c.getStatus(ev.serviceID).State; ev.serviceID != 0 && noContainer(s) {
			c.alerting.ResolveNow(ctx, "health:"+svc, now)
			c.health.forget(ev.serviceID)
		}
		return
	}
	cfg := c.cfg.Alerts
	window := time.Duration(cfg.CrashLoopMinutes) * time.Minute
	e := c.alerts
	e.mu.Lock()
	log := e.restarts[svc]
	switch {
	case log == nil:

		e.restarts[svc] = &restartLog{count: st.RestartCount}
		e.mu.Unlock()
		return
	case st.RestartCount < log.count:

		log.count, log.times = st.RestartCount, log.times[:0]
	}
	for n := min(st.RestartCount-log.count, cfg.CrashLoopRestarts); n > 0; n-- {
		log.times = append(log.times, now)
	}
	log.count = st.RestartCount
	if extra := len(log.times) - cfg.CrashLoopRestarts; extra > 0 {
		log.times = append(log.times[:0], log.times[extra:]...)
	}
	looping := len(log.times) >= cfg.CrashLoopRestarts && now.Sub(log.times[0]) <= window
	e.mu.Unlock()
	if !looping {
		return
	}
	msg := fmt.Sprintf("Restarted %d times in %d minutes; last exit code %d.", cfg.CrashLoopRestarts, cfg.CrashLoopMinutes, st.ExitCode)
	if st.OOMKilled {
		msg += fmt.Sprintf(" It was killed for using more than its %d MB memory limit.", st.MemoryLimitMB)
	}
	sig := alerts.Signal{
		Key: "crash:" + svc, Kind: apitypes.AlertCrashLoop, Severity: apitypes.SeverityCritical,
		Title:     serviceKey(ev.Project, ev.Environment, ev.Service) + " is crash looping",
		ProjectID: ev.projectID, ServiceID: ev.serviceID, Message: msg,
		Project: ev.Project, Environment: ev.Environment, Service: ev.Service,
	}
	// A new crash loop is diagnosed first (ADR 0071), so its alert says
	// why; until then later restarts wait for it.
	e.mu.Lock()
	_, open := c.alerting.Open(sig.Key)
	waiting := e.diagnosing[sig.Key]
	diagnose := !open && !waiting && ev.serviceID != 0
	if diagnose {
		e.diagnosing[sig.Key] = true
	}
	e.mu.Unlock()
	switch {
	case diagnose:
		c.wg.Add(1)
		c.goCaught("diagnosing a crash loop", func() { c.diagnosedAlert(sig, apitypes.DiagnosisCrashLoop) })
	case !waiting:
		c.alerting.Raise(ctx, sig, now)
	}
}

func (c *Core) alertTick(ctx context.Context, now time.Time, servers []store.Server, hosts map[int64]apitypes.ServerUsage) {
	for _, srv := range servers {
		if u, ok := hosts[srv.ID]; ok && len(u.Disks) > 0 {
			c.diskAlert(ctx, srv, u, now)
		}
		if u, ok := hosts[srv.ID]; ok {
			c.memoryAlert(ctx, srv, u, now)
			c.cpuAlert(ctx, srv, u, now)
		}
		if !srv.Local {
			c.offlineAlert(ctx, srv, now)
		}
	}
	c.calmCrashLoops(ctx, now)
	c.alerting.Settle(ctx, now)
	c.sitewatch.Tick(ctx, now)
	c.channels.Remind(ctx, now)
}

func diskPercent(u apitypes.ServerUsage) (pct float64, disk apitypes.DiskUsage) {
	for _, d := range u.Disks {
		if d.TotalBytes <= 0 {
			continue
		}
		if p := 100 * float64(d.UsedBytes) / float64(d.TotalBytes); p > pct {
			pct, disk = p, d
		}
	}
	return pct, disk
}

const diskHysteresis = 2

func (c *Core) diskAlert(ctx context.Context, srv store.Server, u apitypes.ServerUsage, now time.Time) {
	cfg := c.cfg.Alerts
	key := "disk:" + strconv.FormatInt(srv.ID, 10)
	pct, disk := diskPercent(u)
	sev := apitypes.SeverityWarning
	switch {
	case pct >= float64(cfg.DiskCriticalPercent):
		sev = apitypes.SeverityCritical
	case pct >= float64(cfg.DiskWarningPercent):
	case pct < float64(cfg.DiskWarningPercent-diskHysteresis):
		c.alerting.Resolve(ctx, key, now)
		return
	default:
		return
	}
	shown := int(math.Floor(pct))
	msg := fmt.Sprintf("%s: %s of %s used.", strings.Join(disk.Paths, ", "), gb(disk.UsedBytes), gb(disk.TotalBytes))
	if p := c.cfg.Retention.PruneDiskPercent; p > 0 && shown >= p {
		msg += " Old images and build cache are pruned already; remove volumes or data that aren't needed, or grow the disk."
	}
	c.alerting.Raise(ctx, alerts.Signal{
		Key: key, Kind: apitypes.AlertDisk, Severity: sev,
		Title: fmt.Sprintf("Disk %d%% full on %s", shown, srv.Name), Message: msg, Server: srv.Name,
	}, now)
}

const pressureHysteresis = 5

func (c *Core) sustained(ctx context.Context, key string, over, under bool, d time.Duration, now time.Time) bool {
	e := c.alerts
	e.mu.Lock()
	since, seen := e.hot[key]
	switch {
	case over && !seen:
		e.hot[key], since = now, now
	case under:
		delete(e.hot, key)
	}
	e.mu.Unlock()
	if under {
		c.alerting.Resolve(ctx, key, now)
		return false
	}
	return over && now.Sub(since) >= d
}

func (c *Core) memoryAlert(ctx context.Context, srv store.Server, u apitypes.ServerUsage, now time.Time) {
	if u.MemoryTotalBytes <= 0 {
		return
	}
	cfg := c.cfg.Alerts
	pct := 100 * float64(u.MemoryUsedBytes) / float64(u.MemoryTotalBytes)
	key := "memory:" + strconv.FormatInt(srv.ID, 10)
	over, under := pct >= float64(cfg.MemoryWarningPercent), pct < float64(cfg.MemoryWarningPercent-pressureHysteresis)
	if !c.sustained(ctx, key, over, under, time.Duration(cfg.MemoryMinutes)*time.Minute, now) {
		return
	}
	sev := apitypes.SeverityWarning
	if pct >= float64(cfg.MemoryCriticalPercent) {
		sev = apitypes.SeverityCritical
	}
	c.alerting.Raise(ctx, alerts.Signal{
		Key: key, Kind: apitypes.AlertMemory, Severity: sev, Server: srv.Name,
		Title:   fmt.Sprintf("Memory %d%% used on %s", int(math.Floor(pct)), srv.Name),
		Message: fmt.Sprintf("%s of %s used for over %d minutes. Containers past their limits get killed and new deploys may not fit; lower services' memory or add a server.", gb(u.MemoryUsedBytes), gb(u.MemoryTotalBytes), cfg.MemoryMinutes),
		Command: "dock server show " + srv.Name,
	}, now)
}

func (c *Core) cpuAlert(ctx context.Context, srv store.Server, u apitypes.ServerUsage, now time.Time) {
	cfg := c.cfg.Alerts
	if cfg.CPUPercent == 0 {
		return
	}
	key := "cpu:" + strconv.FormatInt(srv.ID, 10)
	over, under := u.CPUPercent >= float64(cfg.CPUPercent), u.CPUPercent < float64(cfg.CPUPercent-pressureHysteresis)
	if !c.sustained(ctx, key, over, under, time.Duration(cfg.CPUMinutes)*time.Minute, now) {
		return
	}
	c.alerting.Raise(ctx, alerts.Signal{
		Key: key, Kind: apitypes.AlertCPU, Severity: apitypes.SeverityWarning, Server: srv.Name,
		Title:   fmt.Sprintf("CPU %d%% busy on %s", int(math.Floor(u.CPUPercent)), srv.Name),
		Message: fmt.Sprintf("Its %d CPUs have been over %d%% busy for %d minutes; apps there answer slower. See which services use it, then limit them or move some to another server.", u.CPUs, cfg.CPUPercent, cfg.CPUMinutes),
		Command: "dock server show " + srv.Name,
	}, now)
}

func gb(b int64) string { return strconv.FormatFloat(float64(b)/(1<<30), 'f', 1, 64) + " GB" }

func (c *Core) offlineAlert(ctx context.Context, srv store.Server, now time.Time) {
	key := "server:" + strconv.FormatInt(srv.ID, 10)
	status := c.serverStatus(srv)
	e := c.alerts
	e.mu.Lock()
	if status == apitypes.ServerOnline || status == apitypes.ServerRevoked {
		delete(e.offline, srv.ID)
		e.mu.Unlock()
		if status == apitypes.ServerRevoked {
			c.alerting.ResolveNow(ctx, key, now)
		} else {
			c.alerting.Resolve(ctx, key, now)
		}
		return
	}
	since, ok := e.offline[srv.ID]
	if !ok {
		since = e.started
		if srv.LastSeenAt != nil && srv.LastSeenAt.After(since) {
			since = *srv.LastSeenAt
		}
		e.offline[srv.ID] = since
	}
	e.mu.Unlock()
	if now.Sub(since) < time.Duration(c.cfg.Alerts.ServerOfflineMinutes)*time.Minute || c.updates.Updating(srv.ID) {
		return
	}
	msg := fmt.Sprintf("Unreachable since %s. Its apps keep running, but nothing can be deployed there or watched until it is back.", since.UTC().Format("2006-01-02 15:04 MST"))
	if status == apitypes.ServerIncompatible {
		msg = "Connected, but its dock is too old for this control plane: nothing is deployed there until dock is upgraded on it."
	}
	c.alerting.Raise(ctx, alerts.Signal{
		Key: key, Kind: apitypes.AlertServerOffline, Severity: apitypes.SeverityCritical,
		Title: "Server " + srv.Name + " is offline", Message: msg, Server: srv.Name,
	}, now)
}

func (c *Core) calmCrashLoops(ctx context.Context, now time.Time) {
	window := time.Duration(c.cfg.Alerts.CrashLoopMinutes) * time.Minute
	e := c.alerts
	var calm []string
	loops := map[string]bool{}
	for _, a := range c.alerting.Find(func(a store.Alert) bool { return a.Kind == string(apitypes.AlertCrashLoop) }) {
		loops[a.Key] = true
	}
	e.mu.Lock()
	for svc, log := range e.restarts {
		quiet := len(log.times) == 0 || now.Sub(log.times[len(log.times)-1]) > window
		if quiet {
			log.times = log.times[:0]
		}
		if loops["crash:"+svc] && quiet {
			calm = append(calm, "crash:"+svc)
		}
	}
	for key := range loops {
		if e.restarts[strings.TrimPrefix(key, "crash:")] == nil && now.Sub(e.started) > window {
			calm = append(calm, key)
		}
	}
	e.mu.Unlock()
	for _, key := range calm {
		c.alerting.Resolve(ctx, key, now)
	}
}

func (c *Core) reconcileAlerts(ctx context.Context, now time.Time) {
	want := map[string]alerts.Signal{}
	failed, err := c.store.ListFailedLatestReleases(ctx)
	if err != nil {
		c.log.Warn("alerts: list failed releases", "err", err)
		return
	}
	for _, r := range failed {
		s := deployFailed(r.Project, r.Environment, r.Service, r.Number, r.Error, r.Cause, r.ServiceID, r.Serving)
		s.ProjectID = r.ProjectID
		want[s.Key] = s
	}
	pending, err := c.store.ListPendingDomains(ctx)
	if err != nil {
		c.log.Warn("alerts: list domains", "err", err)
		return
	}
	for _, d := range pending {
		if d.Status != string(apitypes.DomainError) || d.Private {
			continue
		}
		ss, err := c.scopeOf(ctx, d.ServiceID)
		if err != nil || ss.svc.ArchivedAt != nil {
			continue
		}
		s := domainError(ss.project.Name, ss.env.Name, ss.svc.Name, d.Hostname, d.StatusReason)
		s.ProjectID, s.ServiceID = ss.project.ID, ss.svc.ID
		want[s.Key] = s
	}
	var stale []string
	for _, a := range c.alerting.Find(nil) {
		kind := apitypes.AlertKind(a.Kind)
		if _, ok := want[a.Key]; !ok && (kind == apitypes.AlertDeployFailed || kind == apitypes.AlertDomain) {
			stale = append(stale, a.Key)
		}
	}
	for _, key := range stale {
		c.alerting.Resolve(ctx, key, now)
	}
	for _, s := range want {
		c.alerting.Raise(ctx, s, now)
	}
}

func (a Actor) seesAlert(r store.Alert) bool {
	env := int64(0)
	if a.EnvironmentID != 0 {
		if r.Environment != a.EnvironmentName {
			return false
		}
		env = a.EnvironmentID
	}
	return a.canSee(alerts.OrgOf(r), alerts.ProjectOf(r), env)
}

func (c *Core) resolveServiceAlerts(ctx context.Context, serviceID int64, hostnames []string) {
	now := time.Now()
	svc := alertServiceKey(serviceID, "", "", "")
	for _, kind := range []string{"deploy:", "backup:", "backup-drill:", "restore:", "crash:", "health:"} {
		c.alerting.ResolveNow(ctx, kind+svc, now)
	}
	for _, key := range outgoing.AlertKeys(serviceID) {
		c.alerting.ResolveNow(ctx, key, now)
	}
	c.alerting.ResolveNow(ctx, vulns.AlertKey(serviceID), now)
	for _, h := range hostnames {
		c.alerting.ResolveNow(ctx, "domain:"+h, now)
	}
	c.health.forget(serviceID)
}

// alertsHost is what c.alerting needs from core.
type alertsHost struct{ c *Core }

func (h alertsHost) ProjectName(id int64, name string) string { return h.c.bus.projectName(id, name) }

func (h alertsHost) EnvironmentName(serviceID int64, name string) string {
	if serviceID == 0 || !h.c.bus.renamedEnvironments() {
		return name
	}
	ss, err := h.c.scopeOf(h.c.ctx, serviceID)
	if err != nil {
		return name
	}
	return ss.env.Name
}

func (h alertsHost) Muted(s alerts.Signal) int64 { return h.c.maint.MutedBy(s) }

func (h alertsHost) Publish(a store.Alert) { h.c.publishAlert(a) }

func (h alertsHost) Opened(ctx context.Context, a store.Alert) { h.c.statusAlertOpened(ctx, a) }

func (h alertsHost) Resolved(ctx context.Context, a store.Alert) { h.c.statusAlertResolved(ctx, a) }

func (h alertsHost) Notify(ctx context.Context, a store.Alert, event string, now time.Time) {
	h.c.channels.Notify(ctx, a, event, now)
}

// channelsHost is what c.channels needs from core.
type channelsHost struct{ c *Core }

func (h channelsHost) MailChannel(ctx context.Context, ch store.AlertChannel, n apitypes.AlertNotification) {
	h.c.email.MailChannel(ctx, ch, n)
}

func (h channelsHost) SendMail(ctx context.Context, to []string, subject, text string) error {
	return h.c.email.SendNow(ctx, to, mail.Content{Subject: subject, Text: text})
}

func (h channelsHost) PostPhones(ctx context.Context, ch store.AlertChannel, group []apitypes.AlertNotification) error {
	return h.c.postPhones(ctx, ch, group)
}

func (h channelsHost) UIURL() string { return h.c.uiURL() }

func (c *Core) publishAlert(a store.Alert) {
	out := alerts.ToAPI(a)
	var projectID int64
	if a.ProjectID != nil {
		projectID = *a.ProjectID
	}
	org := alerts.OrgOf(a)
	c.bus.publish(busEvent{orgID: org, projectID: projectID, serverStats: org == 0, ev: apitypes.Event{
		Type: apitypes.EventAlert, Project: a.Project, Environment: a.Environment, Service: a.Service, Alert: &out,
	}})
}

func svcFlags(project, env, service string) string {
	return "-p " + project + " -e " + env + " -s " + service
}

func alertsIn(a Actor, platform bool, need apitypes.Scope, action string) (int64, error) {
	if platform {
		perm := PlatformAlerts
		if need == apitypes.ScopeRead {
			perm = PlatformView
		}
		return 0, a.requirePlatform(perm, action)
	}
	return a.OrgID, a.require(need, action)
}

// ListAlerts returns the open alerts of the actor's org (with platform,
// the platform's), worst and newest first, or with all every alert there
// newest first (limit at most alerts.MaxList, paged with beforeID). A token
// limited to a project sees that project's alerts.
func (c *Core) ListAlerts(ctx context.Context, a Actor, platform, all bool, limit int, beforeID int64) ([]apitypes.Alert, error) {
	org, err := alertsIn(a, platform, apitypes.ScopeRead, "reading alerts")
	if err != nil {
		return nil, err
	}
	sees := seesIn(a, org)
	if !all {
		return c.alerting.Visible(sees), nil
	}
	return alerts.Page(limit, beforeID, sees, func(before, n int64) ([]store.Alert, error) {
		return c.store.ListAlerts(ctx, store.ListAlertsParams{Org: org, BeforeID: before, MaxRows: n})
	})
}

// ListResolvedAlerts returns the alerts of the actor's org (with platform,
// the platform's) resolved at or after since, newest first, limit at most
// alerts.MaxList and paged with beforeID like ListAlerts with all.
func (c *Core) ListResolvedAlerts(ctx context.Context, a Actor, platform bool, since time.Time, limit int, beforeID int64) ([]apitypes.Alert, error) {
	org, err := alertsIn(a, platform, apitypes.ScopeRead, "reading alerts")
	if err != nil {
		return nil, err
	}
	since = since.UTC()
	return alerts.Page(limit, beforeID, seesIn(a, org), func(before, n int64) ([]store.Alert, error) {
		return c.store.ListResolvedAlerts(ctx, store.ListResolvedAlertsParams{ResolvedSince: &since, Org: org, BeforeID: before, MaxRows: n})
	})
}

func seesIn(a Actor, org int64) func(store.Alert) bool {
	return func(r store.Alert) bool { return alerts.OrgOf(r) == org && (org == 0 || a.seesAlert(r)) }
}

// ResolveAlert closes an open alert by hand, at once (it doesn't settle),
// for one whose condition won't clear by itself (a failed backup never
// retried). If the condition
// is still there, the engine raises a new one. An org's alert takes deploy
// in the org; a platform alert an operator.
func (c *Core) ResolveAlert(ctx context.Context, a Actor, id int64) (apitypes.Alert, error) {
	row, err := c.store.GetAlert(ctx, id)
	missing := notFound("alert %d not found; `dock alerts --all` lists alerts", id)
	if store.IsNotFound(err) {
		return apitypes.Alert{}, missing
	}
	if err != nil {
		return apitypes.Alert{}, err
	}
	org := alerts.OrgOf(row)
	if org == 0 {
		err = a.requirePlatform(PlatformAlerts, "resolving platform alerts")
	} else if err = a.require(apitypes.ScopeDeploy, "resolving alerts"); err == nil && !a.seesAlert(row) {
		err = missing
	} else if err == nil && a.hasGrants && row.ProjectID != nil {
		// alerts.resolve where the alert is (ADR 0080), not anywhere.
		var env int64
		var kind uint8
		if row.ServiceID != nil {
			svc, serr := c.store.GetService(ctx, *row.ServiceID)
			if serr != nil {
				return apitypes.Alert{}, serr
			}
			if kind, err = c.envKindOf(ctx, a, svc.EnvironmentID); err != nil {
				return apitypes.Alert{}, err
			}
			env = svc.EnvironmentID
		}
		if !a.holdsAt(perms.AlertsResolve, *row.ProjectID, env, kind) {
			err = a.refuseGrant(apitypes.ScopeDeploy, "resolving alerts", row.Project)
		}
	}
	if err != nil {
		return apitypes.Alert{}, err
	}
	if row.ResolvedAt != nil {
		return alerts.ToAPI(row), nil
	}
	c.alerting.ResolveNow(ctx, row.Key, time.Now())
	by := a
	if org == 0 {
		by = a.platform()
	}
	c.audit(ctx, by, "alert.resolve", nil, nil, "alert "+strconv.FormatInt(id, 10), "resolved alert: "+row.Title)
	if row, err = c.store.GetAlert(ctx, id); err != nil {
		return apitypes.Alert{}, err
	}
	return alerts.ToAPI(row), nil
}
