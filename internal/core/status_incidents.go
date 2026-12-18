package core

import (
	"context"
	"crypto/rand"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/perms"
	"github.com/NordTempo/tempoDock/internal/core/status"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Incidents on status pages (ADR 0073, phase 2): what people say about
// an outage, update by update, and what it does to each component. An
// open published incident makes its components read at least its
// impact, and the days it ran are coloured on their bars. Drafts are
// never public: Dock opens one when an uptime_down or crash loop alert
// opens about a component's sources (statusAlertOpened), and drops it if
// the alert resolves before anyone publishes it.
//
// People who deploy are on call, so opening and updating incidents takes
// deploy scope; a token limited to a project or environment may name
// only components built entirely from it. Deleting one is for the
// page's admins.

const (
	statusMaxTitle   = 120
	statusMaxMessage = 5000

	statusDraftBy = "Dock"
)

func newPublicID() string { return strings.ToLower(rand.Text()[:10]) }

// ValidPublicID says whether s could be an incident's public ID, so the
// public listener answers garbage without a query.
func ValidPublicID(s string) bool {
	if len(s) != 10 {
		return false
	}
	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < '2' || r > '7') {
			return false
		}
	}
	return true
}

func toStatusIncident(a Actor, inc status.Incident, slug, url string) apitypes.StatusIncident {
	r := inc.Row
	out := apitypes.StatusIncident{ID: r.PublicID, Page: slug, Kind: apitypes.IncidentKind(r.Kind), EndsAt: r.EndsAt, Title: r.Title, State: apitypes.IncidentState(r.State),
		Components: status.Impacts(inc.Impacts), Draft: r.Draft, StartedAt: r.StartsAt, PublishedAt: r.PublishedAt,
		ResolvedAt: r.ResolvedAt, CreatedBy: r.CreatedBy, Alert: inc.Alert, Updates: make([]apitypes.IncidentUpdate, len(inc.Updates))}
	if inc.Alert != nil && !a.canSee(a.OrgID, inc.AlertProject, 0) {
		out.Alert = nil
	}
	if inc.Published() && url != "" {
		out.URL = url + "/incidents/" + r.PublicID
	}
	for i, u := range inc.Updates {
		out.Updates[i] = apitypes.IncidentUpdate{ID: u.ID, State: apitypes.IncidentState(u.State), Message: u.Body, At: u.At, By: u.CreatedBy, EditedAt: u.EditedAt}
	}
	return out
}

func incidentsIn(a Actor, action string) error {
	return a.require(apitypes.ScopeDeploy, action)
}

func (c *Core) loadIncidentFor(ctx context.Context, a Actor, id string, need apitypes.Scope, action string) (store.StatusIncident, store.StatusPage, error) {

	var err error
	if need == apitypes.ScopeAdmin {
		err = a.requireUnlimited(need, action)
	} else {
		err = a.require(need, action)
	}
	if err != nil {
		return store.StatusIncident{}, store.StatusPage{}, err
	}
	row, err := c.store.GetStatusIncident(ctx, strings.ToLower(id))
	if store.IsNotFound(err) || (err == nil && row.StatusPage.OrgID != a.OrgID) {
		return store.StatusIncident{}, store.StatusPage{}, notFound("incident %s not found; `dock incident list` shows the organization's", id)
	}
	if err != nil {
		return store.StatusIncident{}, store.StatusPage{}, err
	}
	return row.StatusIncident, row.StatusPage, nil
}

