package sites

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/datapanel"
	"github.com/NordTempo/tempoDock/internal/store"
)

var dashboardDimensions = []analytics.Dimension{
	analytics.DimPage, analytics.DimEntryPage, analytics.DimReferrer, analytics.DimChannel, analytics.DimCountry,
	analytics.DimBrowser, analytics.DimDevice, analytics.DimEvent, analytics.DimService,
}

const dashboardRows = 10

// Stats returns a site's dashboard. A store that can't be reached gives
// empty numbers and StoreOnline false, not an error: the events wait in
// the servers' spools.
func (s *Service) Stats(ctx context.Context, site Site, q StatsQuery) (apitypes.SiteStats, error) {
	if err := CheckFilters(q.Filters); err != nil {
		return apitypes.SiteStats{}, err
	}
	var err error
	if q.Filters, err = s.ServiceFilters(ctx, site, q.Filters); err != nil {
		return apitypes.SiteStats{}, err
	}
	compare, ok := compares[q.Compare]
	if !ok {
		return apitypes.SiteStats{}, invalid("compare %q isn't one of previous, year, none", q.Compare)
	}
	t := now()
	from, to, err := q.Span(t)
	if err != nil {
		return apitypes.SiteStats{}, err
	}
	out := apitypes.SiteStats{Site: site.Row.Name, From: from, To: to, Bucket: "day", Series: []apitypes.AnalyticsPoint{},
		Breakdowns: map[string][]apitypes.AnalyticsRow{}, Markers: []apitypes.SiteMarker{}, Outages: []apitypes.SiteOutage{}}
	if to-from <= 2*24*time.Hour.Milliseconds() {
		out.Bucket = "hour"
	}
	var movedAt time.Time
	if out.Markers, movedAt, err = s.markers(ctx, site.Row, from, to); err != nil {
		return out, err
	}
	out.Outages = s.outages(ctx, site.Row, from, to, movedAt)
	moved := int64(0)
	if !movedAt.IsZero() {
		moved = movedAt.UnixMilli()
	}

	if len(q.Filters) > 0 {
		set, err := s.d.Host.Settings(ctx, site.Row)
		if err != nil {
			return out, err
		}
		days := *set.EventRetentionDays
		if from < t.AddDate(0, 0, -days).UnixMilli() {
			out.Notice = fmt.Sprintf("filters only see the last %d days, the site's event retention; without filters the whole range counts", days)
		}
	}
	cl := s.d.Host.Client()
	if cl == nil {
		out.StoreError = AnalyticsOff
		return out, nil
	}
	d, err := cl.Dashboard(ctx, analytics.DashboardQuery{Site: site.Row.ID, From: from, To: to, Filters: q.Filters,
		Bucket: analytics.Bucket(out.Bucket), Dimensions: dashboardDimensions, Limit: dashboardRows, Compare: compare})
	if err == nil {
		out.Overview, out.Previous = ToOverview(d.Overview), ToOverview(d.Previous)
		for _, p := range d.Series {
			out.Series = append(out.Series, apitypes.AnalyticsPoint(p))
		}
		for _, dim := range dashboardDimensions {
			out.Breakdowns[string(dim)] = s.Rows(ctx, dim, d.Breakdowns[dim])
		}
		if len(q.Filters) == 0 && from >= (t.Unix()-int64(s.d.TrafficKept/time.Second))*1000 {
			out.Missed = s.missed(ctx, cl, site.Row, from, to, moved)
		}
	}
	return StoreAnswer(out, err)
}

const (
	missedLoads = 50

	missedCoverage = 0.5
)

// missed estimates the visitors the analytics script missed in
// [from, to) (Unix ms; ADR 0119), from the first hour in it that the
// proxy counted pages browsers loaded on the site's service (older
// nodes and configs didn't) to its last whole hour: those loads past
// the script's own, at the script's visitors per page load. It starts
// no earlier than the first whole hour after the site's latest move
// (moved, Unix ms): the proxy's counts before it were another
// service's. 0 when it can't tell; an error only leaves the estimate out.
func (s *Service) missed(ctx context.Context, cl *analytics.Client, site store.Site, from, to, moved int64) int64 {
	if site.ServiceID == nil {
		return 0
	}

	hour, until := from/1000/3600*3600, to/1000/3600*3600
	if moved > hour*1000 {
		hour = (moved + 3_599_999) / 3_600_000 * 3600
	}
	if until <= hour {
		return 0
	}
	docs, err := s.d.Store.TrafficDocuments(ctx, store.TrafficDocumentsParams{ServiceID: *site.ServiceID, Since: hour, Until: until})
	if err != nil || docs.Documents < missedLoads {
		return 0
	}
	got, err := cl.Compare(ctx, analytics.CompareQuery{Site: site.ID, Windows: []analytics.Window{{From: docs.Since * 1000, To: until * 1000}}})
	if err != nil || len(got) != 1 {
		return 0
	}
	w := got[0]
	if w.PageLoads < missedLoads || float64(w.PageLoads) < missedCoverage*float64(docs.Documents) || docs.Documents <= w.PageLoads {
		return 0
	}
	return int64(math.Round(float64(docs.Documents-w.PageLoads) * float64(w.Visitors) / float64(w.PageLoads)))
}

