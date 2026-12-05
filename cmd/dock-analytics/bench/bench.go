package bench

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
)

// Querier is what a dashboard asks of a store.
type Querier interface {
	Overview(ctx context.Context, q analytics.Query) (analytics.Overview, error)
	Series(ctx context.Context, q analytics.SeriesQuery) ([]analytics.Point, error)
	Breakdown(ctx context.Context, q analytics.BreakdownQuery) ([]analytics.Row, error)
}

// DashboardQuerier is a store that answers a whole dashboard in one call,
// as Dock asks for it (the SQLite comparison has none).
type DashboardQuerier interface {
	Dashboard(ctx context.Context, q analytics.DashboardQuery) (analytics.Dashboard, error)
}

// ErrorsQuerier is a store with errors, Web Vitals, goals and funnels,
// which Run times too (the SQLite comparison has none of them).
type ErrorsQuerier interface {
	Errors(ctx context.Context, q analytics.ErrorsQuery) (analytics.ErrorsResult, error)
	Vitals(ctx context.Context, q analytics.VitalsQuery) (analytics.VitalsResult, error)
	Goals(ctx context.Context, q analytics.GoalsQuery) ([]analytics.GoalResult, error)
	Funnel(ctx context.Context, q analytics.FunnelQuery) ([]analytics.FunnelStep, error)
}

// MapQuerier is a store with the Globe's map: its cities and the servers
// that answered them (the SQLite comparison has neither).
type MapQuerier interface {
	Places(ctx context.Context, q analytics.PlacesQuery) ([]analytics.Place, error)
	Servers(ctx context.Context, q analytics.ServersQuery) (analytics.ServersResult, error)
}

// Map is the Filter name of the Globe view's timings: its cities and
// the servers that answered them.
const Map = "map"

// ReleasesQuerier is a store that compares releases' windows (the
// SQLite comparison can't).
type ReleasesQuerier interface {
	Compare(ctx context.Context, q analytics.CompareQuery) ([]analytics.WindowStats, error)
}

// Releases is the Filter name of the Releases table's timing: sixteen
// releases' before and after windows, with goals.
const Releases = "releases"

// releaseWindows are a Releases table's windows over [from, to):
// sixteen releases evenly apart, each with as long a time before and
// after it as the gap to the next one, at most a week.
func releaseWindows(from, to int64) []analytics.Window {
	n := int64(analytics.MaxWindows / 2)
	gap := (to - from) / (n + 1)
	length := min(gap, 7*24*time.Hour.Milliseconds())
	out := make([]analytics.Window, 0, 2*n)
	for i := int64(1); i <= n; i++ {
		at := from + i*gap
		out = append(out, analytics.Window{From: at - length, To: at}, analytics.Window{From: at, To: at + length})
	}
	return out
}

// SessionsQuerier is a store that lists sessions, reads one and counts
// the paths they took (the SQLite comparison can't).
type SessionsQuerier interface {
	Sessions(ctx context.Context, q analytics.SessionsQuery) (analytics.SessionsResult, error)
	Session(ctx context.Context, q analytics.SessionQuery) ([]analytics.SessionEvent, error)
	Journeys(ctx context.Context, q analytics.JourneysQuery) ([]analytics.Journey, error)
}

// SessionsAndJourneys is the Filter name of the Sessions and Journeys
// views' timings: a page of sessions with their replays looked up, the
// newest one's events, and four-step paths.
const SessionsAndJourneys = "sessions and journeys"

// PagesQuerier is a store that reads pages and custom events (the SQLite
// comparison can't).
type PagesQuerier interface {
	Pages(ctx context.Context, q analytics.PagesQuery) ([]analytics.PageStats, error)
	Events(ctx context.Context, q analytics.EventsQuery) ([]analytics.EventStats, error)
	EventProps(ctx context.Context, q analytics.EventPropsQuery) ([]analytics.EventProp, error)
}

// PagesView and EventsView are the Filter names of the Pages and Events
// views' timings: the pages with their series and LCP; the events
// with theirs and the range before, and one event's properties.
const (
	PagesView  = "pages"
	EventsView = "events"
)

