package core

import (
	"fmt"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
	"github.com/NordTempo/tempoDock/internal/apitypes"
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
