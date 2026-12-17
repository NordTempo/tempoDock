package sites

import (
	"context"
	"slices"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/NordTempo/tempoDock/internal/analytics"
	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// Errors and Web Vitals (ADR 0037, phase A2): what a site's script
// reports when its errors_and_vitals setting is on, read from the store
// like the dashboard. Filters take the dimensions errors and page loads
// record (analytics.ErrorDimensions).

type siteRead struct {
	site       Site
	query      analytics.Query
	bucket     string
	collecting bool
	cl         *analytics.Client
}

func (s *Service) read(ctx context.Context, site Site, q StatsQuery) (siteRead, error) {
	if len(q.Filters) > analytics.MaxFilters {
		return siteRead{}, invalid("at most %d filters", analytics.MaxFilters)
	}
	for _, f := range q.Filters {
		if !slices.Contains(analytics.ErrorDimensions, f.Dimension) {
			return siteRead{}, invalid("errors and Web Vitals filter by %s; %q isn't one of them", errorDimensionList(), f.Dimension)
		}
	}
	if err := CheckFilters(q.Filters); err != nil {
		return siteRead{}, err
	}
	var err error
	if q.Filters, err = s.ServiceFilters(ctx, site, q.Filters); err != nil {
		return siteRead{}, err
	}
	from, to, err := q.Span(now())
	if err != nil {
		return siteRead{}, err
	}
	set, err := s.d.Host.Settings(ctx, site.Row)
	if err != nil {
		return siteRead{}, err
	}
	r := siteRead{site: site, query: analytics.Query{Site: site.Row.ID, From: from, To: to, Filters: q.Filters}, bucket: "day",
		collecting: *set.ErrorsAndVitals}
	if to-from <= 2*24*time.Hour.Milliseconds() {
		r.bucket = "hour"
	}
	r.cl = s.d.Host.Client()
	return r, nil
}

func errorDimensionList() string {
	out := ""
	for i, d := range analytics.ErrorDimensions {
		if i > 0 {
			out += ", "
		}
		out += string(d)
	}
	return out
}

// Errors returns a site's error groups in a range, the most frequent
// first, each with its series. An unreachable store gives no groups and
// StoreOnline false.
func (s *Service) Errors(ctx context.Context, site Site, q StatsQuery, limit int) (apitypes.SiteErrors, error) {
	r, err := s.read(ctx, site, q)
	if err != nil {
		return apitypes.SiteErrors{}, err
	}
	out := apitypes.SiteErrors{Site: r.site.Row.Name, From: r.query.From, To: r.query.To, Bucket: r.bucket,
		Groups: []apitypes.ErrorGroup{}, Series: []apitypes.CountPoint{}, Markers: []apitypes.SiteMarker{}, Collecting: r.collecting}
	if r.cl == nil {
		out.StoreError = AnalyticsOff
		return out, nil
	}
	if out.Markers, _, err = s.markers(ctx, r.site.Row, r.query.From, r.query.To); err != nil {
		return out, err
	}
	prev := r.query
	prev.From, prev.To = r.query.From-(r.query.To-r.query.From), r.query.From

	var res, before analytics.ErrorsResult
	var now, then analytics.Overview
	g, gctx := errgroup.WithContext(ctx)
	s.d.GoGroup(g, "reading a site's errors", func() (err error) {
		res, err = r.cl.Errors(gctx, analytics.ErrorsQuery{Query: r.query, Bucket: analytics.Bucket(r.bucket), Limit: min(max(limit, 1), analytics.MaxErrorGroups)})
		return err
	})
	s.d.GoGroup(g, "reading a site's errors", func() (err error) {
		before, err = r.cl.Errors(gctx, analytics.ErrorsQuery{Query: prev, Limit: 1})
		return err
	})

	s.d.GoGroup(g, "reading a site's errors", func() (err error) { now, err = r.cl.Overview(gctx, r.query); return err })
	s.d.GoGroup(g, "reading a site's errors", func() (err error) { then, err = r.cl.Overview(gctx, prev); return err })
	if out.StoreOnline, out.StoreError, err = StoreStatus(g.Wait()); err != nil || !out.StoreOnline {
		return out, err
	}
	out.Summary, out.Previous = toErrorSummary(res.Summary, now), toErrorSummary(before.Summary, then)
	out.Series = make([]apitypes.CountPoint, 0, len(res.Series))
	for _, p := range res.Series {
		out.Series = append(out.Series, apitypes.CountPoint(p))
	}
	ids := make([]int64, len(res.Groups))
	for i, g := range res.Groups {
		ids[i] = g.FirstRelease
	}
	labels := s.ReleaseLabels(ctx, ids)
	for _, g := range res.Groups {
		out.Groups = append(out.Groups, toErrorGroup(g, labels))
	}
	return out, nil
}

func toErrorSummary(s analytics.ErrorSummary, o analytics.Overview) apitypes.ErrorSummary {
	out := apitypes.ErrorSummary{Errors: s.Errors, Sessions: s.Sessions, Visitors: s.Visitors, Groups: s.Groups, NewGroups: s.NewGroups}
	if o.Sessions > 0 {
		out.SessionShare = min(1, float64(s.Sessions)/float64(o.Sessions))
	}
	return out
}

func toErrorGroup(g analytics.ErrorGroup, labels map[int64]string) apitypes.ErrorGroup {
	out := apitypes.ErrorGroup{Group: g.Group, Type: g.Type, Message: g.Message, Frame: g.Frame, Count: g.Count, Sessions: g.Sessions,
		Visitors: g.Visitors, FirstSeen: time.UnixMilli(g.FirstSeen).UTC(), LastSeen: time.UnixMilli(g.LastSeen).UTC(),
		FirstRelease: labels[g.FirstRelease]}
	for _, p := range g.Series {
		out.Series = append(out.Series, apitypes.CountPoint(p))
	}
	return out
}

// Error returns one error group of a site in a range: its counts,
// latest stack, pages, browsers, OS, devices, releases and latest
// occurrences. With the store unreachable it is CodeServerOffline.
func (s *Service) Error(ctx context.Context, site Site, group string, q StatsQuery) (apitypes.SiteError, error) {
	r, err := s.read(ctx, site, q)
	if err != nil {
		return apitypes.SiteError{}, err
	}
	if r.cl == nil {
		return apitypes.SiteError{}, offline(AnalyticsOff)
	}
	d, err := r.cl.Error(ctx, analytics.ErrorQuery{Query: r.query, Group: group, Bucket: analytics.Bucket(r.bucket)})
	online, msg, err := StoreStatus(err)
	if err != nil {
		return apitypes.SiteError{}, err
	}
	if !online {
		return apitypes.SiteError{}, offline("%s", msg)
	}
	ids := []int64{d.FirstRelease}
	for _, o := range d.Recent {
		ids = append(ids, o.Release)
	}
	labels := s.ReleaseLabels(ctx, ids)
	out := apitypes.SiteError{Site: r.site.Row.Name, From: r.query.From, To: r.query.To, Bucket: r.bucket,
		ErrorGroup: toErrorGroup(d.ErrorGroup, labels), Stack: d.Stack,
		Pages: s.Rows(ctx, analytics.DimPage, d.Pages), Browsers: s.Rows(ctx, analytics.DimBrowser, d.Browsers),
		OS: s.Rows(ctx, analytics.DimOS, d.OS), Devices: s.Rows(ctx, analytics.DimDevice, d.Devices),
		Releases: s.Rows(ctx, analytics.DimRelease, d.Releases), Recent: []apitypes.ErrorOccurrence{}}
	for _, o := range d.Recent {
		out.Recent = append(out.Recent, apitypes.ErrorOccurrence{At: time.UnixMilli(o.Time).UTC(), Path: o.Path, Browser: o.Browser,
			BrowserVersion: o.BrowserVersion, OS: o.OS, Device: o.Device, Country: o.Country, Release: labels[o.Release], Session: o.Session,
			Replay: o.Replay})
	}
	return out, nil
}

// VitalsQuery is what a site's Web Vitals view asks for besides its range
// and filters: breakdowns (up to Limit values each), and the vital to
// chart over time (none if empty).
type VitalsQuery struct {
	Dimensions []analytics.Dimension
	Limit      int
	Metric     analytics.Vital
}

// Vitals returns a site's Web Vitals in a range: over all page loads,
// by each of v's dimensions and v's metric over time. An unreachable
// store gives empty numbers and StoreOnline false.
func (s *Service) Vitals(ctx context.Context, site Site, v VitalsQuery, q StatsQuery) (apitypes.SiteVitals, error) {
	r, err := s.read(ctx, site, q)
	if err != nil {
		return apitypes.SiteVitals{}, err
	}
	for _, d := range v.Dimensions {
		if !slices.Contains(analytics.ErrorDimensions, d) {
			return apitypes.SiteVitals{}, invalid("Web Vitals break down by %s; %q isn't one of them", errorDimensionList(), d)
		}
	}
	if v.Metric != "" && !slices.Contains(analytics.VitalNames, v.Metric) {
		return apitypes.SiteVitals{}, invalid("%q isn't a Web Vital; chart lcp, inp, cls, fcp or ttfb", v.Metric)
	}
	dims := slices.Clone(v.Dimensions)
	slices.Sort(dims)
	dims = slices.Compact(dims)
	out := apitypes.SiteVitals{Site: r.site.Row.Name, From: r.query.From, To: r.query.To, Bucket: r.bucket,
		Breakdowns: map[string][]apitypes.VitalsRow{}, Metric: string(v.Metric), Series: []apitypes.VitalPoint{},
		Thresholds: map[string]apitypes.VitalThreshold{}, Collecting: r.collecting, Markers: []apitypes.SiteMarker{}}
	for name, t := range analytics.VitalThresholds {
		out.Thresholds[string(name)] = apitypes.VitalThreshold(t)
	}
	none := apitypes.VitalStat{P75: -1}
	out.All = apitypes.VitalsRow{LCP: none, INP: none, CLS: none, FCP: none, TTFB: none}
	if out.Markers, _, err = s.markers(ctx, r.site.Row, r.query.From, r.query.To); err != nil {
		return out, err
	}
	if r.cl == nil {
		out.StoreError = AnalyticsOff
		return out, nil
	}
	res, err := r.cl.Vitals(ctx, analytics.VitalsQuery{Query: r.query, Dimensions: dims, Limit: min(max(v.Limit, 1), analytics.MaxBreakdown),
		Metric: v.Metric, Bucket: analytics.Bucket(r.bucket)})
	if out.StoreOnline, out.StoreError, err = StoreStatus(err); err != nil || !out.StoreOnline {
		return out, err
	}
	out.All = toVitalsRow(res.All)
	for d, vrows := range res.Breakdowns {
		var labels map[string]string
		if d == analytics.DimService || d == analytics.DimRelease {
			rows := make([]analytics.Row, len(vrows))
			for i, vr := range vrows {
				rows[i].Value = vr.Value
			}
			labels = map[string]string{}
			for _, l := range s.Rows(ctx, d, rows) {
				labels[l.Value] = l.Label
			}
		}
		out.Breakdowns[string(d)] = make([]apitypes.VitalsRow, 0, len(vrows))
		for _, vr := range vrows {
			row := toVitalsRow(vr)
			row.Label = labels[vr.Value]
			out.Breakdowns[string(d)] = append(out.Breakdowns[string(d)], row)
		}
	}
	for _, p := range res.Series {
		out.Series = append(out.Series, apitypes.VitalPoint(p))
	}
	return out, nil
}

func toVitalsRow(v analytics.VitalsRow) apitypes.VitalsRow {
	return apitypes.VitalsRow{Value: v.Value, Loads: v.Loads, LCP: apitypes.VitalStat(v.LCP), INP: apitypes.VitalStat(v.INP),
		CLS: apitypes.VitalStat(v.CLS), FCP: apitypes.VitalStat(v.FCP), TTFB: apitypes.VitalStat(v.TTFB)}
}