func (c *Core) resolveImpacts(ctx context.Context, a Actor, p store.StatusPage, in []apitypes.StatusImpact, kind apitypes.IncidentKind) ([]status.Impact, error) {
	if len(in) == 0 {
		return nil, c.checkIncidentScope(ctx, a, p, nil)
	}
	comps, err := c.store.ListStatusComponents(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	byName := make(map[string]store.StatusComponent, len(comps))
	for _, comp := range comps {
		byName[strings.ToLower(comp.Name)] = comp
	}
	out := make([]status.Impact, 0, len(in))
	seen := map[int64]bool{}
	for _, im := range in {
		comp, ok := byName[strings.ToLower(strings.TrimSpace(im.Component))]
		if !ok {
			return nil, notFound("status page %s has no component %q; `dock status-page show %s` lists them", p.Slug, im.Component, p.Slug)
		}
		switch {
		case kind == apitypes.KindMaintenance:

			im.Impact = apitypes.StatusMaintenance
		case im.Impact == apitypes.StatusDegraded || im.Impact == apitypes.StatusPartialOutage || im.Impact == apitypes.StatusMajorOutage:
		default:
			return nil, invalid("%q isn't an impact; use degraded, partial_outage or major_outage", im.Impact)
		}
		if seen[comp.ID] {
			return nil, invalid("component %q is named twice", comp.Name)
		}
		seen[comp.ID] = true
		out = append(out, status.Impact{Component: comp.ID, Name: comp.Name, Impact: im.Impact})
	}
	return out, c.checkIncidentScope(ctx, a, p, out)
}

func (c *Core) checkIncidentScope(ctx context.Context, a Actor, p store.StatusPage, ims []status.Impact) error {
	// A person whose grants post on less than the whole org is limited
	// like a token (ADR 0080): to what they post for.
	granted := a.hasGrants && !a.covers(1<<perms.StatusPagesPost, 0, 0, uint8(perms.AllKinds))
	if !a.limited() && !granted {
		return nil
	}
	if len(ims) == 0 {
		return errf(apitypes.CodeForbidden, "%s posts for only part of the organization; an incident that names no component speaks for the whole page, which needs Status pages post on the whole organization", a)
	}
	srcs, err := c.store.ListStatusPageSources(ctx, p.ID)
	if err != nil {
		return err
	}
	kinds, err := c.envKinds(ctx, a)
	if err != nil {
		return err
	}
	ok := map[int64]bool{}
	for _, s := range srcs {
		v, seen := ok[s.ComponentID]

		ok[s.ComponentID] = (v || !seen) && s.ProjectID != 0 && a.canSee(s.OrgID, s.ProjectID, s.EnvironmentID) &&
			a.holdsAt(perms.StatusPagesPost, s.ProjectID, s.EnvironmentID, kinds[s.EnvironmentID])
	}
	for _, im := range ims {
		if !ok[im.Component] {
			return errf(apitypes.CodeForbidden, "%s can't speak for component %q: it isn't built only from what %s posts for; ask someone who posts for all of it", a, im.Name, a)
		}
	}
	return nil
}

func cleanMessage(s string) (string, error) {
	s = strings.ReplaceAll(strings.TrimSpace(s), "\r\n", "\n")
	s = strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
	if n := utf8.RuneCountInString(s); n > statusMaxMessage {
		return "", invalid("an update has at most %d characters; this one has %d", statusMaxMessage, n)
	}
	return s, nil
}

func cleanTitle(s string) (string, error) {
	s = strings.Join(strings.Fields(s), " ")
	switch n := utf8.RuneCountInString(s); {
	case n == 0:
		return "", invalid("an incident needs a title: what the public reads, e.g. \"API errors for some requests\"")
	case n > statusMaxTitle:
		return "", invalid("an incident's title has at most %d characters", statusMaxTitle)
	}
	return s, nil
}

func postable(st apitypes.IncidentState) bool {
	return slices.Contains(apitypes.IncidentStates, st)
}

func (c *Core) incidentChanged() { c.bus.statusGen.Add(1) }

func (c *Core) auditIncident(ctx context.Context, a Actor, action string, p store.StatusPage, id, summary string) {
	if a.Kind == "system" {
		a = a.InOrg(p.OrgID)
	}
	c.audit(ctx, a, action, nil, nil, "incident "+id, "status page "+p.Slug+": "+summary)
}

// OpenIncident opens an incident on a page: published with its first
// update, or a draft (State draft) nobody outside Dock sees until it is
// published. Deploy scope.
func (c *Core) OpenIncident(ctx context.Context, a Actor, slug string, req apitypes.OpenIncidentRequest) (apitypes.StatusIncident, error) {
	if err := incidentsIn(a, "opening an incident"); err != nil {
		return apitypes.StatusIncident{}, err
	}
	p, err := c.loadStatusPage(ctx, a, slug, apitypes.ScopeRead, "opening an incident")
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
	state := req.State
	if state == "" {
		state = apitypes.IncidentInvestigating
	}
	draft := state == apitypes.IncidentDraft
	switch {
	case !draft && (!postable(state) || state == apitypes.IncidentResolved):
		return apitypes.StatusIncident{}, invalid("an incident opens as investigating, identified, monitoring or draft, not %q", state)
	case !draft && msg == "":
		return apitypes.StatusIncident{}, invalid("an incident's first update says what is going on: pass a message, or open it as a draft")
	}
	ims, err := c.resolveImpacts(ctx, a, p, req.Components, apitypes.KindIncident)
	if err != nil {
		return apitypes.StatusIncident{}, err
	}
	t := now()
	params := store.CreateStatusIncidentParams{PageID: p.ID, PublicID: newPublicID(), Kind: string(apitypes.KindIncident), Title: title, State: string(state),
		StartsAt: t, CreatedAt: t, CreatedBy: a.Name}
	if draft {
		params.Draft = msg
	} else {
		params.PublishedAt = &t
	}
	var row store.StatusIncident
	var first store.StatusUpdate
	err = c.store.Tx(ctx, func(q *store.Queries) error {
		var err error
		if row, err = q.CreateStatusIncident(ctx, params); err != nil {
			return err
		}
		if err := writeImpacts(ctx, q, row.ID, ims); err != nil {
			return err
		}
		if draft {
			return nil
		}
		first, err = q.CreateStatusUpdate(ctx, store.CreateStatusUpdateParams{IncidentID: row.ID, State: string(state), Body: msg, At: t, CreatedBy: a.Name})
		return err
	})
	if err != nil {
		return apitypes.StatusIncident{}, err
	}
	what := "opened incident"
	if draft {
		what = "drafted incident"
	}
	c.auditIncident(ctx, a, "incident.open", p, row.PublicID, fmt.Sprintf("%s %s %q (%s)", what, row.PublicID, title, state))
	c.incidentChanged()
	if !draft {
		c.statusHooks.Posted(ctx, p, row, first)
	}
	return c.incidentView(ctx, a, p, row)
}

func incidentNext(r store.StatusIncident) store.UpdateStatusIncidentParams {
	return store.UpdateStatusIncidentParams{ID: r.ID, Title: r.Title, State: r.State, Draft: r.Draft, StartsAt: r.StartsAt,
		EndsAt: r.EndsAt, PublishedAt: r.PublishedAt, ResolvedAt: r.ResolvedAt}
}

func writeImpacts(ctx context.Context, q *store.Queries, id int64, ims []status.Impact) error {
	if err := q.DeleteIncidentImpacts(ctx, id); err != nil {
		return err
	}
	for _, im := range ims {
		if err := q.CreateIncidentImpact(ctx, store.CreateIncidentImpactParams{IncidentID: id, ComponentID: im.Component, Impact: string(im.Impact)}); err != nil {
			return err
		}
	}
	return nil
}

func (c *Core) incidentView(ctx context.Context, a Actor, p store.StatusPage, row store.StatusIncident) (apitypes.StatusIncident, error) {
	inc, err := c.pages.Incident(ctx, row)
	if err != nil {
		return apitypes.StatusIncident{}, err
	}
	return toStatusIncident(a, inc, p.Slug, c.statusPageURL(ctx, p)), nil
}

func (c *Core) statusPageURL(ctx context.Context, p store.StatusPage) string {
	if !p.Published {
		return ""
	}
	base, err := c.publicBase(ctx)
	if err != nil {
		return ""
	}
	return c.statusAddress(p, base)
}

// GetIncident is an incident with its updates. Read scope.
func (c *Core) GetIncident(ctx context.Context, a Actor, id string) (apitypes.StatusIncident, error) {
	row, p, err := c.loadIncidentFor(ctx, a, id, apitypes.ScopeRead, "reading incidents")
	if err != nil {
		return apitypes.StatusIncident{}, err
	}
	return c.incidentView(ctx, a, p, row)
}

// UpdateIncident changes an incident's title, the components it names
// or a draft's words, without posting an update. Deploy scope.
func (c *Core) UpdateIncident(ctx context.Context, a Actor, id string, req apitypes.UpdateIncidentRequest) (apitypes.StatusIncident, error) {
	row, p, err := c.loadIncidentFor(ctx, a, id, apitypes.ScopeDeploy, "changing an incident")
	if err != nil {
		return apitypes.StatusIncident{}, err
	}
	inc, err := c.pages.Incident(ctx, row)
	if err != nil {
		return apitypes.StatusIncident{}, err
	}
	if err := c.checkIncidentScope(ctx, a, p, inc.Impacts); err != nil {
		return apitypes.StatusIncident{}, err
	}
	next := incidentNext(row)
	maint := row.Kind == string(apitypes.KindMaintenance)
	var changes []string
	if req.StartsAt != nil || req.EndsAt != nil {
		if !maint || row.ResolvedAt != nil {
			return apitypes.StatusIncident{}, conflict("only a maintenance window not finished yet has times to change")
		}
		if req.StartsAt != nil {
			if row.State != string(apitypes.MaintenanceScheduled) {
				return apitypes.StatusIncident{}, conflict("maintenance %s has started; change its end instead", row.PublicID)
			}
			next.StartsAt = req.StartsAt.UTC()
			changes = append(changes, "starts "+next.StartsAt.Format(time.RFC3339))
		}
		if req.EndsAt != nil {
			end := req.EndsAt.UTC()
			next.EndsAt = &end
			changes = append(changes, "ends "+end.Format(time.RFC3339))
		}
		end := next.StartsAt
		if next.EndsAt != nil {
			end = *next.EndsAt
		}
		if err := checkWindow(next.StartsAt, end, now()); err != nil {
			return apitypes.StatusIncident{}, err
		}
	}
	if req.Title != nil {
		t, err := cleanTitle(*req.Title)
		if err != nil {
			return apitypes.StatusIncident{}, err
		}
		if t != row.Title {
			next.Title = t
			changes = append(changes, fmt.Sprintf("title %q", t))
		}
	}
	if req.Draft != nil {
		if inc.Published() {
			return apitypes.StatusIncident{}, conflict("incident %s is published, so it has no draft; post an update instead", row.PublicID)
		}
		d, err := cleanMessage(*req.Draft)
		if err != nil {
			return apitypes.StatusIncident{}, err
		}
		if d != row.Draft {
			next.Draft = d
			changes = append(changes, "draft words")
		}
	}
	var ims []status.Impact
	if req.Components != nil {
		if ims, err = c.resolveImpacts(ctx, a, p, *req.Components, apitypes.IncidentKind(row.Kind)); err != nil {
			return apitypes.StatusIncident{}, err
		}
		changes = append(changes, "components "+impactsText(ims))
	}

	if maint && (req.StartsAt != nil || req.EndsAt != nil || req.Components != nil) {
		covers := inc.Impacts
		if req.Components != nil {
			covers = ims
		}
		if err := c.checkMaintenanceLocks(ctx, a, p, covers, "changing maintenance"); err != nil {
			return apitypes.StatusIncident{}, err
		}
	}
	if len(changes) == 0 {
		return toStatusIncident(a, inc, p.Slug, c.statusPageURL(ctx, p)), nil
	}
	err = c.store.Tx(ctx, func(q *store.Queries) error {
		if _, err := q.UpdateStatusIncident(ctx, next); err != nil {
			return err
		}
		if req.Components != nil {
			return writeImpacts(ctx, q, row.ID, ims)
		}
		return nil
	})
	if err != nil {
		return apitypes.StatusIncident{}, err
	}
	action := "incident.edit"
	if maint {
		action = "maintenance.edit"
	}
	c.auditIncident(ctx, a, action, p, row.PublicID, row.Kind+" "+row.PublicID+": "+strings.Join(changes, ", "))
	if maint {
		c.maintenanceChanged(ctx)
		c.maintenanceTick(ctx, now())
	} else {
		c.incidentChanged()
	}
	return c.GetIncident(ctx, a, row.PublicID)
}

func impactsText(ims []status.Impact) string {
	if len(ims) == 0 {
		return "none"
	}
	parts := make([]string, len(ims))
	for i, im := range ims {
		parts[i] = im.Name + " " + string(im.Impact)
	}
	return strings.Join(parts, ", ")
}

// PostIncidentUpdate posts an update, public at once: on a draft it
// publishes the incident, resolved resolves it. Deploy scope.
func (c *Core) PostIncidentUpdate(ctx context.Context, a Actor, id string, req apitypes.PostIncidentUpdateRequest) (apitypes.StatusIncident, error) {
	row, p, err := c.loadIncidentFor(ctx, a, id, apitypes.ScopeDeploy, "posting an incident update")
	if err != nil {
		return apitypes.StatusIncident{}, err
	}
	maint := row.Kind == string(apitypes.KindMaintenance)
	switch {
	case row.ResolvedAt != nil && maint:
		return apitypes.StatusIncident{}, conflict("maintenance %s is %s; schedule a new window (`dock maintenance schedule`)", row.PublicID, row.State)
	case row.ResolvedAt != nil:
		return apitypes.StatusIncident{}, conflict("incident %s is resolved; open a new one (`dock incident open`)", row.PublicID)
	case !maint && !postable(req.State):
		return apitypes.StatusIncident{}, invalid("an update's state is investigating, identified, monitoring or resolved, not %q", req.State)
	}
	action := ""
	if maint {
		if action, err = maintTransition(row.PublicID, apitypes.IncidentState(row.State), req.State); err != nil {
			return apitypes.StatusIncident{}, err
		}
	}
	msg, err := cleanMessage(req.Message)
	if err != nil {
		return apitypes.StatusIncident{}, err
	}
	if msg == "" {
		return apitypes.StatusIncident{}, invalid("an update needs a message: what the public reads")
	}
	inc, err := c.pages.Incident(ctx, row)
	if err != nil {
		return apitypes.StatusIncident{}, err
	}
	if err := c.checkIncidentScope(ctx, a, p, inc.Impacts); err != nil {
		return apitypes.StatusIncident{}, err
	}
	var ims []status.Impact
	if req.Components != nil {
		if ims, err = c.resolveImpacts(ctx, a, p, *req.Components, apitypes.IncidentKind(row.Kind)); err != nil {
			return apitypes.StatusIncident{}, err
		}
	}

	if maint && (req.State == apitypes.MaintenanceInProgress || req.State == apitypes.MaintenanceScheduled) &&
		(action == "maintenance.start" || req.Components != nil) {
		covers := inc.Impacts
		if req.Components != nil {
			covers = ims
		}
		if err := c.checkMaintenanceLocks(ctx, a, p, covers, "starting or changing maintenance"); err != nil {
			return apitypes.StatusIncident{}, err
		}
	}
	t := now()
	wasDraft := !inc.Published()
	next := incidentNext(row)
	next.State, next.Draft = string(req.State), ""
	if wasDraft {
		next.PublishedAt = &t
	}
	switch req.State {
	case apitypes.IncidentResolved, apitypes.MaintenanceCancelled:
		next.ResolvedAt = &t
	case apitypes.MaintenanceCompleted:
		next.ResolvedAt, next.EndsAt = &t, &t
	case apitypes.MaintenanceInProgress:
		if row.State == string(apitypes.MaintenanceScheduled) {
			next.StartsAt = t
		}
	default:
	}
	var posted store.StatusUpdate
	var updated store.StatusIncident
	err = c.store.Tx(ctx, func(q *store.Queries) error {
		var err error
		if updated, err = q.UpdateStatusIncident(ctx, next); err != nil {
			return err
		}
		if req.Components != nil {
			if err := writeImpacts(ctx, q, row.ID, ims); err != nil {
				return err
			}
		}
		posted, err = q.CreateStatusUpdate(ctx, store.CreateStatusUpdateParams{IncidentID: row.ID, State: string(req.State), Body: msg, At: t, CreatedBy: a.Name})
		return err
	})
	if err != nil {
		return apitypes.StatusIncident{}, err
	}
	what := "posted " + string(req.State)
	switch {
	case maint:
		what = strings.TrimPrefix(action, "maintenance.")
	case wasDraft:
		action, what = "incident.publish", "published as "+string(req.State)
	case req.State == apitypes.IncidentResolved:
		action, what = "incident.resolve", "resolved"
	default:
		action = "incident.update"
	}
	if req.Components != nil {
		what += "; components " + impactsText(ims)
	}
	c.auditIncident(ctx, a, action, p, row.PublicID, row.Kind+" "+row.PublicID+" "+what)
	if maint {
		c.maintenanceChanged(ctx)
	} else {
		c.incidentChanged()
	}
	c.statusHooks.Posted(ctx, p, updated, posted)
	return c.GetIncident(ctx, a, row.PublicID)
}

// EditIncidentUpdate fixes an update's words: the page says it was
// edited, and the audit log keeps what it said. Deploy scope.
func (c *Core) EditIncidentUpdate(ctx context.Context, a Actor, id string, update int64, req apitypes.EditIncidentUpdateRequest) (apitypes.StatusIncident, error) {
	row, p, err := c.loadIncidentFor(ctx, a, id, apitypes.ScopeDeploy, "editing an incident update")
	if err != nil {
		return apitypes.StatusIncident{}, err
	}
	u, err := c.store.GetStatusUpdate(ctx, store.GetStatusUpdateParams{ID: update, IncidentID: row.ID})
	if store.IsNotFound(err) {
		return apitypes.StatusIncident{}, notFound("incident %s has no update %d; `dock incident show %s` lists them", row.PublicID, update, row.PublicID)
	}
	if err != nil {
		return apitypes.StatusIncident{}, err
	}
	inc, err := c.pages.Incident(ctx, row)
	if err != nil {
		return apitypes.StatusIncident{}, err
	}
	if err := c.checkIncidentScope(ctx, a, p, inc.Impacts); err != nil {
		return apitypes.StatusIncident{}, err
	}
	msg, err := cleanMessage(req.Message)
	if err != nil {
		return apitypes.StatusIncident{}, err
	}
	if msg == "" {
		return apitypes.StatusIncident{}, invalid("an update needs a message: what the public reads")
	}
	if msg == u.Body {
		return toStatusIncident(a, inc, p.Slug, c.statusPageURL(ctx, p)), nil
	}
	t := now()
	if _, err := c.store.EditStatusUpdate(ctx, store.EditStatusUpdateParams{ID: u.ID, Body: msg, EditedAt: &t}); err != nil {
		return apitypes.StatusIncident{}, err
	}
	c.auditIncident(ctx, a, "incident.edit_update", p, row.PublicID,
		fmt.Sprintf("incident %s: edited update %d, which said: %s", row.PublicID, u.ID, clip(u.Body, 1000)))
	c.incidentChanged()
	return c.GetIncident(ctx, a, row.PublicID)
}

func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "…"
}

