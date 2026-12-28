package core

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/status"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Maintenance windows on status pages (ADR 0073, phase 3). A window is an
// incident of kind maintenance: scheduled, in progress, completed or
// cancelled, over the components it names. Dock starts and completes
// windows on the minute statistics tick (maintenanceTick), which looks
// at them only while one is scheduled or in progress: one time
// comparison against the next boundary.
//
// While a window is in progress, what its components are built from is
// muted: alerts about those services and checks are recorded (with
// muted_by) but sent to no channel and get no reminders, and their
// uptime probes write no rows and never count as down, so planned work
// neither pages anyone nor dents the 90-day percentages. When the window
// ends, its alerts still open are sent: a deploy that broke something
// during maintenance still pages someone.

const (
	statusMaxWindow = 7 * 24 * time.Hour

	maintStarted   = "Maintenance started."
	maintCompleted = "Maintenance completed."
)

func (c *Core) maintenanceTick(ctx context.Context, now time.Time) {
	start, end, due := c.maint.Due(now)
	if !due {
		return
	}
	for _, id := range start {
		c.moveWindow(ctx, id, apitypes.MaintenanceInProgress, maintStarted, now)
	}
	for _, id := range end {
		c.moveWindow(ctx, id, apitypes.MaintenanceCompleted, maintCompleted, now)
	}
	c.maintenanceChanged(ctx)
}

func (c *Core) moveWindow(ctx context.Context, id int64, to apitypes.IncidentState, msg string, now time.Time) {
	row, err := c.store.GetStatusIncidentByID(ctx, id)
	if err != nil {
		c.log.Error("maintenance: read a window", "id", id, "err", err)
		return
	}
	next := incidentNext(row.StatusIncident)
	next.State = string(to)
	if to == apitypes.MaintenanceCompleted {
		next.ResolvedAt = &now
	}
	var moved store.StatusIncident
	var posted store.StatusUpdate
	err = c.store.Tx(ctx, func(q *store.Queries) error {
		var err error
		if moved, err = q.UpdateStatusIncident(ctx, next); err != nil {
			return err
		}
		posted, err = q.CreateStatusUpdate(ctx, store.CreateStatusUpdateParams{IncidentID: id, State: string(to), Body: msg, At: now, CreatedBy: statusDraftBy})
		return err
	})
	if err != nil {
		c.log.Error("maintenance: move a window", "id", id, "to", to, "err", err)
		return
	}
	action := "maintenance.start"
	if to == apitypes.MaintenanceCompleted {
		action = "maintenance.complete"
	}
	c.auditIncident(ctx, System, action, row.StatusPage, row.StatusIncident.PublicID,
		fmt.Sprintf("maintenance %s %q %s", row.StatusIncident.PublicID, row.StatusIncident.Title, strings.ReplaceAll(string(to), "_", " ")))
	c.incidentChanged()
	c.statusHooks.Posted(ctx, row.StatusPage, moved, posted)
}

func (c *Core) maintenanceChanged(ctx context.Context) {
	if err := c.maint.Load(ctx, c.store); err != nil {
		c.log.Error("maintenance: read the windows", "err", err)
		return
	}
	c.releaseHeld(ctx, time.Now())
	c.incidentChanged()
}

func (c *Core) releaseHeld(ctx context.Context, now time.Time) {
	for _, a := range c.alerting.Unmute(c.maint.Holds) {
		if err := c.store.UnmuteAlert(ctx, a.ID); err != nil {
			c.log.Error("maintenance: send a held alert", "alert", a.Key, "err", err)
		}
		c.publishAlert(a)
		c.channels.Notify(ctx, a, "opened", now)
	}
}

// ScheduleMaintenance schedules a maintenance window on a page over the
// components named, public at once. A window whose start has passed
// starts now. Deploy scope, like incidents.
func (c *Core) ScheduleMaintenance(ctx context.Context, a Actor, slug string, req apitypes.ScheduleMaintenanceRequest) (apitypes.StatusIncident, error) {
	if err := incidentsIn(a, "scheduling maintenance"); err != nil {
		return apitypes.StatusIncident{}, err
	}
	p, err := c.loadStatusPage(ctx, a, slug, apitypes.ScopeRead, "scheduling maintenance")
	if err != nil {
		return apitypes.StatusIncident{}, err
	}
	title, err := cleanTitle(req.Title)
	if err != nil {
		return apitypes.StatusIncident{}, err
	}
	msg, err := cleanMessage(req.Message)
	if err != nil {
		return apitypes.StatusIncident{}, err
	}
	t := now()
	start, end := req.StartsAt.UTC(), req.EndsAt.UTC()
	if err := checkWindow(start, end, t); err != nil {
		return apitypes.StatusIncident{}, err
	}
	if len(req.Components) == 0 {
		return apitypes.StatusIncident{}, invalid("a maintenance window names the components it takes down; pass at least one")
	}
	ims, err := c.resolveImpacts(ctx, a, p, maintImpacts(req.Components), apitypes.KindMaintenance)
	if err != nil {
		return apitypes.StatusIncident{}, err
	}
	if err := c.checkMaintenanceLocks(ctx, a, p, ims, "scheduling maintenance"); err != nil {
		return apitypes.StatusIncident{}, err
	}
	if msg == "" {
		msg = "Scheduled maintenance."
	}
	var row store.StatusIncident
	var first store.StatusUpdate
	err = c.store.Tx(ctx, func(q *store.Queries) error {
		var err error
		row, err = q.CreateStatusIncident(ctx, store.CreateStatusIncidentParams{PageID: p.ID, PublicID: newPublicID(), Kind: string(apitypes.KindMaintenance),
			Title: title, State: string(apitypes.MaintenanceScheduled), StartsAt: start, EndsAt: &end, PublishedAt: &t, CreatedAt: t, CreatedBy: a.Name})
		if err != nil {
			return err
		}
		if err := writeImpacts(ctx, q, row.ID, ims); err != nil {
			return err
		}
		first, err = q.CreateStatusUpdate(ctx, store.CreateStatusUpdateParams{IncidentID: row.ID, State: row.State, Body: msg, At: t, CreatedBy: a.Name})
		return err
	})
	if err != nil {
		return apitypes.StatusIncident{}, err
	}
	c.auditIncident(ctx, a, "maintenance.schedule", p, row.PublicID, fmt.Sprintf("scheduled maintenance %s %q from %s to %s on %s",
		row.PublicID, title, start.Format(time.RFC3339), end.Format(time.RFC3339), impactsText(ims)))
	c.maintenanceChanged(ctx)
	c.statusHooks.Posted(ctx, p, row, first)
	c.maintenanceTick(ctx, t)
	return c.GetIncident(ctx, a, row.PublicID)
}