// UsersQuerier is a store that reads people and cohorts (the SQLite
// comparison can't).
type UsersQuerier interface {
	Users(ctx context.Context, q analytics.UsersQuery) ([]analytics.User, error)
	User(ctx context.Context, q analytics.UserQuery) ([]int64, error)
	Retention(ctx context.Context, q analytics.RetentionQuery) ([]analytics.Cohort, error)
}

// UsersView and RetentionView are the Filter names of the Users and
// Retention views' timings: 100 people with one's days; cohorts by week
// (by day up to 16 days).
const (
	UsersView     = "users"
	RetentionView = "retention"
)

// GoalsAndFunnels is the Filter name of the goals view's timings: five
// goals and a three-step funnel.
const GoalsAndFunnels = "goals and funnels"

// benchGoals are the goals and funnel steps the bench counts: pages and
// events the seed has.
var benchGoals = []analytics.GoalSpec{
	{Kind: analytics.GoalPage, Match: "/pricing"}, {Kind: analytics.GoalPage, Match: "/signup"},
	{Kind: analytics.GoalPage, Match: "/blog/*"}, {Kind: analytics.GoalEvent, Match: "signup"},
	{Kind: analytics.GoalEvent, Match: "event-3"},
}

// ErrorsAndVitals is the Filter name of the errors and Web Vitals views'
// timings: the error groups with their series, and the vitals by page
// and device with theirs.
const ErrorsAndVitals = "errors and vitals"

// DashboardDimensions are the breakdowns a dashboard shows on first load:
// one panel each, with the other dimensions behind tabs.
var DashboardDimensions = []analytics.Dimension{
	analytics.DimPage, analytics.DimEntryPage, analytics.DimReferrer, analytics.DimChannel,
	analytics.DimCountry, analytics.DimBrowser, analytics.DimOS, analytics.DimDevice, analytics.DimEvent,
}

// Range is a dashboard's time range and its series' buckets.
type Range struct {
	Name   string
	Span   time.Duration
	Bucket analytics.Bucket
}

// Ranges are the ones the spike times.
var Ranges = []Range{
	{"24h", 24 * time.Hour, analytics.BucketHour},
	{"30d", 30 * 24 * time.Hour, analytics.BucketDay},
	{"365d", 365 * 24 * time.Hour, analytics.BucketDay},
}

// PickRanges returns the Ranges named in a comma-separated list.
func PickRanges(names string) []Range {
	var out []Range
	for _, r := range Ranges {
		if strings.Contains(","+names+",", ","+r.Name+",") {
			out = append(out, r)
		}
	}
	return out
}

// Filters are the ones the spike times, one at a time, on a whole
// dashboard: an event column, a page, a session's source, a location, a
// substring, a session's entry page and the service.
var Filters = []analytics.Filter{
	{Dimension: analytics.DimCountry, Op: analytics.OpIs, Value: "NO"},
	{Dimension: analytics.DimPage, Op: analytics.OpIs, Value: "/pricing"},
	{Dimension: analytics.DimReferrer, Op: analytics.OpIs, Value: "google.com"},
	{Dimension: analytics.DimBrowser, Op: analytics.OpIs, Value: "Firefox"},
	{Dimension: analytics.DimUTMSource, Op: analytics.OpIs, Value: "newsletter"},
	{Dimension: analytics.DimPage, Op: analytics.OpContains, Value: "blog"},
	{Dimension: analytics.DimEntryPage, Op: analytics.OpIs, Value: "/"},
	{Dimension: analytics.DimService, Op: analytics.OpIs, Value: "11"},
}

// Options say how to time.
type Options struct {
	// End is the end of every range: the seed's End.
	End time.Time
	// Runs is how often each dashboard is loaded; percentiles are over
	// them.
	Runs int
	// Parallel is how many of a view's queries run at once, as the API
	// runs them (a store with Dashboard answers a dashboard in one).
	Parallel int
	Ranges   []Range
	Filters  []analytics.Filter
	Out      io.Writer
}

// Result is one dashboard's timings.
type Result struct {
	Range  string
	Filter string
	// P50 and P95 are of the whole dashboard's wall time.
	P50, P95 time.Duration
	// SlowestQuery is the slowest single query's p95, and which it was.
	SlowestQuery     time.Duration
	SlowestQueryName string
}

