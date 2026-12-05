package core

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/store"
)

// StatsQuery is what a site's dashboard asks for: a named range ending
// now (24h, 7d, 30d, 90d, 12m), or From and To (Unix ms) for a custom
// one, and filters. Compare is what the dashboard's overview is
// compared with: "previous" (or empty), "year" or "none"; other views
// leave it.
type StatsQuery struct {
	Range    string
	From, To int64
	Filters  []analytics.Filter
	Compare  string
}

// compares maps StatsQuery.Compare to the store's.
var compares = map[string]analytics.Compare{
	"": analytics.ComparePrevious, "previous": analytics.ComparePrevious,
	"year": analytics.CompareYear, "none": analytics.CompareNone,
}

// ParseFilters reads filters written as dimension:op:value
// ("country:is:NO"), as the API, CLI and MCP tools take them.
func ParseFilters(fs []string) ([]analytics.Filter, error) {
	out := make([]analytics.Filter, 0, len(fs))
	for _, f := range fs {
		dim, rest, ok1 := strings.Cut(f, ":")
		op, value, ok2 := strings.Cut(rest, ":")
		if !ok1 || !ok2 {
			return nil, invalid("filter %q must look like country:is:NO (dimension:op:value, op is, is_not or contains)", f)
		}
		out = append(out, analytics.Filter{Dimension: analytics.Dimension(dim), Op: analytics.FilterOp(op), Value: value})
	}
	return out, nil
}

// statsRanges are the named ranges.
var statsRanges = map[string]time.Duration{
	"24h": 24 * time.Hour, "7d": 7 * 24 * time.Hour, "30d": 30 * 24 * time.Hour,
	"90d": 90 * 24 * time.Hour, "12m": 365 * 24 * time.Hour,
}

// dashboardDimensions are the breakdowns a dashboard loads at once (the
// rest are a SiteBreakdown away).
var dashboardDimensions = []analytics.Dimension{
	analytics.DimPage, analytics.DimEntryPage, analytics.DimReferrer, analytics.DimChannel, analytics.DimCountry,
	analytics.DimBrowser, analytics.DimDevice, analytics.DimEvent, analytics.DimService,
}

// dashboardRows is how many values each dashboard breakdown shows.
const dashboardRows = 10

// dashboardParallel is how many requests a dashboard may have in flight
// to the store, so many connections the store's client keeps: one, or
// four for a store older than analytics.DashboardPath
// (analytics.Client.Dashboard).
const dashboardParallel = 4

// span works out q's range, defaulting to the last 30 days.
func (q StatsQuery) span(t time.Time) (from, to int64, err error) {
	if q.From != 0 || q.To != 0 {
		if q.To <= q.From {
			return 0, 0, invalid("the range is empty: from must be before to")
		}
		return q.From, q.To, nil
	}
	name := q.Range
	if name == "" {
		name = "30d"
	}
	d, ok := statsRanges[name]
	if !ok {
		return 0, 0, invalid("range %q isn't one of 24h, 7d, 30d, 90d, 12m; or give from and to", q.Range)
	}
	return t.Add(-d).UnixMilli(), t.UnixMilli(), nil
}

// checkFilters refuses filters the store doesn't know, with advice.
func checkFilters(fs []analytics.Filter) error {
	if len(fs) > analytics.MaxFilters {
		return invalid("at most %d filters", analytics.MaxFilters)
	}
	for _, f := range fs {
		known := false
		for _, d := range analytics.Dimensions {
			known = known || d == f.Dimension
		}
		if !known {
			return invalid("%q isn't a dimension; use one of %s", f.Dimension, dimensionList())
		}
		switch f.Op {
		case analytics.OpIs, analytics.OpIsNot, analytics.OpContains:
		default:
			return invalid("filter operator %q isn't is, is_not or contains", f.Op)
		}
	}
	return nil
}

// serviceFilters lets service filters name a service of the site's
// environment ("service:is:web"); the store compares service IDs.
func (c *Core) serviceFilters(ctx context.Context, s siteScope, fs []analytics.Filter) ([]analytics.Filter, error) {
	out := slices.Clone(fs)
	for i, f := range out {
		if f.Dimension != analytics.DimService {
			continue
		}
		if f.Op == analytics.OpContains {
			return nil, invalid("service filters take is or is_not with a service's name, like service:is:web")
		}
		if _, err := strconv.ParseInt(f.Value, 10, 64); err == nil {
			continue
		}
		svc, err := c.store.GetServiceByName(ctx, store.GetServiceByNameParams{EnvironmentID: s.env.ID, Name: f.Value})
		if store.IsNotFound(err) {
			return nil, invalid("service %q isn't in %s; filter by one of the environment's services", f.Value, s.env.Name)
		}
		if err != nil {
			return nil, err
		}
		out[i].Value = strconv.FormatInt(svc.ID, 10)
	}
	return out, nil
}

