package core

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/store"
)

// TestSiteReleases compares two releases: r2 went live an hour ago and
// every session since bounced where none did the hour before, so it is
// worse on bounce rate; r1's two hours before it saw nobody, so it is
// too early to tell. A down of the service's uptime check is a band on
// the chart.
func TestSiteReleases(t *testing.T) {
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{Port: 8080})
	h.deploy(web, "nginx:1")
	h.domain(web, "shop.example.com")
	if _, err := h.c.EnableServiceAnalytics(h.ctx, testSystem, web); err != nil {
		t.Fatal(err)
	}
	h.deploy(web, "nginx:2")
	r, _ := analyticsRoute(h, "shop.example.com")
	var siteID, svcID, relID int64
	_, _ = fmt.Sscanf(r.Tag, "%d.%d.%d", &siteID, &svcID, &relID)
	t0 := now()
	finishedAt(t, h, releaseID(t, h, svcID, 1), t0.Add(-3*time.Hour))
	finishedAt(t, h, releaseID(t, h, svcID, 2), t0.Add(-time.Hour))
	view := func(at time.Time, visitor int, path string) {
		h.rt.AppendSpool(fmt.Appendf(nil, `{"t":%d,"s":%d,"sv":%d,"k":1,"p":%q,"v":%d}`, at.UnixMilli(), siteID, svcID, path, visitor))
	}
	for v := range 40 {
		view(t0.Add(-90*time.Minute), v, "/") // before r2: two pages each
		view(t0.Add(-89*time.Minute), v, "/docs")
		view(t0.Add(-30*time.Minute), 100+v, "/") // after r2: one each
	}
	var got apitypes.SiteReleases
	eventually(t, "the store to have the visits", func() bool {
		var err error
		got, err = h.c.SiteReleases(h.ctx, testSystem, "shop", "shop.example.com")
		return err == nil && len(got.Releases) == 2 && got.Releases[0].After.Sessions == 40 && got.Releases[0].Before.Sessions == 40
	})
	if got.Service != "web" || got.Environment != "production" || got.Goals {
		t.Errorf("site %+v, want web in production without goals", got)
	}
	r2, r1 := got.Releases[0], got.Releases[1]
	if r2.Number != 2 || !r2.Active || r2.WindowMS < time.Hour.Milliseconds() || r2.WindowMS > time.Hour.Milliseconds()+60_000 {
		t.Errorf("r2 %+v, want the active release, an hour each side", r2)
	}
	if r2.Before.BounceRate != 0 || r2.After.BounceRate != 1 || r2.Verdict != "worse" ||
		len(r2.Changes) != 1 || r2.Changes[0] != (apitypes.ReleaseChange{Metric: "bounce_rate", Worse: true}) {
		t.Errorf("r2 %+v, want worse on bounce rate (0 to 1)", r2)
	}
	if r1.Number != 1 || r1.Active || r1.WindowMS != 2*time.Hour.Milliseconds() || r1.Verdict != "early" || r1.Before.Sessions != 0 || r1.After.Sessions != 40 {
		t.Errorf("r1 %+v, want two hours until r2, nobody the two before: early", r1)
	}

	check, err := h.c.AddUptimeCheck(h.ctx, testSystem, web, apitypes.AddUptimeCheckRequest{URL: "https://shop.example.com/"})
	if err != nil {
		t.Fatal(err)
	}
	down := t0.Add(-2 * time.Hour).Truncate(time.Second)
	if _, err := h.store.DB.ExecContext(h.ctx, "INSERT INTO uptime_events (check_id, kind, started_at, ended_at) VALUES (?, 'down', ?, ?)",
		check.ID, down, down.Add(6*time.Minute)); err != nil {
		t.Fatal(err)
	}
	stats, err := h.c.SiteStats(h.ctx, testSystem, "shop", "shop.example.com", StatsQuery{Range: "24h"})
	if err != nil {
		t.Fatal(err)
	}
	if len(stats.Outages) != 1 || !stats.Outages[0].From.Equal(down) || stats.Outages[0].To == nil || !stats.Outages[0].To.Equal(down.Add(6*time.Minute)) {
		t.Errorf("outages %+v, want the six minutes down", stats.Outages)
	}
	// A second check down since before 100 newer downs of the first: the
	// bands keep 100, the one that lasts among them.
	other, err := h.c.AddUptimeCheck(h.ctx, testSystem, web, apitypes.AddUptimeCheckRequest{URL: "https://shop.example.com/health"})
	if err != nil {
		t.Fatal(err)
	}
	lasting := t0.Add(-20 * time.Hour).Truncate(time.Second)
	if _, err := h.store.DB.ExecContext(h.ctx, "INSERT INTO uptime_events (check_id, kind, started_at) VALUES (?, 'down', ?)", other.ID, lasting); err != nil {
		t.Fatal(err)
	}
	for i := range 100 {
		at := t0.Add(-10*time.Hour + time.Duration(i)*time.Minute).Truncate(time.Second)
		if _, err := h.store.DB.ExecContext(h.ctx, "INSERT INTO uptime_events (check_id, kind, started_at, ended_at) VALUES (?, 'down', ?, ?)",
			check.ID, at, at.Add(30*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	if stats, err = h.c.SiteStats(h.ctx, testSystem, "shop", "shop.example.com", StatsQuery{Range: "24h"}); err != nil {
		t.Fatal(err)
	}
	if len(stats.Outages) != 100 || !stats.Outages[0].From.Equal(lasting) || stats.Outages[0].To != nil {
		t.Errorf("%d outages %+v; want 100, the lasting one first", len(stats.Outages), stats.Outages)
	}

	// After a move the site's visits, releases and outages before it were
	// another service's.
	moved := t0.Add(-80 * time.Minute).Truncate(time.Second)
	r2At := t0.Add(-time.Hour)
	if err := h.store.AddSiteMarker(h.ctx, store.AddSiteMarkerParams{SiteID: siteID, At: moved, Kind: "moved", Message: "moved"}); err != nil {
		t.Fatal(err)
	}
	if got, err := h.c.SiteReleases(h.ctx, testSystem, "shop", "shop.example.com"); err != nil || len(got.Releases) != 1 || got.Releases[0].WindowMS != r2At.Sub(moved).Milliseconds() {
		t.Errorf("after a move %+v %v, want r2 alone, looking back 20 minutes to the move", got.Releases, err)
	}
	if stats, err = h.c.SiteStats(h.ctx, testSystem, "shop", "shop.example.com", StatsQuery{Range: "24h"}); err != nil {
		t.Fatal(err)
	}
	if len(stats.Outages) != 1 || !stats.Outages[0].From.Equal(moved) || stats.Outages[0].To != nil {
		t.Errorf("after a move %+v, want the lasting down alone, from the move", stats.Outages)
	}
	if slices.ContainsFunc(stats.Markers, func(m apitypes.SiteMarker) bool { return m.Kind == "deploy" && m.At.Before(moved) }) {
		t.Errorf("markers %+v, want no deploys from before the move", stats.Markers)
	}
}

// TestReleaseVerdict weighs changes: past chance and big enough, one
// way or both, and too few sessions to tell.
func TestReleaseVerdict(t *testing.T) {
	side := func(sessions, bounced, visitors, converted int64, lcp float64) analytics.WindowStats {
		return analytics.WindowStats{Sessions: sessions, Bounced: bounced, Visitors: visitors, Converted: converted, LCP: lcp, LCPSamples: sessions}
	}
	for _, tc := range []struct {
		name          string
		before, after analytics.WindowStats
		want          string
		changes       []apitypes.ReleaseChange
	}{
		{"too few sessions", side(20, 0, 20, 10, 1000), side(20, 20, 20, 0, 3000), "early", nil},
		{"noise", side(1000, 500, 900, 150, 1600), side(1000, 520, 900, 140, 1700), "same", nil},
		{"slower paint", side(1000, 500, 900, 150, 1600), side(1000, 500, 900, 150, 2300), "worse",
			[]apitypes.ReleaseChange{{Metric: "lcp", Worse: true}}},
		{"fewer goals, faster", side(2000, 1000, 1800, 300, 2300), side(2000, 1000, 1800, 200, 1600), "mixed",
			[]apitypes.ReleaseChange{{Metric: "goal_rate", Worse: true}, {Metric: "lcp"}}},
		{"fewer bounces", side(2000, 1200, 1800, 0, 1600), side(2000, 1000, 1800, 0, 1600), "better",
			[]apitypes.ReleaseChange{{Metric: "bounce_rate"}}},
	} {
		got, changes := releaseVerdict(tc.before, tc.after, true)
		if got != tc.want || fmt.Sprint(changes) != fmt.Sprint(append([]apitypes.ReleaseChange{}, tc.changes...)) {
			t.Errorf("%s: %s %v, want %s %v", tc.name, got, changes, tc.want, tc.changes)
		}
	}
}

// TestSiteMissed estimates the visitors the script missed: 60 visitors
// loaded a page each while the proxy saw 80 page loads, so about 20
// more. Too few script loads for the proxy's, or a filter, and there is
// no estimate.
func TestSiteMissed(t *testing.T) {
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{Port: 8080})
	h.deploy(web, "nginx:1")
	h.domain(web, "shop.example.com")
	if _, err := h.c.EnableServiceAnalytics(h.ctx, testSystem, web); err != nil {
		t.Fatal(err)
	}
	r, _ := analyticsRoute(h, "shop.example.com")
	var siteID, svcID int64
	_, _ = fmt.Sscanf(r.Tag, "%d.%d", &siteID, &svcID)
	hour := now().Truncate(time.Hour).Add(-time.Hour) // a whole hour: the estimate ends at the last one
	for v := range 60 {
		h.rt.AppendSpool(fmt.Appendf(nil, `{"t":%d,"s":%d,"sv":%d,"k":1,"p":"/","v":%d,"fb":80}`, hour.UnixMilli(), siteID, svcID, v))
		// a single-page app's route change: no page load
		h.rt.AppendSpool(fmt.Appendf(nil, `{"t":%d,"s":%d,"sv":%d,"k":1,"p":"/docs","v":%d}`, hour.UnixMilli()+1000, siteID, svcID, v))
	}
	documents := func(n int) {
		t.Helper()
		if _, err := h.store.DB.ExecContext(h.ctx, `INSERT INTO traffic_stats (service_id, res, at, requests, status_2xx, status_3xx, status_4xx, status_5xx, bytes, duration_ms, documents)
			VALUES (?, 3600, ?, ?, 0, 0, 0, 0, 0, 0, ?) ON CONFLICT (service_id, res, at) DO UPDATE SET documents = excluded.documents`, svcID, hour.Unix(), n, n); err != nil {
			t.Fatal(err)
		}
	}
	documents(80)
	var got apitypes.SiteStats
	eventually(t, "the store to have the visits", func() bool {
		var err error
		got, err = h.c.SiteStats(h.ctx, testSystem, "shop", "shop.example.com", StatsQuery{Range: "24h"})
		return err == nil && got.Overview.Pageviews == 120
	})
	if got.Missed != 20 {
		t.Errorf("missed %d, want 20", got.Missed)
	}
	documents(130)
	if got, _ = h.c.SiteStats(h.ctx, testSystem, "shop", "shop.example.com", StatsQuery{Range: "24h"}); got.Missed != 0 {
		t.Errorf("missed %d with the script on fewer than half the page loads, want none", got.Missed)
	}
	documents(80)
	q := StatsQuery{Range: "24h", Filters: []analytics.Filter{{Dimension: analytics.DimPage, Op: analytics.OpIs, Value: "/"}}}
	if got, _ = h.c.SiteStats(h.ctx, testSystem, "shop", "shop.example.com", q); got.Missed != 0 {
		t.Errorf("missed %d with a filter, want none", got.Missed)
	}
	// A range that ends before the site moved here: the proxy's loads
	// then were another service's.
	before := StatsQuery{From: hour.Add(-time.Hour).UnixMilli(), To: hour.Add(time.Hour).UnixMilli()}
	if got, err := h.c.SiteStats(h.ctx, testSystem, "shop", "shop.example.com", before); err != nil || got.Missed != 20 {
		t.Fatalf("missed %d %v before any move, want 20", got.Missed, err)
	}
	// A move early in the range's first hour, before the range starts,
	// or half a second into it: the proxy's hour holds loads from before.
	for _, tc := range []struct {
		name     string
		at, from time.Time
	}{
		{"before the range in its hour", hour.Add(10 * time.Minute), hour.Add(30 * time.Minute)},
		{"half a second into the hour", hour.Add(500 * time.Millisecond), hour},
	} {
		_, _ = h.store.DB.ExecContext(h.ctx, "DELETE FROM site_markers WHERE site_id = ?", siteID)
		if err := h.store.AddSiteMarker(h.ctx, store.AddSiteMarkerParams{SiteID: siteID, At: tc.at, Kind: "moved", Message: "moved"}); err != nil {
			t.Fatal(err)
		}
		q := StatsQuery{From: tc.from.UnixMilli(), To: before.To}
		if got, err := h.c.SiteStats(h.ctx, testSystem, "shop", "shop.example.com", q); err != nil || got.Missed != 0 {
			t.Errorf("%s: missed %d %v, want none", tc.name, got.Missed, err)
		}
	}
	if err := h.store.AddSiteMarker(h.ctx, store.AddSiteMarkerParams{SiteID: siteID, At: now(), Kind: "moved", Message: "moved"}); err != nil {
		t.Fatal(err)
	}
	if got, err := h.c.SiteStats(h.ctx, testSystem, "shop", "shop.example.com", before); err != nil || got.Missed != 0 {
		t.Errorf("missed %d %v in a range before a move, want none", got.Missed, err)
	}
}

// TestSiteStatsCompare compares a day's overview with the day before,
// the same day a year before, or nothing.
func TestSiteStatsCompare(t *testing.T) {
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{Port: 8080})
	h.deploy(web, "nginx:1")
	h.domain(web, "shop.example.com")
	if _, err := h.c.EnableServiceAnalytics(h.ctx, testSystem, web); err != nil {
		t.Fatal(err)
	}
	r, _ := analyticsRoute(h, "shop.example.com")
	var siteID, svcID int64
	_, _ = fmt.Sscanf(r.Tag, "%d.%d", &siteID, &svcID)
	t0 := now().Add(-time.Hour)
	views := func(at time.Time, n int) {
		for v := range n {
			h.rt.AppendSpool(fmt.Appendf(nil, `{"t":%d,"s":%d,"sv":%d,"k":1,"p":"/","v":%d}`, at.UnixMilli(), siteID, svcID, v))
		}
	}
	views(t0, 3)
	views(t0.AddDate(0, 0, -1), 2)
	views(t0.AddDate(-1, 0, 0), 1)
	read := func(compare string) apitypes.SiteStats {
		t.Helper()
		got, err := h.c.SiteStats(h.ctx, testSystem, "shop", "shop.example.com", StatsQuery{Range: "24h", Compare: compare})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	eventually(t, "the store to have the visits", func() bool { return read("").Previous.Pageviews == 2 && read("").Overview.Pageviews == 3 })
	if got := read("year"); got.Previous.Pageviews != 1 {
		t.Errorf("a year before: %d page views, want 1", got.Previous.Pageviews)
	}
	if got := read("none"); got.Previous != (apitypes.AnalyticsOverview{}) || got.Overview.Pageviews != 3 {
		t.Errorf("no comparison: previous %+v, overview %+v", got.Previous, got.Overview)
	}
	if _, err := h.c.SiteStats(h.ctx, testSystem, "shop", "shop.example.com", StatsQuery{Compare: "week"}); CodeOf(err) != apitypes.CodeValidation {
		t.Errorf("compare week: %v, want invalid", err)
	}
}

// TestSiteCalendar marks the releases and outages in a range and offers
// the latest releases whatever the range.
func TestSiteCalendar(t *testing.T) {
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{Port: 8080})
	h.deploy(web, "nginx:1")
	h.domain(web, "shop.example.com")
	if _, err := h.c.EnableServiceAnalytics(h.ctx, testSystem, web); err != nil {
		t.Fatal(err)
	}
	h.deploy(web, "nginx:2")
	r, _ := analyticsRoute(h, "shop.example.com")
	var siteID, svcID int64
	_, _ = fmt.Sscanf(r.Tag, "%d.%d", &siteID, &svcID)
	t0 := now().Truncate(time.Second)
	finishedAt(t, h, releaseID(t, h, svcID, 1), t0.AddDate(0, 0, -40))
	finishedAt(t, h, releaseID(t, h, svcID, 2), t0.AddDate(0, 0, -3))
	check, err := h.c.AddUptimeCheck(h.ctx, testSystem, web, apitypes.AddUptimeCheckRequest{URL: "https://shop.example.com/"})
	if err != nil {
		t.Fatal(err)
	}
	down := t0.AddDate(0, 0, -2)
	if _, err := h.store.DB.ExecContext(h.ctx, "INSERT INTO uptime_events (check_id, kind, started_at, ended_at) VALUES (?, 'down', ?, ?)",
		check.ID, down, down.Add(6*time.Minute)); err != nil {
		t.Fatal(err)
	}
	got, err := h.c.SiteCalendar(h.ctx, testSystem, "shop", "shop.example.com", t0.AddDate(0, 0, -30).UnixMilli(), t0.UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Releases) != 1 || got.Releases[0].Number != 2 || !got.Releases[0].At.Equal(t0.AddDate(0, 0, -3)) {
		t.Errorf("releases %+v, want r2 three days ago", got.Releases)
	}
	if len(got.Outages) != 1 || !got.Outages[0].From.Equal(down) {
		t.Errorf("outages %+v, want the one two days ago", got.Outages)
	}
	if len(got.Latest) != 2 || got.Latest[0].Number != 2 || got.Latest[1].Number != 1 {
		t.Errorf("latest %+v, want r2 then r1", got.Latest)
	}
	// Since the site moved here ten days ago, r1 was another service's.
	if err := h.store.AddSiteMarker(h.ctx, store.AddSiteMarkerParams{SiteID: siteID, At: t0.AddDate(0, 0, -10), Kind: "moved", Message: "moved"}); err != nil {
		t.Fatal(err)
	}
	if got, err = h.c.SiteCalendar(h.ctx, testSystem, "shop", "shop.example.com", t0.AddDate(0, 0, -30).UnixMilli(), t0.UnixMilli()); err != nil || len(got.Latest) != 1 || got.Latest[0].Number != 2 || len(got.Releases) != 1 {
		t.Errorf("after a move %+v %v, want r2 alone", got, err)
	}
	// Down since before the move, which was before the calendar's months:
	// the outage there starts at the move.
	if _, err := h.store.DB.ExecContext(h.ctx, "INSERT INTO uptime_events (check_id, kind, started_at) VALUES (?, 'down', ?)", check.ID, t0.AddDate(0, 0, -20)); err != nil {
		t.Fatal(err)
	}
	got, err = h.c.SiteCalendar(h.ctx, testSystem, "shop", "shop.example.com", t0.AddDate(0, 0, -5).UnixMilli(), t0.UnixMilli())
	if err != nil || !slices.ContainsFunc(got.Outages, func(o apitypes.SiteOutage) bool { return o.To == nil && o.From.Equal(t0.AddDate(0, 0, -10)) }) {
		t.Errorf("outages %+v %v, want the lasting one from the move", got.Outages, err)
	}
	if _, err := h.c.SiteCalendar(h.ctx, testSystem, "shop", "shop.example.com", t0.AddDate(0, 0, -101).UnixMilli(), t0.UnixMilli()); CodeOf(err) != apitypes.CodeValidation {
		t.Errorf("101 days: %v, want invalid", err)
	}
}