// Run loads each range's dashboard opts.Runs times, unfiltered and with
// each filter, and reports the timings.
func Run(ctx context.Context, q Querier, opts Options) ([]Result, error) {
	var out []Result
	for _, rg := range opts.Ranges {
		base := analytics.Query{Site: MainSite, From: opts.End.Add(-rg.Span).UnixMilli(), To: opts.End.UnixMilli()}
		cases := append([]*analytics.Filter{nil}, ptrs(opts.Filters)...)
		for _, f := range cases {
			qq := base
			name := "none"
			if f != nil {
				qq.Filters = []analytics.Filter{*f}
				name = fmt.Sprintf("%s %s %s", f.Dimension, f.Op, f.Value)
			}
			res, err := timeDashboard(ctx, q, qq, rg, opts)
			if err != nil {
				return out, fmt.Errorf("%s, filter %s: %w", rg.Name, name, err)
			}
			res.Range, res.Filter = rg.Name, name
			if opts.Out != nil {
				_, _ = fmt.Fprintf(opts.Out, "%-5s %-28s dashboard p50 %7.1f ms  p95 %7.1f ms  slowest query p95 %7.1f ms (%s)\n",
					res.Range, res.Filter, ms(res.P50), ms(res.P95), ms(res.SlowestQuery), res.SlowestQueryName)
			}
			out = append(out, res)
		}
		eq, ok := q.(ErrorsQuerier)
		if !ok {
			continue
		}
		res, err := timeJobs(ctx, []job{
			{"errors", func() error {
				_, err := eq.Errors(ctx, analytics.ErrorsQuery{Query: base, Bucket: rg.Bucket, Limit: 50})
				return err
			}},
			{"vitals", func() error {
				_, err := eq.Vitals(ctx, analytics.VitalsQuery{Query: base, Dimensions: []analytics.Dimension{analytics.DimPage, analytics.DimDevice},
					Limit: 20, Metric: analytics.VitalLCP, Bucket: rg.Bucket})
				return err
			}},
		}, opts)
		if err != nil {
			return out, fmt.Errorf("%s, %s: %w", rg.Name, ErrorsAndVitals, err)
		}
		res.Range, res.Filter = rg.Name, ErrorsAndVitals
		out = append(out, report(opts, res))
		res, err = timeJobs(ctx, []job{
			{"goals", func() error {
				_, err := eq.Goals(ctx, analytics.GoalsQuery{Query: base, Goals: benchGoals})
				return err
			}},
			{"funnel", func() error {
				_, err := eq.Funnel(ctx, analytics.FunnelQuery{Query: base, Steps: []analytics.GoalSpec{
					{Kind: analytics.GoalPage, Match: "/"}, {Kind: analytics.GoalPage, Match: "/pricing"}, {Kind: analytics.GoalEvent, Match: "signup"}}})
				return err
			}},
		}, opts)
		if err != nil {
			return out, fmt.Errorf("%s, %s: %w", rg.Name, GoalsAndFunnels, err)
		}
		res.Range, res.Filter = rg.Name, GoalsAndFunnels
		out = append(out, report(opts, res))
		mq, ok := q.(MapQuerier)
		if !ok {
			continue
		}
		res, err = timeJobs(ctx, []job{
			{"places", func() error { _, err := mq.Places(ctx, analytics.PlacesQuery{Query: base}); return err }},
			{"servers", func() error { _, err := mq.Servers(ctx, analytics.ServersQuery{Query: base}); return err }},
		}, opts)
		if err != nil {
			return out, fmt.Errorf("%s, %s: %w", rg.Name, Map, err)
		}
		res.Range, res.Filter = rg.Name, Map
		out = append(out, report(opts, res))
		rq, ok := q.(ReleasesQuerier)
		if !ok {
			continue
		}
		res, err = timeJobs(ctx, []job{{"compare", func() error {
			_, err := rq.Compare(ctx, analytics.CompareQuery{Site: base.Site, Windows: releaseWindows(base.From, base.To), Goals: benchGoals})
			return err
		}}}, opts)
		if err != nil {
			return out, fmt.Errorf("%s, %s: %w", rg.Name, Releases, err)
		}
		res.Range, res.Filter = rg.Name, Releases
		out = append(out, report(opts, res))
		sq, ok := q.(SessionsQuerier)
		if !ok {
			continue
		}
		res, err = timeJobs(ctx, []job{
			{"sessions", func() error {
				page, err := sq.Sessions(ctx, analytics.SessionsQuery{Query: base, Goals: benchGoals, Limit: 50})
				if err != nil || len(page.Sessions) == 0 {
					return err
				}
				x := page.Sessions[0]
				_, err = sq.Session(ctx, analytics.SessionQuery{Site: base.Site, Session: x.ID, At: x.Start})
				return err
			}},
			{"journeys", func() error {
				_, err := sq.Journeys(ctx, analytics.JourneysQuery{Query: base, Steps: 4, Limit: 100})
				return err
			}},
		}, opts)
		if err != nil {
			return out, fmt.Errorf("%s, %s: %w", rg.Name, SessionsAndJourneys, err)
		}
		res.Range, res.Filter = rg.Name, SessionsAndJourneys
		out = append(out, report(opts, res))
		pq, ok := q.(PagesQuerier)
		if !ok {
			continue
		}
		prev := base
		prev.From, prev.To = base.From-(base.To-base.From), base.From
		res, err = timeJobs(ctx, []job{
			{"pages", func() error {
				_, err := pq.Pages(ctx, analytics.PagesQuery{Query: base, Bucket: rg.Bucket, Limit: 100})
				return err
			}},
		}, opts)
		if err != nil {
			return out, fmt.Errorf("%s, %s: %w", rg.Name, PagesView, err)
		}
		res.Range, res.Filter = rg.Name, PagesView
		out = append(out, report(opts, res))
		res, err = timeJobs(ctx, []job{
			{"events", func() error {
				_, err := pq.Events(ctx, analytics.EventsQuery{Query: base, Bucket: rg.Bucket, Limit: 200})
				return err
			}},
			{"events before", func() error {
				_, err := pq.Events(ctx, analytics.EventsQuery{Query: prev, Limit: 200})
				return err
			}},
			{"event props", func() error {
				_, err := pq.EventProps(ctx, analytics.EventPropsQuery{Query: base, Event: "signup", Limit: 200})
				return err
			}},
		}, opts)
		if err != nil {
			return out, fmt.Errorf("%s, %s: %w", rg.Name, EventsView, err)
		}
		res.Range, res.Filter = rg.Name, EventsView
		out = append(out, report(opts, res))
		uq, ok := q.(UsersQuerier)
		if !ok {
			continue
		}
		res, err = timeJobs(ctx, []job{
			{"users", func() error {
				_, err := uq.Users(ctx, analytics.UsersQuery{Query: base, Limit: 100})
				return err
			}},
			{"user", func() error {
				from := max(base.From, base.To-analytics.MaxActiveDays*86_400_000)
				_, err := uq.User(ctx, analytics.UserQuery{Site: base.Site, ID: "0000000000000001", From: from, To: base.To})
				return err
			}},
		}, opts)
		if err != nil {
			return out, fmt.Errorf("%s, %s: %w", rg.Name, UsersView, err)
		}
		res.Range, res.Filter = rg.Name, UsersView
		out = append(out, report(opts, res))
		// The last 16 days or weeks, as the view asks for them.
		bucket, width := analytics.BucketDay, int64(86_400_000)
		if analytics.Periods(base.From, base.To, bucket) > analytics.MaxCohorts {
			bucket, width = analytics.BucketWeek, 7*width
		}
		cq := base
		cq.From = max(base.From, analytics.PeriodStart(base.To-1, bucket)-(analytics.MaxCohorts-1)*width)
		res, err = timeJobs(ctx, []job{
			{"retention", func() error {
				_, err := uq.Retention(ctx, analytics.RetentionQuery{Query: cq, Bucket: bucket})
				return err
			}},
		}, opts)
		if err != nil {
			return out, fmt.Errorf("%s, %s: %w", rg.Name, RetentionView, err)
		}
		res.Range, res.Filter = rg.Name, RetentionView
		out = append(out, report(opts, res))
	}
	return out, nil
}