// dimensionList names every dimension, for messages.
func dimensionList() string {
	names := make([]string, len(analytics.Dimensions))
	for i, d := range analytics.Dimensions {
		names[i] = string(d)
	}
	return strings.Join(names, ", ")
}

// SiteStats returns a site's dashboard. A store that can't be reached
// gives empty numbers and StoreOnline false, not an error: the events
// wait in the servers' spools.
func (c *Core) SiteStats(ctx context.Context, a Actor, project, name string, q StatsQuery) (apitypes.SiteStats, error) {
	s, err := c.loadSite(ctx, a, project, name, apitypes.ScopeRead, "reading a site's analytics")
	if err != nil {
		return apitypes.SiteStats{}, err
	}
	if err := checkFilters(q.Filters); err != nil {
		return apitypes.SiteStats{}, err
	}
	if q.Filters, err = c.serviceFilters(ctx, s, q.Filters); err != nil {
		return apitypes.SiteStats{}, err
	}
	compare, ok := compares[q.Compare]
	if !ok {
		return apitypes.SiteStats{}, invalid("compare %q isn't one of previous, year, none", q.Compare)
	}
	t := now()
	from, to, err := q.span(t)
	if err != nil {
		return apitypes.SiteStats{}, err
	}
	out := apitypes.SiteStats{Site: s.site.Name, From: from, To: to, Bucket: "day", Series: []apitypes.AnalyticsPoint{},
		Breakdowns: map[string][]apitypes.AnalyticsRow{}, Markers: []apitypes.SiteMarker{}, Outages: []apitypes.SiteOutage{}}
	if to-from <= 2*24*time.Hour.Milliseconds() {
		out.Bucket = "hour"
	}
	var movedAt time.Time
	if out.Markers, movedAt, err = c.siteMarkers(ctx, s.site, from, to); err != nil {
		return out, err
	}
	out.Outages = c.siteOutages(ctx, s.site, from, to, movedAt)
	moved := int64(0)
	if !movedAt.IsZero() {
		moved = movedAt.UnixMilli()
	}
	// Daily totals outlive the raw events; filters read raw events only.
	if len(q.Filters) > 0 {
		defaults, err := c.siteDefaults(ctx)
		if err != nil {
			return out, err
		}
		days := *mergeSettings(defaults, siteOverrides(s.site)).EventRetentionDays
		if from < t.AddDate(0, 0, -days).UnixMilli() {
			out.Notice = fmt.Sprintf("filters only see the last %d days, the site's event retention; without filters the whole range counts", days)
		}
	}
	cl, _ := c.analyticsClient()
	if cl == nil {
		out.StoreError = "analytics is off; it starts when a hostname collects"
		return out, nil
	}
	d, err := cl.Dashboard(ctx, analytics.DashboardQuery{Query: analytics.Query{Site: s.site.ID, From: from, To: to, Filters: q.Filters},
		Bucket: analytics.Bucket(out.Bucket), Dimensions: dashboardDimensions, Limit: dashboardRows, Compare: compare})
	if err == nil {
		out.Overview, out.Previous = toOverview(d.Overview), toOverview(d.Previous)
		for _, p := range d.Series {
			out.Series = append(out.Series, apitypes.AnalyticsPoint(p))
		}
		for _, dim := range dashboardDimensions {
			out.Breakdowns[string(dim)] = c.toRows(ctx, dim, d.Breakdowns[dim])
		}
		if len(q.Filters) == 0 && from >= (t.Unix()-trafficKeepHours)*1000 {
			out.Missed = c.siteMissed(ctx, cl, s, from, to, moved)
		}
	}
	return storeAnswer(out, err)
}

const (
	// missedLoads is the fewest script page loads the missed estimate
	// is made from.
	missedLoads = 50
	// missedCoverage is the smallest share of the proxy's page loads the
	// script must have seen: below it the script is likelier left off
	// some pages than blocked, and no estimate is shown.
	missedCoverage = 0.5
)

