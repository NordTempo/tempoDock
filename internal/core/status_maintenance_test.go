package core

import (
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/alerts"
	"github.com/NordTempo/tempoDock/internal/core/uptime"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

// webCheck is the schedule row of web's uptime check chk, as the
// scheduler hands it to RecordProbe: once the scheduler has loaded chk
// (it loads after AddUptimeCheck's kick, in the background).
func (h *harness) webCheck(chk apitypes.UptimeCheck) store.ListUptimeScheduleRow {
	h.t.Helper()
	if chk.ID != 0 {
		eventually(h.t, "the scheduler to load the check", func() bool {
			return h.c.uptime.State(chk.ID) != ""
		})
	}
	var r store.ListUptimeScheduleRow
	if err := h.store.DB.QueryRowContext(h.ctx, `SELECT s.id, e.id, e.project_id FROM services s JOIN environments e ON e.id = s.environment_id WHERE s.name = 'web'`).
		Scan(&r.ServiceID, &r.EnvironmentID, &r.ProjectID); err != nil {
		h.t.Fatal(err)
	}
	r.ID, r.Url, r.OrgID, r.Project, r.Environment, r.Service = chk.ID, chk.URL, 1, "shop", "production", "web"
	r.Failures, r.RetryS = uptime.DefaultFailures, int64(uptime.DefaultRetry/time.Second)
	return r
}

// A maintenance window starts and ends on the tick. While it is in
// progress its components read maintenance, alerts about its services
// are recorded but sent to no channel (and draft no incident), and its
// checks' probes write no rows and never count as down. When it ends,
// alerts still open are sent; its day is marked.
func TestStatusMaintenance(t *testing.T) {
	t.Parallel()
	h, checks, page := incidentPage(t)
	k := newReceiver(h)
	h.channel(apitypes.CreateAlertChannelRequest{Name: "hook", Kind: apitypes.ChannelWebhook, URL: k.srv.URL})
	// The window is in the future (it starts scheduled) and the page's
	// last day, today in UTC, must hold all of it: steps of 10 s, the ticks
	// taking explicit times, and a start a minute before UTC midnight
	// waits for the new day. Hours from now crossed midnight from 22:00 UTC.
	const step = 10 * time.Second
	t0 := time.Now().UTC()
	if left := t0.Truncate(24 * time.Hour).Add(24 * time.Hour).Sub(t0); left < 6*step {
		time.Sleep(left + time.Second)
		t0 = time.Now().UTC()
	}
	start, end := t0.Add(step), t0.Add(2*step)

	if _, err := h.c.ScheduleMaintenance(h.ctx, testSystem, "acme", apitypes.ScheduleMaintenanceRequest{Title: "Upgrade", Components: []string{"api"},
		StartsAt: start, EndsAt: start}); CodeOf(err) != apitypes.CodeValidation {
		t.Errorf("a window ending as it starts: %v", err)
	}
	w, err := h.c.ScheduleMaintenance(h.ctx, testSystem, "acme", apitypes.ScheduleMaintenanceRequest{Title: "Database upgrade",
		Components: []string{"api"}, StartsAt: start, EndsAt: end, Message: "Writes pause."})
	if err != nil {
		t.Fatal(err)
	}
	if w.Kind != apitypes.KindMaintenance || w.State != apitypes.MaintenanceScheduled || w.Components[0].Impact != apitypes.StatusMaintenance ||
		w.EndsAt == nil || !w.EndsAt.Equal(end.Truncate(time.Microsecond)) && !w.EndsAt.Equal(end) {
		t.Fatalf("window = %+v", w)
	}
	pub, err := h.c.PublicStatusPage(h.ctx, page)
	if err != nil || len(pub.Maintenance) != 1 || len(pub.Open) != 0 || pub.Status != apitypes.StatusOperational {
		t.Fatalf("scheduled: %+v, %v", pub, err)
	}
	if _, err := h.c.PostIncidentUpdate(h.ctx, testSystem, w.ID, apitypes.PostIncidentUpdateRequest{State: apitypes.MaintenanceCompleted, Message: "Done."}); CodeOf(err) != apitypes.CodeConflict {
		t.Errorf("completing a window that hasn't started: %v", err)
	}

	h.c.maintenanceTick(h.ctx, start.Add(time.Second))
	if got := h.componentStatuses(t); got[0] != apitypes.StatusMaintenance || got[1] != apitypes.StatusOperational || got[2] != apitypes.StatusMaintenance {
		t.Errorf("in progress: %v", got)
	}
	if w, err = h.c.GetIncident(h.ctx, testSystem, w.ID); err != nil || w.State != apitypes.MaintenanceInProgress || w.Updates[1].By != "Dock" {
		t.Fatalf("started = %+v, %v", w, err)
	}

	chk := h.webCheck(checks[0])
	for range chk.Failures + 1 {
		h.c.uptime.RecordProbe(h.ctx, chk, "edge", node.ProbeResult{Error: "connection refused"}, time.Now(), true)
	}
	if state, last := h.c.uptime.Status(chk.ID); state == apitypes.UptimeDown || last == nil {
		t.Errorf("a muted check: %s, last probe %v", state, last)
	}
	var rows int
	if err := h.store.DB.QueryRowContext(h.ctx, `SELECT count(*) FROM uptime_stats WHERE check_id = ?`, chk.ID).Scan(&rows); err != nil || rows != 0 {
		t.Errorf("a muted check wrote %d rows (%v)", rows, err)
	}
	h.c.alerting.Raise(h.ctx, alerts.Signal{
		Key: uptime.Key(chk.ID), Kind: apitypes.AlertUptimeDown, Severity: apitypes.SeverityCritical,
		Title: "shop.example.com is down", Message: "Probes from edge keep failing (connection refused).",
		Project: chk.Project, Environment: chk.Environment, Service: chk.Service, ProjectID: chk.ProjectID, ServiceID: chk.ServiceID,
	}, time.Now())
	h.outboxSent()
	held, _ := h.c.alerting.Open(uptime.Key(chk.ID))
	if held.MutedBy == nil {
		t.Fatalf("the alert isn't held: %+v", held)
	}
	if len(k.got) != 0 {
		t.Errorf("a held alert was sent: %+v", k.got)
	}
	if p, _ := h.c.GetStatusPage(h.ctx, testSystem, "acme"); len(p.Incidents) != 1 {
		t.Errorf("a held alert drafted an incident: %+v", p.Incidents)
	}

	if _, err := h.c.UpdateIncident(h.ctx, testSystem, w.ID, apitypes.UpdateIncidentRequest{EndsAt: new(end.Add(step))}); err != nil {
		t.Fatal(err)
	}
	h.c.maintenanceTick(h.ctx, end.Add(time.Second))
	if got := h.componentStatuses(t); got[0] != apitypes.StatusMaintenance {
		t.Errorf("an extended window ended at its old end: %v", got)
	}
	h.c.maintenanceTick(h.ctx, end.Add(step+time.Second))
	if evs := k.events(t, 1); evs[0] != "opened" {
		t.Errorf("the held alert at the window's end: %v", evs)
	}
	held, _ = h.c.alerting.Open(uptime.Key(chk.ID))
	if held.MutedBy != nil {
		t.Error("the alert is still held after the window")
	}
	if pub, err = h.c.PublicStatusPage(h.ctx, page); err != nil {
		t.Fatal(err)
	}
	if len(pub.Maintenance) != 0 || len(pub.Recent) != 1 || pub.Recent[0].State != apitypes.MaintenanceCompleted ||
		!pub.Groups[0].Components[0].Days[apitypes.StatusDays-1].Maintenance {
		t.Errorf("completed: maintenance %d, recent %+v", len(pub.Maintenance), pub.Recent)
	}
	// Without the percentages the day keeps its maintenance.
	if _, err := h.c.UpdateStatusPage(h.ctx, testSystem, "acme", apitypes.UpdateStatusPageRequest{ShowUptime: new(false)}); err != nil {
		t.Fatal(err)
	}
	if pub, err = h.c.PublicStatusPage(h.ctx, page); err != nil || !pub.Groups[0].Components[0].Days[apitypes.StatusDays-1].Maintenance {
		t.Errorf("without uptime the maintenance day went: %v", err)
	}
	if _, err := h.c.UpdateStatusPage(h.ctx, testSystem, "acme", apitypes.UpdateStatusPageRequest{ShowUptime: new(true)}); err != nil {
		t.Fatal(err)
	}

	// A cancelled window leaves nothing public.
	c, err := h.c.ScheduleMaintenance(h.ctx, testSystem, "acme", apitypes.ScheduleMaintenanceRequest{Title: "Later",
		Components: []string{"Jobs"}, StartsAt: t0.Add(24 * time.Hour), EndsAt: t0.Add(25 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.PostIncidentUpdate(h.ctx, testSystem, c.ID, apitypes.PostIncidentUpdateRequest{State: apitypes.MaintenanceCancelled, Message: "Not needed."}); err != nil {
		t.Fatal(err)
	}
	if pub, err = h.c.PublicStatusPage(h.ctx, page); err != nil || len(pub.Maintenance) != 0 || len(pub.Recent) != 1 {
		t.Errorf("cancelled: %+v, %v", pub.Maintenance, err)
	}
	if !h.c.maint.Idle() {
		t.Error("windows left in memory")
	}
}

// A window whose start has passed starts as it is scheduled.
func TestStatusMaintenanceStartsNow(t *testing.T) {
	t.Parallel()
	h, _, _ := incidentPage(t)
	w, err := h.c.ScheduleMaintenance(h.ctx, testSystem, "acme", apitypes.ScheduleMaintenanceRequest{Title: "Now",
		Components: []string{"API"}, StartsAt: time.Now().Add(-time.Minute), EndsAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if w.State != apitypes.MaintenanceInProgress {
		t.Errorf("state = %s", w.State)
	}
	if !h.c.maint.Muted(0, h.webCheck(apitypes.UptimeCheck{}).ServiceID) {
		t.Error("the window's service isn't muted")
	}
}

// A running window mutes its environments' alerts, so in a locked one a
// token needs the lock lifted to schedule, start or extend it (ADR 0044):
// it gets environment_locked, which files an access request. Users and
// windows over other components are unaffected.
func TestStatusMaintenanceLocked(t *testing.T) {
	t.Parallel()
	h, _, _ := incidentPage(t)
	if _, err := h.c.LockEnvironment(h.ctx, testSystem, EnvRef{"shop", "production"}, apitypes.LockEnvironmentRequest{Reason: "live"}); err != nil {
		t.Fatal(err)
	}
	agent := Actor{Kind: "token", OrgID: 1, Name: "agent", Scope: apitypes.ScopeDeploy}
	t0 := time.Now().UTC()
	window := func(component string) apitypes.ScheduleMaintenanceRequest {
		return apitypes.ScheduleMaintenanceRequest{Title: "Upgrade", Components: []string{component}, StartsAt: t0.Add(time.Hour), EndsAt: t0.Add(2 * time.Hour)}
	}
	if _, err := h.c.ScheduleMaintenance(h.ctx, agent, "acme", window("API")); CodeOf(err) != apitypes.CodeEnvironmentLocked {
		t.Errorf("a token scheduled maintenance over a locked environment: %v", err)
	}
	jobs, err := h.c.ScheduleMaintenance(h.ctx, agent, "acme", window("Jobs"))
	if err != nil {
		t.Fatalf("a window over a manual component: %v", err)
	}
	if _, err := h.c.UpdateIncident(h.ctx, agent, jobs.ID, apitypes.UpdateIncidentRequest{Components: &[]apitypes.StatusImpact{{Component: "API", Impact: apitypes.StatusMaintenance}}}); CodeOf(err) != apitypes.CodeEnvironmentLocked {
		t.Errorf("a token moved a window onto a locked environment: %v", err)
	}
	api, err := h.c.ScheduleMaintenance(h.ctx, h.user("dev@example.com", apitypes.ScopeDeploy), "acme", window("API"))
	if err != nil {
		t.Fatalf("a user's window: %v", err)
	}
	later := t0.Add(5 * time.Hour)
	if _, err := h.c.UpdateIncident(h.ctx, agent, api.ID, apitypes.UpdateIncidentRequest{EndsAt: &later}); CodeOf(err) != apitypes.CodeEnvironmentLocked {
		t.Errorf("a token extended a window: %v", err)
	}
	if _, err := h.c.PostIncidentUpdate(h.ctx, agent, api.ID, apitypes.PostIncidentUpdateRequest{State: apitypes.MaintenanceInProgress, Message: "Starting."}); CodeOf(err) != apitypes.CodeEnvironmentLocked {
		t.Errorf("a token started a window: %v", err)
	}
	if _, err := h.c.PostIncidentUpdate(h.ctx, agent, api.ID, apitypes.PostIncidentUpdateRequest{State: apitypes.MaintenanceCancelled, Message: "Called off."}); err != nil {
		t.Errorf("a token cancelled a window: %v", err)
	}
}

// A window goes with its page, and follows its components: what it muted
// is heard again, and an alert it held is sent.
func TestStatusMaintenanceFollowsItsPage(t *testing.T) {
	t.Parallel()
	h, checks, _ := incidentPage(t)
	k := newReceiver(h)
	h.channel(apitypes.CreateAlertChannelRequest{Name: "hook", Kind: apitypes.ChannelWebhook, URL: k.srv.URL})
	web := h.webCheck(checks[0]).ServiceID
	window := func() {
		t.Helper()
		if _, err := h.c.ScheduleMaintenance(h.ctx, testSystem, "acme", apitypes.ScheduleMaintenanceRequest{Title: "Upgrade",
			Components: []string{"API"}, StartsAt: time.Now().Add(-time.Minute), EndsAt: time.Now().Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
		if !h.c.maint.Muted(0, web) {
			t.Fatal("the window's service isn't muted")
		}
	}
	raise := func(key string) {
		h.c.alerting.Raise(h.ctx, alerts.Signal{Key: key, Kind: apitypes.AlertUptimeDown, Severity: apitypes.SeverityCritical,
			Title: "web is down", Project: "shop", Environment: "production", Service: "web", ServiceID: web}, time.Now())
	}
	components := func(a Actor, sources ...apitypes.StatusSourceRef) error {
		_, err := h.c.SetStatusComponents(h.ctx, a, "acme", apitypes.SetStatusComponentsRequest{Components: []apitypes.StatusComponentInput{{Name: "API", Sources: sources}}})
		return err
	}

	window()
	raise("held")
	if err := components(testSystem); err != nil {
		t.Fatal(err)
	}
	if h.c.maint.Muted(0, web) {
		t.Error("a service taken off the component is still muted")
	}
	if evs := k.events(t, 1); evs[0] != "opened" {
		t.Errorf("the held alert: %v", evs)
	}

	// Adding a locked environment's service would mute it.
	if _, err := h.c.LockEnvironment(h.ctx, testSystem, EnvRef{"shop", "production"}, apitypes.LockEnvironmentRequest{Reason: "live"}); err != nil {
		t.Fatal(err)
	}
	agent := Actor{Kind: "token", OrgID: 1, Name: "agent", Scope: apitypes.ScopeAdmin}
	service := apitypes.StatusSourceRef{Service: "shop/production/web"}
	for _, src := range []apitypes.StatusSourceRef{service, {Check: checks[0].ID}} {
		if err := components(agent, src); CodeOf(err) != apitypes.CodeEnvironmentLocked {
			t.Errorf("a token muted a locked environment with %+v: %v", src, err)
		}
	}
	if err := components(testSystem, service); err != nil {
		t.Fatal(err)
	}
	if err := components(agent, service); err != nil {
		t.Errorf("a token kept the sources there: %v", err)
	}
	if !h.c.maint.Muted(0, web) {
		t.Error("a service added to the component isn't muted")
	}

	if err := h.c.DeleteStatusPage(h.ctx, testSystem, "acme"); err != nil {
		t.Fatal(err)
	}
	if !h.c.maint.Idle() || h.c.maint.Muted(0, web) {
		t.Error("the page is gone and its window still mutes")
	}
	raise("later")
	if a, ok := h.c.alerting.Open("later"); !ok || a.MutedBy != nil {
		t.Errorf("an alert after the page went: %+v (open %v)", a, ok)
	}
}