// report prints a view's timing to opts.Out, if set, and returns it.
func report(opts Options, res Result) Result {
	if opts.Out != nil {
		_, _ = fmt.Fprintf(opts.Out, "%-5s %-28s views     p50 %7.1f ms  p95 %7.1f ms  slowest query p95 %7.1f ms (%s)\n",
			res.Range, res.Filter, ms(res.P50), ms(res.P95), ms(res.SlowestQuery), res.SlowestQueryName)
	}
	return res
}

// job is one of a dashboard's queries.
type job struct {
	name string
	run  func() error
}

// ptrs points at each of fs.
func ptrs(fs []analytics.Filter) []*analytics.Filter {
	out := make([]*analytics.Filter, len(fs))
	for i := range fs {
		out[i] = &fs[i]
	}
	return out
}

// timeDashboard loads one dashboard opts.Runs times (after one warm-up):
// the overview for the range and the one before it, the series and the
// breakdowns, in one Dashboard call when q has it, else opts.Parallel
// queries at a time.
func timeDashboard(ctx context.Context, q Querier, qq analytics.Query, rg Range, opts Options) (Result, error) {
	if dq, ok := q.(DashboardQuerier); ok {
		return timeJobs(ctx, []job{{"dashboard", func() error {
			_, err := dq.Dashboard(ctx, analytics.DashboardQuery{Query: qq, Bucket: rg.Bucket, Dimensions: DashboardDimensions, Limit: 10})
			return err
		}}}, opts)
	}
	prev := qq
	prev.From, prev.To = qq.From-(qq.To-qq.From), qq.From
	jobs := []job{
		{"overview", func() error { _, err := q.Overview(ctx, qq); return err }},
		{"overview previous", func() error { _, err := q.Overview(ctx, prev); return err }},
		{"series", func() error {
			_, err := q.Series(ctx, analytics.SeriesQuery{Query: qq, Bucket: rg.Bucket})
			return err
		}},
	}
	for _, d := range DashboardDimensions {
		jobs = append(jobs, job{string(d), func() error {
			_, err := q.Breakdown(ctx, analytics.BreakdownQuery{Query: qq, Dimension: d, Limit: 10})
			return err
		}})
	}
	return timeJobs(ctx, jobs, opts)
}