// siteMissed estimates the visitors the analytics script missed in
// [from, to) (Unix ms; ADR 0119), from the first hour in it that the
// proxy counted pages browsers loaded on the site's service (older
// nodes and configs didn't) to its last whole hour: those loads past
// the script's own, at the script's visitors per page load. It starts
// no earlier than the first whole hour after the site's latest move
// (moved, Unix ms): the proxy's counts before it were another
// service's. 0 when it can't tell; an error only leaves the estimate out.
func (c *Core) siteMissed(ctx context.Context, cl *analytics.Client, s siteScope, from, to, moved int64) int64 {
	if s.site.ServiceID == nil {
		return 0
	}
	// The proxy counts by the hour: both sides end where the range's last
	// whole hour does.
	hour, until := from/1000/3600*3600, to/1000/3600*3600
	if moved > hour*1000 {
		hour = (moved + 3_599_999) / 3_600_000 * 3600
	}
	if until <= hour {
		return 0
	}
	docs, err := c.store.TrafficDocuments(ctx, store.TrafficDocumentsParams{ServiceID: *s.site.ServiceID, Since: hour, Until: until})
	if err != nil || docs.Documents < missedLoads {
		return 0
	}
	got, err := cl.Compare(ctx, analytics.CompareQuery{Site: s.site.ID, Windows: []analytics.Window{{From: docs.Since * 1000, To: until * 1000}}})
	if err != nil || len(got) != 1 {
		return 0
	}
	w := got[0]
	if w.PageLoads < missedLoads || float64(w.PageLoads) < missedCoverage*float64(docs.Documents) || docs.Documents <= w.PageLoads {
		return 0
	}
	return int64(math.Round(float64(docs.Documents-w.PageLoads) * float64(w.Visitors) / float64(w.PageLoads)))
}

// storeAnswer keeps a dashboard with an unreachable store as an answer
// saying so; other errors are errors.
func storeAnswer(out apitypes.SiteStats, err error) (apitypes.SiteStats, error) {
	var se *analytics.StoreError
	switch {
	case err == nil:
		out.StoreOnline = true
		return out, nil
	case errors.As(err, &se) && se.Status == 400:
		return out, invalid("%s", se.Message)
	case errors.Is(err, analytics.ErrOffline), errors.Is(err, analytics.ErrBusy), CodeOf(err) == apitypes.CodeServerOffline:
		out.StoreError = "the analytics server is offline or starting; events wait on each server until it is back"
		if errors.Is(err, analytics.ErrBusy) {
			out.StoreError = analytics.ErrBusy.Error()
		}
		return out, nil
	}
	return out, err
}

// SiteBreakdown returns up to limit values of one dimension.
func (c *Core) SiteBreakdown(ctx context.Context, a Actor, project, name string, dim analytics.Dimension, q StatsQuery, limit int) (apitypes.SiteBreakdown, error) {
	s, err := c.loadSite(ctx, a, project, name, apitypes.ScopeRead, "reading a site's analytics")
	if err != nil {
		return apitypes.SiteBreakdown{}, err
	}
	if err := checkFilters(q.Filters); err != nil {
		return apitypes.SiteBreakdown{}, err
	}
	if q.Filters, err = c.serviceFilters(ctx, s, q.Filters); err != nil {
		return apitypes.SiteBreakdown{}, err
	}
	if !slices.Contains(analytics.Dimensions, dim) {
		return apitypes.SiteBreakdown{}, invalid("%q isn't a dimension; use one of %s", dim, dimensionList())
	}
	from, to, err := q.span(now())
	if err != nil {
		return apitypes.SiteBreakdown{}, err
	}
	cl, _ := c.analyticsClient()
	if cl == nil {
		return apitypes.SiteBreakdown{}, errf(apitypes.CodeServerOffline, "analytics is off; it starts when a hostname collects")
	}
	rows, err := cl.Breakdown(ctx, analytics.BreakdownQuery{
		Query: analytics.Query{Site: s.site.ID, From: from, To: to, Filters: q.Filters}, Dimension: dim, Limit: min(max(limit, 1), analytics.MaxBreakdown),
	})
	if errors.Is(err, analytics.ErrOffline) || errors.Is(err, analytics.ErrBusy) {
		return apitypes.SiteBreakdown{}, errf(apitypes.CodeServerOffline, "the analytics server is offline or busy; try again in a moment")
	}
	if err != nil {
		return apitypes.SiteBreakdown{}, err
	}
	return apitypes.SiteBreakdown{Dimension: string(dim), Rows: c.toRows(ctx, dim, rows)}, nil
}