// checkMaintenanceLocks refuses a change that makes a window mute alerts
// (scheduling, starting, moving or extending it, or the components it
// covers) when a component of ims is built from a locked environment
// (ADR 0044): a running window mutes that environment's alerts and uptime
// checks, its safety net. A token gets environment_locked and an access
// request that makes the change once approved; users are unaffected.
func (c *Core) checkMaintenanceLocks(ctx context.Context, a Actor, p store.StatusPage, ims []status.Impact, action string) error {
	covered := make(map[int64]bool, len(ims))
	for _, im := range ims {
		covered[im.Component] = true
	}
	srcs, err := c.store.ListStatusPageSources(ctx, p.ID)
	if err != nil {
		return err
	}
	var envs []int64
	for _, s := range srcs {
		if covered[s.ComponentID] {
			envs = append(envs, s.EnvironmentID)
		}
	}
	return c.checkMuteLocks(ctx, a, envs, action)
}

// checkMuteLocks refuses a token muting the alerts of locked environments;
// 0 stands for none. Users are unaffected.
func (c *Core) checkMuteLocks(ctx context.Context, a Actor, envs []int64, action string) error {
	if a.Kind != "token" && !a.askFirst && !a.checkOnly {
		return nil
	}
	slices.Sort(envs)
	for _, id := range slices.Compact(envs) {
		if id == 0 {
			continue
		}
		e, err := c.store.GetEnvironment(ctx, id)
		if err != nil {
			return err
		}
		if !a.lockedOut(e) {
			continue
		}
		proj, err := c.store.GetProject(ctx, e.ProjectID)
		if err != nil {
			return err
		}
		if err := a.checkLock(envScope{proj, e}, action); err != nil {
			return err
		}
	}
	return nil
}

// checkAddedSources is checkMaintenanceLocks for the sources a change adds
// to components a maintenance window covers. keep has each component's ID,
// 0 for a new one; envOf is the environment a source runs in.
func (c *Core) checkAddedSources(ctx context.Context, a Actor, p store.StatusPage, keep []int64, comps [][]statusSource, envOf func(statusSource) int64) error {
	covered, err := c.store.ListMaintainedComponents(ctx, p.ID)
	if err != nil || len(covered) == 0 {
		return err
	}
	srcs, err := c.store.ListStatusPageSources(ctx, p.ID)
	if err != nil {
		return err
	}
	var envs []int64
	for i, id := range keep {
		if !slices.Contains(covered, id) {
			continue
		}
		for _, s := range comps[i] {
			if !slices.ContainsFunc(srcs, func(o store.ListStatusPageSourcesRow) bool {
				if s.check != nil {
					return o.ComponentID == id && o.SourceCheck != nil && *o.SourceCheck == *s.check
				}
				return o.ComponentID == id && o.SourceCheck == nil && o.ServiceID == *s.service
			}) {
				envs = append(envs, envOf(s))
			}
		}
	}
	return c.checkMuteLocks(ctx, a, envs, "adding to a component in maintenance")
}

func maintImpacts(names []string) []apitypes.StatusImpact {
	out := make([]apitypes.StatusImpact, len(names))
	for i, n := range names {
		out[i] = apitypes.StatusImpact{Component: n, Impact: apitypes.StatusMaintenance}
	}
	return out
}

func checkWindow(start, end, now time.Time) error {
	switch {
	case start.IsZero() || end.IsZero():
		return invalid("a maintenance window needs a start and an end")
	case !end.After(start):
		return invalid("a maintenance window ends after it starts")
	case !end.After(now):
		return invalid("that window has ended already; pick an end in the future")
	case end.Sub(start) > statusMaxWindow:
		return invalid("a maintenance window is at most %d days; schedule several", int(statusMaxWindow.Hours()/24))
	}
	return nil
}

func maintTransition(id string, from, to apitypes.IncidentState) (string, error) {
	switch {
	case to == from && (to == apitypes.MaintenanceScheduled || to == apitypes.MaintenanceInProgress):
		return "maintenance.update", nil
	case from == apitypes.MaintenanceScheduled && to == apitypes.MaintenanceInProgress:
		return "maintenance.start", nil
	case from == apitypes.MaintenanceInProgress && to == apitypes.MaintenanceCompleted:
		return "maintenance.complete", nil
	case to == apitypes.MaintenanceCancelled:
		return "maintenance.cancel", nil
	case from == apitypes.MaintenanceScheduled && to == apitypes.MaintenanceCompleted:
		return "", conflict("maintenance %s hasn't started; cancel it instead (`dock maintenance cancel %s`)", id, id)
	}
	return "", invalid("a maintenance window's update is scheduled, in_progress, completed or cancelled, and moves forward; it is %s", from)
}