// timeJobs runs jobs opts.Runs times (after one warm-up), opts.Parallel
// at a time, and times each run and each job.
func timeJobs(ctx context.Context, jobs []job, opts Options) (Result, error) {
	per := make([][]time.Duration, len(jobs))
	var walls []time.Duration
	for run := range opts.Runs + 1 {
		start := time.Now()
		sem := make(chan struct{}, max(1, opts.Parallel))
		var wg sync.WaitGroup
		errs := make([]error, len(jobs))
		times := make([]time.Duration, len(jobs))
		for i, j := range jobs {
			wg.Add(1)
			sem <- struct{}{}
			go func() {
				defer wg.Done()
				defer func() { <-sem }()
				t := time.Now()
				errs[i] = j.run()
				times[i] = time.Since(t)
			}()
		}
		wg.Wait()
		wall := time.Since(start)
		for i, err := range errs {
			if err != nil {
				return Result{}, fmt.Errorf("%s: %w", jobs[i].name, err)
			}
		}
		if run == 0 {
			continue // warm-up: the first load reads from disk
		}
		walls = append(walls, wall)
		for i := range jobs {
			per[i] = append(per[i], times[i])
		}
	}
	res := Result{P50: pct(walls, 50), P95: pct(walls, 95)}
	for i, ts := range per {
		if p := pct(ts, 95); p > res.SlowestQuery {
			res.SlowestQuery, res.SlowestQueryName = p, jobs[i].name
		}
	}
	return res, nil
}

// pct is the p-th percentile of ds (nearest rank).
func pct(ds []time.Duration, p int) time.Duration {
	if len(ds) == 0 {
		return 0
	}
	s := slices.Clone(ds)
	slices.Sort(s)
	i := (len(s)*p + 99) / 100
	return s[max(0, min(len(s)-1, i-1))]
}

// ms is d in milliseconds.
func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }
