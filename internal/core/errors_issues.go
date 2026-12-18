package core

import (
	"cmp"
	"context"
	"encoding/json"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/store"
)

// The errors page and a service's Errors tab (ADR 0062): an org's error
// issues, read in a fixed number of queries however many services it
// has: the issues, the org's hourly counts for their trends, and the
// facets. Issues of archived services, environments and projects are
// hidden.

const (
	defaultErrorList = 200
	maxErrorList     = 500

	errorTrendHours = 24

	errorSpikeMin   = 20
	errorSpikeTimes = 10

	maxErrorReleases = 100

	errorQuietFor = 7 * 24 * time.Hour
	errorKeepFor  = 30 * 24 * time.Hour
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
	// the releases that went live since then. SinceSeen sets it to the
	// actor's seen time, or 24 hours ago without one.
	Since     time.Time
	SinceSeen bool
}

var errorStates = map[string]int64{"": 1, "open": 1, "resolved": 2, "all": 0}

type issueRow = store.ListOrgErrorIssuesRow

// ListErrors returns the issues of the actor's org that match f, new
// first, then regressed, then ongoing (and resolved), each by last seen;
// and the facets of every live service with open issues in f's
// environment, whatever project and service f names. The list holds the
// most recently seen issues of the filter, at most f.Limit of them
// (Truncated says there were more). A token limited to a project or an
// environment sees only issues there.
func (c *Core) ListErrors(ctx context.Context, a Actor, f ErrorFilter) (apitypes.ErrorList, error) {
	const action = "reading errors"
	if err := a.require(apitypes.ScopeRead, action); err != nil {
		return apitypes.ErrorList{}, err
	}
	state, ok := errorStates[f.State]
	if !ok {
		return apitypes.ErrorList{}, invalid("state %q: pass open, resolved or all", f.State)
	}
	limit := f.Limit
	if limit <= 0 {
		limit = defaultErrorList
	}
	limit = min(limit, maxErrorList)
	var seen errorSeen
	if f.SinceSeen {
		var err error
		if seen, err = c.errorSeen(ctx, a); err != nil {
			return apitypes.ErrorList{}, err
		}
		f.Since = seen.since
	}
	rows, err := c.errorIssueRows(ctx, a, f, state, int64(limit+1))
	if err != nil {
		return apitypes.ErrorList{}, err
	}
	// Errors are logs: logs.read where each one is (ADR 0080).
	kinds, err := c.envKinds(ctx, a)
	if err != nil {
		return apitypes.ErrorList{}, err
	}
	reads := func(project, env int64) bool {
		return a.canSee(a.OrgID, project, env) && a.holdsAt(PermLogsRead, project, env, kinds[env])
	}
	rows = slices.DeleteFunc(rows, func(r issueRow) bool { return !reads(r.ProjectID, r.EnvironmentID) })
	out := apitypes.ErrorList{Issues: make([]apitypes.ErrorIssue, 0, min(len(rows), limit)), Facets: []apitypes.ErrorFacet{}}
	if len(rows) > limit {
		rows, out.Truncated = rows[:limit], true
	}

	t := now()
	since := trendStart(t)
	counts, err := c.store.ListOrgErrorCounts(ctx, store.ListOrgErrorCountsParams{SinceHour: since, OrgID: a.OrgID, SeenSince: time.Unix(since, 0).UTC()})
	if err != nil {
		return apitypes.ErrorList{}, err
	}
	trends := make(map[int64][]int64, len(rows))
	for _, r := range rows {
		trends[r.ID] = nil
	}
	for _, n := range counts {
		if tr, ok := trends[n.IssueID]; ok {
			if tr == nil {
				tr = make([]int64, errorTrendHours)
				trends[n.IssueID] = tr
			}
			addTrend(tr, since, n.Hour, n.Count)
		}
	}
	week, err := c.errorWeeks(ctx, rows, trends, t)
	if err != nil {
		return apitypes.ErrorList{}, err
	}
	for _, r := range rows {
		i := toErrorIssue(r, trends[r.ID], week[r.ID], t)
		i.Changed = !f.Since.IsZero() && seen.changed(r, i, f.Since)
		out.Issues = append(out.Issues, i)
	}
	slices.SortStableFunc(out.Issues, func(x, y apitypes.ErrorIssue) int {
		return cmp.Or(cmp.Compare(stateRank(x.State), stateRank(y.State)), y.LastSeen.Compare(x.LastSeen))
	})

	env := f.Environment
	if a.EnvironmentID != 0 {
		env = a.EnvironmentName
	}
	facets, err := c.store.ListErrorFacets(ctx, store.ListErrorFacetsParams{
		NewSince: t.Add(-errorNewFor), SinceHour: since, OrgID: a.OrgID, Environment: env,
	})
	if err != nil {
		return apitypes.ErrorList{}, err
	}
	for _, r := range facets {
		if reads(r.ProjectID, r.EnvironmentID) {
			out.Facets = append(out.Facets, apitypes.ErrorFacet{
				Project: r.Project, Environment: r.Environment, Service: r.Service,
				Issues: int(r.Issues), New: int(r.NewIssues), Events: r.Events,
			})
		}
	}
	if !f.Since.IsZero() {
		out.Since, out.SeenAt = new(f.Since.UTC()), seen.at
		if out.Releases, err = c.releasesLive(ctx, a, f.Since); err != nil {
			return apitypes.ErrorList{}, err
		}
	}
	slices.SortFunc(out.Facets, func(x, y apitypes.ErrorFacet) int {
		return cmp.Or(cmp.Compare(x.Project, y.Project), cmp.Compare(x.Environment, y.Environment), cmp.Compare(x.Service, y.Service))
	})
	return out, nil
}

