package core

import (
	"context"
	"encoding/json"
	"strconv"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/errorissues"
	"github.com/NordTempo/tempoDock/internal/core/perms"
	"github.com/NordTempo/tempoDock/internal/store"
)

// The errors page and a service's Errors view (ADR 0062): an org's error
// issues, read in a fixed number of queries however many services it
// has: the issues, their hourly counts for the trends, and the facets.
// Issues of archived services, environments and projects are hidden.

const (
	defaultErrorList = 200
	maxErrorList     = 500
)

// ErrorFilter picks the issues ListErrors returns. Service needs Project
// and Environment; Environment alone is that environment of every
// project.
type ErrorFilter struct {
	Project, Environment, Service string
	// State is open (the default: not resolved), resolved or all.
	State string
	// Limit is how many issues at most: defaultErrorList by default,
	// maxErrorList at most.
	Limit int
	// Since, when set, marks the issues that changed since then and adds
	// the releases that went live there since then. SinceSeen sets it to the
	// actor's seen time, or 24 hours ago without one.
	Since     time.Time
	SinceSeen bool
	// NoFacets leaves the facets out, for a caller that doesn't show
	// them: they count every open issue of the org, whatever f picks.
	NoFacets bool
}

var errorStates = map[string]int64{"": 1, "open": 1, "resolved": 2, "all": 0}

// ListErrors returns the issues of the actor's org that match f, new
// first, then regressed, then ongoing (and resolved), each by last seen;
// and, unless f.NoFacets, the facets of every live service with open
// issues in f's environment, whatever project and service f names. The
// list holds the most recently seen issues of the filter, at most f.Limit
// of them (Truncated says there were more). A token limited to a project
// or an environment sees only issues there.
func (c *Core) ListErrors(ctx context.Context, a Actor, f ErrorFilter) (apitypes.ErrorList, error) {
	q, err := c.errorQuery(ctx, a, f)
	if err != nil {
		return apitypes.ErrorList{}, err
	}
	return c.errorIssues.List(ctx, q)
}

func (c *Core) errorQuery(ctx context.Context, a Actor, f ErrorFilter) (errorissues.ListQuery, error) {
	const action = "reading errors"
	if err := a.require(apitypes.ScopeRead, action); err != nil {
		return errorissues.ListQuery{}, err
	}
	state, ok := errorStates[f.State]
	if !ok {
		return errorissues.ListQuery{}, invalid("state %q: pass open, resolved or all", f.State)
	}
	limit := f.Limit
	if limit <= 0 {
		limit = defaultErrorList
	}
	limit = min(limit, maxErrorList)
	var seen errorissues.Seen
	if f.SinceSeen {
		var err error
		if seen, err = c.errorIssues.Seen(ctx, a.UserID, a.OrgID); err != nil {
			return errorissues.ListQuery{}, err
		}
		f.Since = seen.Since
	}
	// Errors are logs: logs.read where each one is (ADR 0080).
	kinds, err := c.envKinds(ctx, a)
	if err != nil {
		return errorissues.ListQuery{}, err
	}
	reads := func(project, env int64) bool {
		return a.canSee(a.OrgID, project, env) && a.holdsAt(perms.LogsRead, project, env, kinds[env])
	}
	rows, err := c.errorIssueRows(ctx, a, f, state, int64(limit+1), reads)
	if err != nil {
		return errorissues.ListQuery{}, err
	}
	env := f.Environment
	if a.EnvironmentID != 0 {
		env = a.EnvironmentName
	}
	return errorissues.ListQuery{
		Org: a.OrgID, Rows: rows, Limit: limit, NoFacets: f.NoFacets, Project: f.Project, Environment: env, Service: f.Service, Since: f.Since, Seen: seen,
		Reads: reads,
		Sees:  func(project, env int64) bool { return a.canSee(a.OrgID, project, env) },
	}, nil
}

