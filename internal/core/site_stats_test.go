package core

import (
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// A dashboard is one request to the store; a store from before
// DashboardPath, which an update leaves running for a while, gets the
// separate requests instead and gives the same dashboard.
func TestSiteStatsAsksOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{Port: 8080})
	h.deploy(web, "nginx:1")
	h.domain(web, "shop.example.com")
	if _, err := h.c.EnableServiceAnalytics(h.ctx, testSystem, web); err != nil {
		t.Fatal(err)
	}
	r, _ := analyticsRoute(h, "shop.example.com")
	var siteID, svcID, relID int64
	_, _ = fmt.Sscanf(r.Tag, "%d.%d.%d", &siteID, &svcID, &relID)
	ms := now().UnixMilli()
	h.rt.AppendSpool(fmt.Appendf(nil, `{"t":%d,"s":%d,"sv":%d,"rl":%d,"k":1,"p":"/","v":1,"b":"Firefox"}`, ms-1000, siteID, svcID, relID))
	q := StatsQuery{Range: "24h"}
	var st apitypes.SiteStats
	eventually(t, "the dashboard to count the visitor", func() bool {
		var err error
		st, err = h.c.SiteStats(h.ctx, testSystem, "shop", "shop.example.com", q)
		return err == nil && st.StoreOnline && st.Overview.Visitors == 1
	})

	fs := h.rt.AnalyticsStore()
	before := fs.Calls()
	if _, err := h.c.SiteStats(h.ctx, testSystem, "shop", "shop.example.com", q); err != nil {
		t.Fatal(err)
	}
	if got := diffCalls(before, fs.Calls()); !reflect.DeepEqual(got, map[string]int{analytics.DashboardPath: 1}) {
		t.Errorf("requests for a dashboard = %v, want one to %s", got, analytics.DashboardPath)
	}

	fs.SetOld(true)
	before = fs.Calls()
	old, err := h.c.SiteStats(h.ctx, testSystem, "shop", "shop.example.com", q)
	if err != nil || !old.StoreOnline {
		t.Fatalf("from an older store: %+v, %v", old, err)
	}
	want := map[string]int{analytics.DashboardPath: 1, analytics.OverviewPath: 2, analytics.SeriesPath: 1, analytics.BreakdownPath: len(st.Breakdowns)}
	if got := diffCalls(before, fs.Calls()); !reflect.DeepEqual(got, want) {
		t.Errorf("requests to an older store = %v, want %v", got, want)
	}
	old.From, old.To = st.From, st.To // now moved on
	if !reflect.DeepEqual(old, st) {
		t.Errorf("an older store's dashboard = %+v, want %+v", old, st)
	}
}

// diffCalls is the dashboard's requests per path between two
// fakestore.Calls; the forwarder's writes don't count.
func diffCalls(before, after map[string]int) map[string]int {
	out := map[string]int{}
	for _, p := range []string{analytics.DashboardPath, analytics.OverviewPath, analytics.SeriesPath, analytics.BreakdownPath} {
		if n := after[p] - before[p]; n > 0 {
			out[p] = n
		}
	}
	return out
}

// A comparison with a year before reads that year's visitors; a store
// from before Compare answers with the range before, so the year is read
// on its own.
func TestSiteStatsCompareYear(t *testing.T) {
	t.Parallel()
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
	view := func(at time.Time, visitor int) {
		h.rt.AppendSpool(fmt.Appendf(nil, `{"t":%d,"s":%d,"sv":%d,"k":1,"p":"/","v":%d}`, at.UnixMilli(), siteID, svcID, visitor))
	}
	t0 := now()
	view(t0.Add(-time.Minute), 1)
	view(t0.Add(-25*time.Hour), 4) // the range before
	// A year before the range's start, as the store shifts it (around 29
	// February the end isn't a year before the end).
	year := t0.Add(-24*time.Hour).AddDate(-1, 0, 0)
	view(year.Add(time.Hour), 2)
	view(year.Add(2*time.Hour), 3)
	q := StatsQuery{Range: "24h", Compare: "year"}
	var st apitypes.SiteStats
	eventually(t, "a year before to count two visitors", func() bool {
		var err error
		st, err = h.c.SiteStats(h.ctx, testSystem, "shop", "shop.example.com", q)
		return err == nil && st.Overview.Visitors == 1 && st.Previous.Visitors == 2
	})
	h.rt.AnalyticsStore().SetCompareless(true)
	if old, err := h.c.SiteStats(h.ctx, testSystem, "shop", "shop.example.com", q); err != nil || old.Previous.Visitors != 2 {
		t.Errorf("from a store without Compare: previous %+v, %v; want the year's two visitors", old.Previous, err)
	}
	q.Compare = "none"
	if none, err := h.c.SiteStats(h.ctx, testSystem, "shop", "shop.example.com", q); err != nil || none.Previous.Visitors != 0 {
		t.Errorf("no comparison from a store without Compare: previous %+v, %v; want none", none.Previous, err)
	}
}