// toOverview converts the store's overview.
func toOverview(o analytics.Overview) apitypes.AnalyticsOverview {
	return apitypes.AnalyticsOverview{Visitors: o.Visitors, Pageviews: o.Pageviews, Sessions: o.Sessions,
		BounceRate: o.BounceRate, DurationMS: o.Duration, Events: o.Events}
}

// toRows converts breakdown rows, labelling services and releases with
// their names ("web", "web r3"); their values stay the IDs filters take.
func (c *Core) toRows(ctx context.Context, d analytics.Dimension, rows []analytics.Row) []apitypes.AnalyticsRow {
	out := make([]apitypes.AnalyticsRow, len(rows))
	for i, r := range rows {
		out[i] = apitypes.AnalyticsRow{Value: r.Value, Visitors: r.Visitors, Count: r.Count}
	}
	if (d != analytics.DimService && d != analytics.DimRelease) || len(rows) == 0 {
		return out
	}
	ids := make([]int64, 0, len(rows))
	for _, r := range rows {
		if id, err := strconv.ParseInt(r.Value, 10, 64); err == nil {
			ids = append(ids, id)
		}
	}
	byID := map[string]string{}
	if d == analytics.DimService {
		names, err := c.store.ServiceNames(ctx, ids)
		if err != nil {
			return out
		}
		for _, n := range names {
			byID[strconv.FormatInt(n.ID, 10)] = n.Name
		}
	} else {
		names, err := c.store.ReleaseNames(ctx, ids)
		if err != nil {
			return out
		}
		for _, n := range names {
			byID[strconv.FormatInt(n.ID, 10)] = n.Name + " r" + strconv.FormatInt(n.Number, 10)
		}
	}
	for i := range out {
		out[i].Label = byID[out[i].Value]
	}
	return out
}

// siteMarkers are a site's markers in [from, to), oldest first: its own
// (hostnames added, moved, removed) and its services' deploys. moved is
// when the site last moved to its service, if that was after from (even
// after to), else the zero time: before it the service was another, so
// its deploys then aren't marked. A move in the hour before from counts
// too: the proxy counts whole hours.
func (c *Core) siteMarkers(ctx context.Context, site store.Site, from, to int64) (out []apitypes.SiteMarker, moved time.Time, err error) {
	// The range is in milliseconds; its last one counts whole.
	f, t := time.UnixMilli(from).UTC(), time.UnixMilli(to).Add(time.Millisecond).UTC()
	// Read on to now for a move after the range.
	until := now().Add(time.Millisecond)
	if t.After(until) {
		until = t
	}
	ms, err := c.store.ListSiteMarkers(ctx, store.ListSiteMarkersParams{SiteID: site.ID, FromAt: f.Truncate(time.Hour), ToAt: until})
	if err != nil {
		return nil, moved, err
	}
	out = []apitypes.SiteMarker{}
	for _, m := range ms {
		if m.Kind == "moved" {
			moved = m.At
		}
		if !m.At.Before(f) && m.At.Before(t) {
			out = append(out, apitypes.SiteMarker{At: m.At, Kind: m.Kind, Message: m.Message})
		}
	}
	var deploys []store.ListSiteDeploysRow
	if site.ServiceID != nil {
		// From the move on: the query keeps the oldest 200.
		df := f
		if moved.After(df) {
			df = moved
		}
		if deploys, err = c.store.ListSiteDeploys(ctx, store.ListSiteDeploysParams{ServiceID: *site.ServiceID, FromAt: &df, ToAt: &t}); err != nil {
			return nil, moved, err
		}
	}
	for _, d := range deploys {
		if d.FinishedAt != nil {
			out = append(out, apitypes.SiteMarker{At: *d.FinishedAt, Kind: "deploy", Message: d.ServiceName + " r" + strconv.FormatInt(d.Number, 10)})
		}
	}
	// The chart labels them left to right, skipping ones too close.
	slices.SortStableFunc(out, func(a, b apitypes.SiteMarker) int { return a.At.Compare(b.At) })
	return out, moved, nil
}