// DeleteIncident removes an incident and its updates from the page and
// its history. The page's admins: it rewrites the public record.
func (c *Core) DeleteIncident(ctx context.Context, a Actor, id string) error {
	row, p, err := c.loadIncidentFor(ctx, a, id, apitypes.ScopeAdmin, "removing an incident")
	if err != nil {
		return err
	}
	if err := c.store.DeleteStatusIncident(ctx, row.ID); err != nil {
		return err
	}
	c.auditIncident(ctx, a, "incident.delete", p, row.PublicID, fmt.Sprintf("removed %s %s %q", row.Kind, row.PublicID, row.Title))
	if row.Kind == string(apitypes.KindMaintenance) {
		c.maintenanceChanged(ctx)
	} else {
		c.incidentChanged()
	}
	return nil
}

func (c *Core) statusAlertOpened(ctx context.Context, al store.Alert) {
	kind := apitypes.AlertKind(al.Kind)
	// An outside check's uptime_down alert names no service (ADR 0055).
	if (kind != apitypes.AlertUptimeDown && kind != apitypes.AlertCrashLoop) || (al.ServiceID == nil && kind != apitypes.AlertUptimeDown) || al.MutedBy != nil {

		return
	}
	var check int64
	impact, title := apitypes.StatusPartialOutage, "Errors on %s"
	if kind == apitypes.AlertUptimeDown {
		check, _ = strconv.ParseInt(strings.TrimPrefix(al.Key, "uptime:"), 10, 64)
		impact, title = apitypes.StatusMajorOutage, "%s unavailable"
	}
	targets, err := c.store.StatusDraftTargets(ctx, store.StatusDraftTargetsParams{ServiceID: al.ServiceID, CheckID: &check})
	if err != nil {
		c.log.Error("status pages: find the components an alert is about", "alert", al.Key, "err", err)
		return
	}
	type draft struct {
		page  store.StatusDraftTargetsRow
		ims   []status.Impact
		names []string
	}
	var drafts []*draft
	seen := map[int64]bool{}
	for _, t := range targets {
		if t.Covered || seen[t.ComponentID] {
			continue
		}
		seen[t.ComponentID] = true
		if n := len(drafts); n == 0 || drafts[n-1].page.PageID != t.PageID {
			drafts = append(drafts, &draft{page: t})
		}
		d := drafts[len(drafts)-1]
		d.ims = append(d.ims, status.Impact{Component: t.ComponentID, Name: t.Name, Impact: impact})
		d.names = append(d.names, t.Name)
	}
	for _, d := range drafts {
		names := andList(d.names)
		params := store.CreateStatusIncidentParams{PageID: d.page.PageID, PublicID: newPublicID(), Kind: string(apitypes.KindIncident), Title: clip(fmt.Sprintf(title, names), statusMaxTitle),
			State: string(apitypes.IncidentDraft), Draft: "We are investigating problems with " + names + ".",
			StartsAt: al.OpenedAt, AlertID: &al.ID, CreatedAt: now(), CreatedBy: statusDraftBy}
		var row store.StatusIncident
		err := c.store.Tx(ctx, func(q *store.Queries) error {
			var err error
			if row, err = q.CreateStatusIncident(ctx, params); err != nil {
				return err
			}
			return writeImpacts(ctx, q, row.ID, d.ims)
		})
		if err != nil {
			c.log.Error("status pages: draft an incident", "alert", al.Key, "page", d.page.Slug, "err", err)
			continue
		}
		p := store.StatusPage{ID: d.page.PageID, OrgID: d.page.OrgID, Slug: d.page.Slug}
		c.auditIncident(ctx, System, "incident.draft", p, row.PublicID,
			fmt.Sprintf("Dock drafted incident %s %q from alert %s %q", row.PublicID, row.Title, al.Kind, al.Title))
	}
}