func (c *Core) errorIssueRows(ctx context.Context, a Actor, f ErrorFilter, state, maxRows int64, reads func(project, env int64) bool) ([]errorissues.Row, error) {
	const action = "reading errors"
	hidden, err := c.hiddenEnvs(ctx, a, reads)
	if err != nil {
		return nil, err
	}
	switch {
	case f.Service != "":
		if f.Project == "" || f.Environment == "" {
			return nil, invalid("a service's errors need its project and environment too")
		}
		ss, err := c.serviceFor(ctx, a, ServiceRef{f.Project, f.Environment, f.Service}, apitypes.ScopeRead, action)
		if err != nil {
			return nil, err
		}
		rows, err := c.store.ListServiceErrorIssues(ctx, store.ListServiceErrorIssuesParams{ServiceID: ss.svc.ID, State: state, MaxRows: maxRows})
		return convertRows(rows, func(r store.ListServiceErrorIssuesRow) errorissues.Row { return errorissues.Row(r) }), err
	case f.Project != "" || a.ProjectID != 0:
		id := a.ProjectID
		if f.Project != "" {
			p, err := c.projectFor(ctx, a, f.Project, apitypes.ScopeRead, action)
			if err != nil {
				return nil, err
			}
			id = p.ID
		}
		env := f.Environment
		if a.EnvironmentID != 0 {
			env = a.EnvironmentName
		}
		rows, err := c.store.ListProjectErrorIssues(ctx, store.ListProjectErrorIssuesParams{ProjectID: id, Environment: env, State: state, HiddenEnvironments: hidden, MaxRows: maxRows})
		return convertRows(rows, func(r store.ListProjectErrorIssuesRow) errorissues.Row { return errorissues.Row(r) }), err
	}
	if state == errorStates["open"] {
		return c.store.ListOrgOpenErrorIssues(ctx, store.ListOrgOpenErrorIssuesParams{OrgID: a.OrgID, Environment: f.Environment, HiddenEnvironments: hidden, MaxRows: maxRows})
	}
	rows, err := c.store.ListOrgErrorIssues(ctx, store.ListOrgErrorIssuesParams{OrgID: a.OrgID, Environment: f.Environment, State: state, HiddenEnvironments: hidden, MaxRows: maxRows})
	return convertRows(rows, func(r store.ListOrgErrorIssuesRow) errorissues.Row { return errorissues.Row(r) }), err
}

// hiddenEnvs are the org's environments whose errors a can't read, as a
// JSON array of IDs.
func (c *Core) hiddenEnvs(ctx context.Context, a Actor, reads func(project, env int64) bool) (string, error) {
	ids := []int64{}
	if a.hasGrants {
		envs, err := c.store.ListOrgEnvironments(ctx, a.OrgID)
		if err != nil {
			return "", err
		}
		for _, e := range envs {
			if !reads(e.ProjectID, e.ID) {
				ids = append(ids, e.ID)
			}
		}
	}
	b, err := json.Marshal(ids)
	return string(b), err
}

func convertRows[T, U any](rows []T, conv func(T) U) []U {
	out := make([]U, len(rows))
	for i, r := range rows {
		out[i] = conv(r)
	}
	return out
}

// GetError returns one issue of the actor's org with its latest sample.
func (c *Core) GetError(ctx context.Context, a Actor, id int64) (apitypes.ErrorIssueDetail, error) {
	if err := a.require(apitypes.ScopeRead, "reading errors"); err != nil {
		return apitypes.ErrorIssueDetail{}, err
	}
	r, err := c.errorIssue(ctx, a, id)
	if err != nil {
		return apitypes.ErrorIssueDetail{}, err
	}
	d, err := c.errorIssues.Detail(ctx, r)
	if err != nil {
		return d, err
	}
	d.LatestTrace = c.errorTrace(ctx, r.ErrorIssue)
	return d, ctx.Err()
}

func (c *Core) errorTrace(ctx context.Context, i store.ErrorIssue) *apitypes.TraceRef {
	cl, _ := c.tracesClient()
	if cl == nil || apitypes.ErrorSource(i.Source) != apitypes.ErrorFromLogs {
		return nil
	}
	res, err := cl.ErrorTrace(ctx, analytics.ErrorTraceQuery{
		Org: i.OrgID, Services: []int64{i.ServiceID}, Fingerprint: i.Fingerprint,
		From: i.LastSeen.Add(-time.Hour).UnixMicro(), To: i.LastSeen.Add(5 * time.Minute).UnixMicro(),
	})
	if err != nil || res.Trace.IsZero() {
		return nil
	}
	return &apitypes.TraceRef{ID: res.Trace.String(), At: time.UnixMicro(res.Start).UTC()}
}

func (c *Core) errorIssue(ctx context.Context, a Actor, id int64) (store.GetErrorIssueRow, error) {
	r, err := c.store.GetErrorIssue(ctx, id)
	missing := notFound("error %d not found; `dock errors` lists the open ones", id)
	if store.IsNotFound(err) {
		return r, missing
	}
	if err != nil {
		return r, err
	}
	i := r.ErrorIssue
	if r.Archived != 0 || !a.canSee(i.OrgID, i.ProjectID, i.EnvironmentID) || a.OrgID != 0 && a.OrgID != i.OrgID {
		return r, missing
	}
	// Errors are logs: logs.read where it is (ADR 0080).
	kind, err := c.envKindOf(ctx, a, i.EnvironmentID)
	if err != nil {
		return r, err
	}
	if !a.holdsAt(perms.LogsRead, i.ProjectID, i.EnvironmentID, kind) {
		return r, missing
	}
	return r, nil
}

// ResolveError marks an issue resolved by the actor (deploy scope in its
// environment, which a lock holds tokens to), and resolves its alerts.
// If it is seen again it regresses. Resolving a resolved issue changes
// nothing.
func (c *Core) ResolveError(ctx context.Context, a Actor, id int64) (apitypes.ErrorIssue, error) {
	return c.changeError(ctx, a, id, "resolving errors", func(i store.ErrorIssue, by string, t time.Time) (int64, string, error) {
		if i.ResolvedAt != nil {
			return 0, "", nil
		}
		n, err := c.store.ResolveErrorIssue(ctx, store.ResolveErrorIssueParams{ResolvedAt: &t, ResolvedBy: by, ID: i.ID})
		return n, "resolve", err
	})
}

// IgnoreError ignores an issue, with ResolveError's permission: until
// req's time, for its count of more errors, until it spikes, or for good.
// An ignored issue is resolved, its alerts too; seen again, it counts but
// stays ignored. Seen after its time or count it comes back, regressed,
// and alerts; spiking, it comes back with a spike alert. Ignoring an
// ignored issue changes how long.
func (c *Core) IgnoreError(ctx context.Context, a Actor, id int64, req apitypes.IgnoreErrorRequest) (apitypes.ErrorIssue, error) {
	set := 0
	for _, on := range []bool{req.Until != nil, req.More != 0, req.Spike} {
		if on {
			set++
		}
	}
	switch {
	case set > 1:
		return apitypes.ErrorIssue{}, invalid("ignore until a time, for more errors or until it spikes: one of them")
	case req.More < 0:
		return apitypes.ErrorIssue{}, invalid("more errors must be at least 1")
	case req.Until != nil && !req.Until.After(now()):
		return apitypes.ErrorIssue{}, invalid("ignore until a time to come, not %s", req.Until.UTC().Format(time.RFC3339))
	}
	return c.changeError(ctx, a, id, "ignoring errors", func(i store.ErrorIssue, by string, t time.Time) (int64, string, error) {
		p := store.IgnoreErrorIssueParams{At: &t, By: by, ID: i.ID, UntilSpike: req.Spike}
		if req.Until != nil {
			p.Until = new(req.Until.UTC())
		}
		if req.More > 0 {
			p.UntilCount = i.Count + req.More
		}
		n, err := c.store.IgnoreErrorIssue(ctx, p)
		return n, "ignore", err
	})
}

// UnignoreError stops ignoring an issue, with ResolveError's permission.
// It stays resolved: seen again, it regresses.
func (c *Core) UnignoreError(ctx context.Context, a Actor, id int64) (apitypes.ErrorIssue, error) {
	return c.changeError(ctx, a, id, "ignoring errors", func(i store.ErrorIssue, _ string, _ time.Time) (int64, string, error) {
		n, err := c.store.UnignoreErrorIssue(ctx, i.ID)
		return n, "unignore", err
	})
}

// ReopenError opens a resolved or ignored issue again, with ResolveError's
// permission: it is as it was before, but for the alerts that closed with
// it. Reopening an open issue changes nothing.
func (c *Core) ReopenError(ctx context.Context, a Actor, id int64) (apitypes.ErrorIssue, error) {
	return c.changeError(ctx, a, id, "reopening errors", func(i store.ErrorIssue, _ string, _ time.Time) (int64, string, error) {
		n, err := c.store.UndoErrorIssue(ctx, i.ID)
		return n, "reopen", err
	})
}

var errorVerbs = map[string]string{"resolve": "resolved", "ignore": "ignored", "unignore": "unignored", "reopen": "reopened"}

// changeError checks the actor may change issue id (deploy in its
// environment), runs change, and when it changed a row audits
// error.<verb> and, if that closed the issue, resolves its alerts.
func (c *Core) changeError(ctx context.Context, a Actor, id int64, action string,
	change func(i store.ErrorIssue, by string, t time.Time) (int64, string, error)) (apitypes.ErrorIssue, error) {
	if err := a.requireScope(apitypes.ScopeDeploy, action); err != nil {
		return apitypes.ErrorIssue{}, err
	}
	r, err := c.errorIssue(ctx, a, id)
	if err != nil {
		return apitypes.ErrorIssue{}, err
	}
	i := r.ErrorIssue
	p, err := c.store.GetProject(ctx, i.ProjectID)
	if err != nil {
		return apitypes.ErrorIssue{}, err
	}
	e, err := c.store.GetEnvironment(ctx, i.EnvironmentID)
	if err != nil {
		return apitypes.ErrorIssue{}, err
	}
	if err := a.checkEnv(apitypes.ScopeDeploy, action, p, e); err != nil {
		return apitypes.ErrorIssue{}, err
	}
	t := now()
	n, verb, err := change(i, a.Name, t)
	if err != nil {
		return apitypes.ErrorIssue{}, err
	}
	if n > 0 {
		if verb != "unignore" && verb != "reopen" {
			c.errorIssues.ResolveAlerts(ctx, i, e.Name, t)
		}
		c.audit(ctx, a, "error."+verb, &p, &e, serviceKey(p.Name, e.Name, r.Service)+" error "+strconv.FormatInt(i.ID, 10),
			errorVerbs[verb]+" error: "+errorissues.CutText(i.Title, 120))
		if r, err = c.store.GetErrorIssue(ctx, id); err != nil {
			return apitypes.ErrorIssue{}, err
		}
	}
	return c.errorIssues.Issue(ctx, r)
}

// What changed since a person last looked at their org's errors (ADR
// 2026-12-18-errors-page-shows-what-changed).

// ErrorChanges returns the actor's seen time in its org and how many of
// the open issues ListErrors holds are new, came back or began to spike
// since then: since 24 hours ago for a person who never looked and a
// token of no one.
func (c *Core) ErrorChanges(ctx context.Context, a Actor) (apitypes.ErrorChanges, error) {
	q, err := c.errorQuery(ctx, a, ErrorFilter{SinceSeen: true})
	if err != nil {
		return apitypes.ErrorChanges{}, err
	}
	issues, err := c.errorIssues.Marks(ctx, q)
	if err != nil {
		return apitypes.ErrorChanges{}, err
	}
	out := apitypes.ErrorChanges{SeenAt: q.Seen.At, Since: q.Since.UTC()}
	for _, i := range issues {
		if i.Changed {
			out.Changes++
		}
	}
	return out, nil
}

// MarkErrorsSeen moves the person's seen time in the actor's org to now,
// noting the issues spiking now, and returns it, with no changes left.
func (c *Core) MarkErrorsSeen(ctx context.Context, a Actor) (apitypes.ErrorChanges, error) {
	if err := a.require(apitypes.ScopeRead, "reading errors"); err != nil {
		return apitypes.ErrorChanges{}, err
	}
	if a.UserID == 0 || a.OrgID == 0 {
		return apitypes.ErrorChanges{}, invalid("only a person in an organization has a seen time for its errors")
	}
	t := now().UTC()
	q, err := c.errorQuery(ctx, a, ErrorFilter{})
	if err != nil {
		return apitypes.ErrorChanges{}, err
	}
	issues, err := c.errorIssues.Marks(ctx, q)
	if err != nil {
		return apitypes.ErrorChanges{}, err
	}
	spiking := []int64{}
	for _, i := range issues {
		if i.Spike != nil {
			spiking = append(spiking, i.ID)
		}
	}
	if err := c.errorIssues.MarkSeen(ctx, a.UserID, a.OrgID, t, spiking); err != nil {
		return apitypes.ErrorChanges{}, err
	}
	return apitypes.ErrorChanges{SeenAt: &t, Since: t}, nil
}
