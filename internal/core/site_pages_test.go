package core

import (
	"fmt"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// TestSitePagesAndEvents reads two visits' pages (entries, bounces, exits,
// time on page and LCP), their custom events, and one event's properties.
func TestSitePagesAndEvents(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{Port: 8080})
	h.deploy(web, "nginx:1")
	h.domain(web, "shop.example.com")
	if _, err := h.c.EnableServiceAnalytics(h.ctx, testSystem, web); err != nil {
		t.Fatal(err)
	}
	r, _ := analyticsRoute(h, "shop.example.com")
	var site, svc, rel int64
	_, _ = fmt.Sscanf(r.Tag, "%d.%d.%d", &site, &svc, &rel)
	ms := now().UnixMilli() - 60_000
	ev := func(v, off int64, k int, path, name, props string) []byte {
		return fmt.Appendf(nil, `{"t":%d,"s":%d,"sv":%d,"rl":%d,"k":%d,"p":%q,"n":%q,"v":%d,"pr":%q}`,
			ms+off, site, svc, rel, k, path, name, v, props)
	}
	h.rt.AppendSpool(ev(1, 0, 1, "/", "", ""), ev(1, 6_000, 1, "/pricing", "", ""),
		ev(1, 9_000, 2, "/pricing", "signup", `{"plan":"pro"}`), ev(2, 20_000, 1, "/", "", ""),
		ev(2, 21_000, 2, "/", "signup", `{"plan":"free"}`),
		fmt.Appendf(nil, `{"t":%d,"s":%d,"sv":%d,"rl":%d,"k":5,"p":"/","v":1,"vt":{"lcp":1800,"inp":-1,"cls":0,"fcp":500,"ttfb":100}}`,
			ms+1_000, site, svc, rel))
	q := StatsQuery{From: now().Add(-time.Hour).UnixMilli(), To: now().Add(time.Hour).UnixMilli()}
	var pages apitypes.SitePages
	eventually(t, "the store to have the visits", func() bool {
		var err error
		pages, err = h.c.SitePages(h.ctx, testSystem, "shop", "shop.example.com", q, 10)
		return err == nil && len(pages.Pages) == 2
	})
	home := pages.Pages[0]
	if home.Path != "/" || home.Visitors != 2 || home.Entries != 2 || home.Bounces != 1 || home.Exits != 1 || home.TimeOnPageMs != 6_000 || home.LCPMs != 1800 {
		t.Errorf("/ = %+v, want two entries, one bounce, one exit, 6s on it, LCP 1.8 s", home)
	}
	if len(home.Series) == 0 || pages.Bucket != "hour" {
		t.Errorf("series = %+v in %s buckets, want hours", home.Series, pages.Bucket)
	}

	events, err := h.c.SiteEvents(h.ctx, testSystem, "shop", "shop.example.com", q, 10)
	if err != nil || len(events.Events) != 1 || events.Events[0].Count != 2 || events.Events[0].Previous != 0 || !events.Compared {
		t.Fatalf("events = %+v, %v; want signup twice, none before", events, err)
	}
	// The year before a year reaches past the event retention: its
	// change is unknown, not "new".
	year := StatsQuery{From: now().AddDate(-1, 0, 0).UnixMilli(), To: now().Add(time.Hour).UnixMilli()}
	if long, err := h.c.SiteEvents(h.ctx, testSystem, "shop", "shop.example.com", year, 10); err != nil || long.Compared {
		t.Errorf("a year's events = %+v, %v; want no comparison", long, err)
	}
	// Pages see no further back than the event retention, whatever the
	// store still has.
	days := 1
	if _, err := h.c.UpdateSite(h.ctx, testSystem, "shop", "shop.example.com", apitypes.UpdateSiteRequest{Settings: apitypes.SiteSettings{EventRetentionDays: &days}}); err != nil {
		t.Fatal(err)
	}
	h.rt.AppendSpool(fmt.Appendf(nil, `{"t":%d,"s":%d,"sv":%d,"rl":%d,"k":1,"p":"/old","v":3}`, ms-3*86_400_000, site, svc, rel))
	eventually(t, "the store to have the old visit", func() bool {
		st, err := h.c.SiteStats(h.ctx, testSystem, "shop", "shop.example.com", year)
		return err == nil && st.Overview.Visitors == 3
	})
	if kept, err := h.c.SitePages(h.ctx, testSystem, "shop", "shop.example.com", year, 10); err != nil || len(kept.Pages) != 2 || kept.Notice == "" {
		t.Errorf("a year's pages = %+v, %v; want the two since yesterday and a notice", kept, err)
	}
	props, err := h.c.SiteEventProps(h.ctx, testSystem, "shop", "shop.example.com", "signup", q, 10)
	if err != nil || len(props.Props) != 2 || props.Props[0].Key != "plan" {
		t.Errorf("props = %+v, %v; want plan's two values", props.Props, err)
	}
	if _, err := h.c.SiteEventProps(h.ctx, testSystem, "shop", "shop.example.com", "", q, 10); CodeOf(err) != apitypes.CodeValidation {
		t.Errorf("no event gave %v", err)
	}
}