func andList(names []string) string {
	if len(names) < 2 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

func (c *Core) statusAlertResolved(ctx context.Context, al store.Alert) {
	kind := apitypes.AlertKind(al.Kind)
	if kind != apitypes.AlertUptimeDown && kind != apitypes.AlertCrashLoop {
		return
	}
	rows, err := c.store.DeleteAlertDrafts(ctx, &al.ID)
	if err != nil {
		c.log.Error("status pages: remove an alert's drafts", "alert", al.Key, "err", err)
		return
	}
	for _, r := range rows {
		p, err := c.store.GetStatusPageByID(ctx, r.PageID)
		if err != nil {
			continue
		}
		c.auditIncident(ctx, System, "incident.delete", p, r.PublicID,
			fmt.Sprintf("Dock removed draft incident %s %q: its alert resolved first", r.PublicID, r.Title))
	}
}

// PublicStatusIncident is one published incident of the published page
// with ID page, as anyone sees it, and the page's title. CodeNotFound for
// anything else.
func (c *Core) PublicStatusIncident(ctx context.Context, page int64, id string) (apitypes.PublicIncident, string, error) {
	if !ValidPublicID(id) {
		return apitypes.PublicIncident{}, "", notFound("no status page here")
	}
	return c.pages.PublicIncident(ctx, page, id)
}

// PublicStatusHistory is every published incident of the published page
// with ID page, newest first (status.Service.History).
func (c *Core) PublicStatusHistory(ctx context.Context, page int64) (apitypes.PublicStatusHistory, error) {
	return c.pages.History(ctx, page)
}

// PublicStatusFeed is the newest posted updates of the published page
// with ID page, for its Atom feed.
func (c *Core) PublicStatusFeed(ctx context.Context, page int64) (apitypes.PublicStatusFeed, error) {
	return c.pages.Feed(ctx, page)
}