// StoreAnswer settles a dashboard on its store request's error: online,
// offline or busy with what to tell the user, or the error a refused or
// failed request is.
func StoreAnswer(out apitypes.SiteStats, err error) (apitypes.SiteStats, error) {
	var se *analytics.StoreError
	switch {
	case err == nil:
		out.StoreOnline = true
		return out, nil
	case errors.As(err, &se) && se.Status == 400:
		return out, invalid("%s", se.Message)
	case errors.Is(err, analytics.ErrOffline), errors.Is(err, analytics.ErrBusy), datapanel.CodeOf(err) == apitypes.CodeServerOffline:
		out.StoreError = "the analytics server is offline or starting; events wait on each server until it is back"
		if errors.Is(err, analytics.ErrBusy) {
			out.StoreError = analytics.ErrBusy.Error()
		}
		return out, nil
	}
	return out, err
}

// Breakdown returns up to limit values of one dimension.
func (s *Service) Breakdown(ctx context.Context, site Site, dim analytics.Dimension, q StatsQuery, limit int) (apitypes.SiteBreakdown, error) {
	if err := CheckFilters(q.Filters); err != nil {
		return apitypes.SiteBreakdown{}, err
	}
	var err error
	if q.Filters, err = s.ServiceFilters(ctx, site, q.Filters); err != nil {
		return apitypes.SiteBreakdown{}, err
	}
	if !slices.Contains(analytics.Dimensions, dim) {
		return apitypes.SiteBreakdown{}, invalid("%q isn't a dimension; use one of %s", dim, dimensionList())
	}
	from, to, err := q.Span(now())
	if err != nil {
		return apitypes.SiteBreakdown{}, err
	}
	cl := s.d.Host.Client()
	if cl == nil {
		return apitypes.SiteBreakdown{}, offline("analytics is off; it starts when a hostname collects")
	}
	rows, err := cl.Breakdown(ctx, analytics.BreakdownQuery{
		Site: site.Row.ID, From: from, To: to, Filters: q.Filters, Dimension: dim, Limit: min(max(limit, 1), analytics.MaxBreakdown),
	})
	if errors.Is(err, analytics.ErrOffline) || errors.Is(err, analytics.ErrBusy) {
		return apitypes.SiteBreakdown{}, offline("the analytics server is offline or busy; try again in a moment")
	}
	if err != nil {
		return apitypes.SiteBreakdown{}, err
	}
	return apitypes.SiteBreakdown{Dimension: string(dim), Rows: s.Rows(ctx, dim, rows)}, nil
}

// ToOverview is a store's overview as the API shows it.
func ToOverview(o analytics.Overview) apitypes.AnalyticsOverview {
	return apitypes.AnalyticsOverview{Visitors: o.Visitors, Pageviews: o.Pageviews, Sessions: o.Sessions,
		BounceRate: o.BounceRate, DurationMS: o.Duration, Events: o.Events}
}

// Rows is a breakdown's rows as the API shows them, services and
// releases labelled with their names.
func (s *Service) Rows(ctx context.Context, d analytics.Dimension, rows []analytics.Row) []apitypes.AnalyticsRow {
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
		names, err := s.d.Store.ServiceNames(ctx, ids)
		if err != nil {
			return out
		}
		for _, n := range names {
			byID[strconv.FormatInt(n.ID, 10)] = n.Name
		}
	} else {
		names, err := s.d.Store.ReleaseNames(ctx, ids)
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

func (s *Service) markers(ctx context.Context, site store.Site, from, to int64) (out []apitypes.SiteMarker, moved time.Time, err error) {
	f, t := time.UnixMilli(from).UTC(), time.UnixMilli(to).Add(time.Millisecond).UTC()
	if moved, err = s.moved(ctx, site.ID); err != nil {
		return nil, moved, err
	}
	ms, err := s.d.Store.ListSiteMarkers(ctx, store.ListSiteMarkersParams{SiteID: site.ID, FromAt: f, ToAt: t})
	if err != nil {
		return nil, moved, err
	}
	out = []apitypes.SiteMarker{}
	for _, m := range ms {
		out = append(out, apitypes.SiteMarker{At: m.At, Kind: m.Kind, Message: m.Message})
	}
	var deploys []store.ListSiteDeploysRow
	if site.ServiceID != nil {
		df := f
		if moved.After(df) {
			df = moved
		}
		if deploys, err = s.d.Store.ListSiteDeploys(ctx, store.ListSiteDeploysParams{ServiceID: *site.ServiceID, FromAt: &df, ToAt: &t}); err != nil {
			return nil, moved, err
		}
	}
	for _, d := range deploys {
		if d.FinishedAt != nil {
			out = append(out, apitypes.SiteMarker{At: *d.FinishedAt, Kind: "deploy", Message: d.ServiceName + " r" + strconv.FormatInt(d.Number, 10)})
		}
	}

	slices.SortStableFunc(out, func(a, b apitypes.SiteMarker) int { return a.At.Compare(b.At) })
	return out, moved, nil
}