func (c *Core) errorIssueRows(ctx context.Context, a Actor, f ErrorFilter, state, maxRows int64) ([]issueRow, error) {
	const action = "reading errors"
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
		return convertRows(rows, func(r store.ListServiceErrorIssuesRow) issueRow { return issueRow(r) }), err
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
		rows, err := c.store.ListProjectErrorIssues(ctx, store.ListProjectErrorIssuesParams{ProjectID: id, Environment: env, State: state, MaxRows: maxRows})
		return convertRows(rows, func(r store.ListProjectErrorIssuesRow) issueRow { return issueRow(r) }), err
	}
	return c.store.ListOrgErrorIssues(ctx, store.ListOrgErrorIssuesParams{OrgID: a.OrgID, Environment: f.Environment, State: state, MaxRows: maxRows})
}

// errorWeeks sums the errors in usualWindow of the issues whose last
// hours could make a spike, the only ones whose usual rate matters.
func (c *Core) errorWeeks(ctx context.Context, rows []issueRow, trends map[int64][]int64, t time.Time) (map[int64]int64, error) {
	var ids []int64
	for _, r := range rows {
		if tr := trends[r.ID]; len(tr) > 0 && max(tr[len(tr)-1], tr[len(tr)-2]) >= errorSpikeMin && errorState(r, t) == apitypes.ErrorOngoing {
			ids = append(ids, r.ID)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	from, before := usualWindow(t)
	sums, err := c.store.SumErrorCounts(ctx, store.SumErrorCountsParams{Ids: ids, FromHour: from, BeforeHour: before})
	week := make(map[int64]int64, len(sums))
	for _, n := range sums {
		week[n.IssueID] = n.Count
	}
	return week, err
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
	t := now()
	d, err := c.errorDetail(ctx, r, t)
	if err != nil {
		return d, err
	}
	d.LatestTrace = c.errorTrace(ctx, r.ErrorIssue)
	i := r.ErrorIssue
	from, _ := usualWindow(t)
	since := time.Unix(from, 0).UTC()
	rels, err := c.store.ListServiceReleasesLive(ctx, store.ListServiceReleasesLiveParams{ServiceID: i.ServiceID, Since: &since, MaxRows: maxErrorReleases})
	if err != nil {
		return d, err
	}
	d.Releases = make([]apitypes.ErrorRelease, 0, len(rels))
	for _, rel := range rels {
		if rel.FinishedAt != nil {
			d.Releases = append(d.Releases, apitypes.ErrorRelease{Project: r.Project, Environment: r.Environment, Service: r.Service,
				Number: rel.Number, Source: rel.Source, LiveAt: rel.FinishedAt.UTC()})
		}
	}
	if group, ok := strings.CutPrefix(i.Fingerprint, frontendPrefix); ok {
		if site, err := c.store.LiveSiteOfService(ctx, &i.ServiceID); err == nil {
			d.Site, d.Group = site.Name, group
		}
	}
	return d, nil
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

func (c *Core) errorDetail(ctx context.Context, r store.GetErrorIssueRow, t time.Time) (apitypes.ErrorIssueDetail, error) {
	since := trendStart(t)
	from, before := usualWindow(t)
	counts, err := c.store.ListErrorIssueCounts(ctx, store.ListErrorIssueCountsParams{IssueID: r.ErrorIssue.ID, Hour: from})
	if err != nil {
		return apitypes.ErrorIssueDetail{}, err
	}
	var trend []int64
	var week int64
	hours := make([]int64, (since-from)/3600+errorTrendHours)
	for _, n := range counts {
		addTrend(hours, from, n.Hour, n.Count)
		if n.Hour < before {
			week += n.Count
		}
		if n.Hour >= since {
			if trend == nil {
				trend = make([]int64, errorTrendHours)
			}
			addTrend(trend, since, n.Hour, n.Count)
		}
	}
	i := r.ErrorIssue
	row := issueRow{
		ID: i.ID, Fingerprint: i.Fingerprint, Source: i.Source, Title: i.Title, Culprit: i.Culprit, Count: i.Count,
		FirstSeen: i.FirstSeen, LastSeen: i.LastSeen, FirstRelease: i.FirstRelease, LastRelease: i.LastRelease,
		ResolvedAt: i.ResolvedAt, ResolvedBy: i.ResolvedBy, RegressedAt: i.RegressedAt,
		IgnoredAt: i.IgnoredAt, IgnoredBy: i.IgnoredBy,
		IgnoredUntil: i.IgnoredUntil, IgnoredUntilCount: i.IgnoredUntilCount, IgnoredUntilSpike: i.IgnoredUntilSpike,
		ProjectID: i.ProjectID, EnvironmentID: i.EnvironmentID, ServiceID: i.ServiceID,
		Project: r.Project, Environment: r.Environment, Service: r.Service,
	}
	return apitypes.ErrorIssueDetail{ErrorIssue: toErrorIssue(row, trend, week, t), Sample: i.Sample, Week: hours, WeekFrom: time.Unix(from, 0).UTC(), Releases: []apitypes.ErrorRelease{}}, nil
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
	if !a.holdsAt(PermLogsRead, i.ProjectID, i.EnvironmentID, kind) {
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

// changeError checks the actor may change issue id (deploy in its
// environment), runs change, and when it changed a row resolves the
// issue's alerts and audits error.<verb>.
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
		if verb != "unignore" {
			c.resolveIssueAlerts(ctx, i, e.Name, t)
		}
		c.audit(ctx, a, "error."+verb, &p, &e, serviceKey(p.Name, e.Name, r.Service)+" error "+strconv.FormatInt(i.ID, 10),
			verb+"d error: "+cutText(i.Title, 120))
		if r, err = c.store.GetErrorIssue(ctx, id); err != nil {
			return apitypes.ErrorIssue{}, err
		}
	}
	d, err := c.errorDetail(ctx, r, now())
	return d.ErrorIssue, err
}

func trendStart(t time.Time) int64 {
	return t.Truncate(time.Hour).Unix() - (errorTrendHours-1)*3600
}

func addTrend(trend []int64, since, hour, n int64) {
	if i := (hour - since) / 3600; i >= 0 && i < int64(len(trend)) {
		trend[i] += n
	}
}

// usualWindow is the hours an issue's usual rate counts, from up to
// before: the week of kept counts before the last two hours.
func usualWindow(t time.Time) (from, before int64) {
	hour := t.Truncate(time.Hour).Unix()
	return hour - (7*24-1)*3600, hour - 3600
}

// usualRate is an issue's errors per hour in usualWindow, counting only
// the hours since it was first seen.
func usualRate(week int64, firstSeen, t time.Time) float64 {
	from, before := usualWindow(t)
	hours := (before - max(from, firstSeen.Truncate(time.Hour).Unix())) / 3600
	return math.Round(float64(week)/float64(max(1, hours))*100) / 100
}

// errorSpike is an issue's spike, or nil when it doesn't spike: it is a
// day old or more, and the last full hour or the one running has at
// least errorSpikeMin errors and errorSpikeTimes its usual rate. The
// spike began at the first hour of that run.
func errorSpike(trend []int64, week int64, firstSeen, t time.Time) *apitypes.ErrorSpike {
	if t.Sub(firstSeen) < errorNewFor || len(trend) < 2 {
		return nil
	}
	usual := usualRate(week, firstSeen, t)
	hits := func(n int64) bool { return n >= errorSpikeMin && float64(n) >= errorSpikeTimes*usual }
	i := len(trend) - 1
	if !hits(trend[i]) {
		i--
	}
	if i < 0 || !hits(trend[i]) {
		return nil
	}
	for i > 0 && hits(trend[i-1]) {
		i--
	}
	return &apitypes.ErrorSpike{Since: time.Unix(trendStart(t)+int64(i)*3600, 0).UTC(), Usual: usual}
}

// ignoreEnds says an ignored issue with count errors is no longer
// ignored at t: its time passed or its count was reached.
func ignoreEnds(until *time.Time, untilCount, count int64, t time.Time) bool {
	return until != nil && !t.Before(*until) || untilCount > 0 && count >= untilCount
}

func errorState(r issueRow, t time.Time) apitypes.ErrorState {
	switch {
	case r.IgnoredAt != nil && !ignoreEnds(r.IgnoredUntil, r.IgnoredUntilCount, r.Count, t):
		return apitypes.ErrorIgnored
	case r.ResolvedAt != nil:
		return apitypes.ErrorResolved
	case r.RegressedAt != nil:
		return apitypes.ErrorRegressed
	case t.Sub(r.FirstSeen) < errorNewFor:
		return apitypes.ErrorNew
	}
	return apitypes.ErrorOngoing
}

// issueState is a stored issue's state at t.
func issueState(i store.ErrorIssue, t time.Time) apitypes.ErrorState {
	return errorState(issueRow{FirstSeen: i.FirstSeen, ResolvedAt: i.ResolvedAt, RegressedAt: i.RegressedAt, IgnoredAt: i.IgnoredAt,
		IgnoredUntil: i.IgnoredUntil, IgnoredUntilCount: i.IgnoredUntilCount, Count: i.Count}, t)
}

func stateRank(s apitypes.ErrorState) int {
	return slices.Index([]apitypes.ErrorState{apitypes.ErrorNew, apitypes.ErrorRegressed, apitypes.ErrorOngoing, apitypes.ErrorResolved, apitypes.ErrorIgnored}, s)
}

// toErrorIssue is an issue with its last 24 hours' trend and its
// errors in usualWindow (week).
func toErrorIssue(r issueRow, trend []int64, week int64, t time.Time) apitypes.ErrorIssue {
	if trend == nil {
		trend = make([]int64, errorTrendHours)
	}
	state := errorState(r, t)
	var spike *apitypes.ErrorSpike
	if state == apitypes.ErrorOngoing {
		spike = errorSpike(trend, week, r.FirstSeen, t)
	}
	out := apitypes.ErrorIssue{
		ID: r.ID, Fingerprint: r.Fingerprint, Source: apitypes.ErrorSource(r.Source), State: state,
		Title: r.Title, Culprit: r.Culprit, Project: r.Project, Environment: r.Environment, Service: r.Service,
		Count: r.Count, Trend: trend, FirstSeen: r.FirstSeen, LastSeen: r.LastSeen,
		FirstRelease: r.FirstRelease, LastRelease: r.LastRelease, ResolvedAt: r.ResolvedAt, ResolvedBy: r.ResolvedBy,
		IgnoredAt: r.IgnoredAt, IgnoredBy: r.IgnoredBy, RegressedAt: r.RegressedAt,
		Spike: spike,
	}
	if state == apitypes.ErrorIgnored {
		out.IgnoredUntil, out.IgnoredUntilCount, out.IgnoredUntilSpike = r.IgnoredUntil, r.IgnoredUntilCount, r.IgnoredUntilSpike
	}
	return out
}

func (c *Core) retainErrors(ctx context.Context, t time.Time) (resolved, pruned int64, err error) {
	if resolved, err = c.store.AutoResolveErrorIssues(ctx, store.AutoResolveErrorIssuesParams{Now: new(t.UTC()), Cutoff: t.Add(-errorQuietFor).UTC()}); err != nil {
		return 0, 0, err
	}
	if pruned, err = c.store.PruneErrorIssues(ctx, store.PruneErrorIssuesParams{Cutoff: t.Add(-errorKeepFor).UTC(), Now: new(t.UTC())}); err != nil {
		return resolved, 0, err
	}
	_, err = c.store.PruneErrorCounts(ctx, t.Add(-errorQuietFor).Unix())
	return resolved, pruned, err
}

func (c *Core) releaseNewErrors(ctx context.Context, serviceID, number int64) (int, error) {
	n, err := c.store.CountReleaseNewErrors(ctx, store.CountReleaseNewErrorsParams{ServiceID: serviceID, FirstRelease: number})
	return int(n), err
}

// What changed since a person last looked at their org's errors (ADR
// 2026-12-18-errors-page-shows-what-changed).

// ErrorChanges returns the actor's seen time in its org and how many of
// the open issues ListErrors holds are new, came back or began to spike
// since then: since 24 hours ago for a person who never looked and a
// token of no one.
func (c *Core) ErrorChanges(ctx context.Context, a Actor) (apitypes.ErrorChanges, error) {
	list, err := c.ListErrors(ctx, a, ErrorFilter{SinceSeen: true})
	if err != nil {
		return apitypes.ErrorChanges{}, err
	}
	out := apitypes.ErrorChanges{SeenAt: list.SeenAt, Since: *list.Since}
	for _, i := range list.Issues {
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
	list, err := c.ListErrors(ctx, a, ErrorFilter{})
	if err != nil {
		return apitypes.ErrorChanges{}, err
	}
	spiking := []int64{}
	for _, i := range list.Issues {
		if i.Spike != nil {
			spiking = append(spiking, i.ID)
		}
	}
	ids, err := json.Marshal(spiking)
	if err != nil {
		return apitypes.ErrorChanges{}, err
	}
	if err := c.store.SetErrorSeen(ctx, store.SetErrorSeenParams{UserID: a.UserID, OrgID: a.OrgID, SeenAt: t, Spiking: string(ids)}); err != nil {
		return apitypes.ErrorChanges{}, err
	}
	return apitypes.ErrorChanges{SeenAt: &t, Since: t}, nil
}

// errorSeen is when a person last looked at the errors, the issues
// spiking then and the newest issue Dock had written; since is what
// changes count from.
type errorSeen struct {
	at        *time.Time
	since     time.Time
	spiking   map[int64]bool
	lastIssue int64
}

func (c *Core) errorSeen(ctx context.Context, a Actor) (errorSeen, error) {
	out := errorSeen{since: now().Add(-errorNewFor).UTC()}
	if a.UserID == 0 || a.OrgID == 0 {
		return out, nil
	}
	row, err := c.store.GetErrorSeen(ctx, store.GetErrorSeenParams{UserID: a.UserID, OrgID: a.OrgID})
	if store.IsNotFound(err) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	var ids []int64
	if err := json.Unmarshal([]byte(row.Spiking), &ids); err != nil {
		return out, err
	}
	out.at, out.since, out.spiking, out.lastIssue = new(row.SeenAt.UTC()), row.SeenAt.UTC(), make(map[int64]bool, len(ids)), row.LastIssue
	for _, id := range ids {
		out.spiking[id] = true
	}
	return out, nil
}

// changed says an open issue is new, came back or began to spike since
// t: its first error came after t (or, when t is the person's seen time,
// Dock wrote it after then), it regressed after t, or it spikes and
// either its spike's first hour began after t or, when t is the seen
// time, it wasn't spiking then.
func (s errorSeen) changed(r issueRow, i apitypes.ErrorIssue, t time.Time) bool {
	looked := s.at != nil && t.Equal(*s.at)
	switch {
	case i.State == apitypes.ErrorResolved || i.State == apitypes.ErrorIgnored:
		return false
	case r.FirstSeen.After(t) || looked && r.ID > s.lastIssue:
		return true
	case i.RegressedAt != nil && i.RegressedAt.After(t):
		return true
	case i.Spike == nil:
		return false
	}
	return i.Spike.Since.After(t) || looked && !s.spiking[i.ID]
}

// releasesLive returns the releases of the org's services the actor sees
// that went live since a time, newest first.
func (c *Core) releasesLive(ctx context.Context, a Actor, since time.Time) ([]apitypes.ErrorRelease, error) {
	since = since.UTC()
	rows, err := c.store.ListOrgReleasesLive(ctx, store.ListOrgReleasesLiveParams{OrgID: a.OrgID, Since: &since, MaxRows: maxErrorReleases * 10})
	if err != nil {
		return nil, err
	}
	out := []apitypes.ErrorRelease{}
	for _, r := range rows {
		if r.FinishedAt == nil || !a.canSee(a.OrgID, r.ProjectID, r.EnvironmentID) {
			continue
		}
		out = append(out, apitypes.ErrorRelease{
			Project: r.Project, Environment: r.Environment, Service: r.Service,
			Number: r.Number, Source: r.Source, LiveAt: r.FinishedAt.UTC(),
		})
		if len(out) == maxErrorReleases {
			break
		}
	}
	return out, nil
}
