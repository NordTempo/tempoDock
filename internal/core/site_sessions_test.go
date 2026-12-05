package core

import (
	"fmt"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// TestSiteSessions lists two visits, one reaching the site's goal, opens
// that one's events with the answering server and the release named, and
// counts the paths both took.
func TestSiteSessions(t *testing.T) {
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
	ev := func(v, off int64, k int, path, name string) []byte {
		return fmt.Appendf(nil, `{"t":%d,"s":%d,"sv":%d,"rl":%d,"k":%d,"p":%q,"n":%q,"v":%d,"sr":%d,"fb":40}`,
			ms+off, site, svc, rel, k, path, name, v, h.c.localID)
	}
	h.rt.AppendSpool(ev(1, 0, 1, "/", ""), ev(1, 5_000, 1, "/pricing", ""), ev(1, 9_000, 2, "/pricing", "signup"),
		ev(2, 20_000, 1, "/", ""))
	if _, err := h.c.AddSiteGoal(h.ctx, testSystem, "shop", "shop.example.com", apitypes.CreateGoalRequest{Name: "Signup",
		GoalStep: apitypes.GoalStep{Kind: "event", Match: "signup"}}); err != nil {
		t.Fatal(err)
	}
	q := StatsQuery{From: now().Add(-time.Hour).UnixMilli(), To: now().Add(time.Hour).UnixMilli()}
	var got apitypes.SiteSessions
	eventually(t, "the store to have the visits", func() bool {
		var err error
		got, err = h.c.SiteSessions(h.ctx, testSystem, "shop", "shop.example.com", q, nil, "", 10)
		return err == nil && len(got.Sessions) == 2
	})
	if s := got.Sessions[1]; s.Entry != "/" || s.Exit != "/pricing" || s.Pages != 2 || s.Events != 1 || !s.Goal {
		t.Errorf("first visit = %+v, want / to /pricing with the goal", s)
	}
	if only, err := h.c.SiteSessions(h.ctx, testSystem, "shop", "shop.example.com", q, []string{"goal"}, "", 10); err != nil || len(only.Sessions) != 1 {
		t.Errorf("goal sessions = %+v, %v; want one", only.Sessions, err)
	}
	if _, err := h.c.SiteSessions(h.ctx, testSystem, "shop", "shop.example.com", q, []string{"tall"}, "", 10); CodeOf(err) != apitypes.CodeValidation {
		t.Errorf("an unknown flag gave %v", err)
	}

	first := got.Sessions[1]
	events, err := h.c.SiteSession(h.ctx, testSystem, "shop", "shop.example.com", first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(events.Events) != 3 || events.Events[2].Kind != "event" || events.Events[2].Name != "signup" {
		t.Fatalf("events = %+v, want two pages and signup", events.Events)
	}
	if e := events.Events[0]; e.Server != h.c.localName() || e.FirstByteMs != 40 || e.Release == "" {
		t.Errorf("page view = %+v, want the control plane, 40 ms and the release", e)
	}
	if _, err := h.c.SiteSession(h.ctx, testSystem, "shop", "shop.example.com", "1-"+fmt.Sprint(first.Start)); CodeOf(err) != apitypes.CodeNotFound {
		t.Errorf("an unknown session gave %v", err)
	}

	j, err := h.c.SiteJourneys(h.ctx, testSystem, "shop", "shop.example.com", q, 2, 10)
	if err != nil || j.Sessions != 2 || len(j.Journeys) != 2 || len(j.Journeys[0].Pages) != 1 || len(j.Journeys[1].Pages) != 2 {
		t.Errorf("journeys = %+v, %v; want / and / > /pricing", j, err)
	}
	pricing := q
	pricing.Filters = []analytics.Filter{{Dimension: analytics.DimPage, Op: analytics.OpIs, Value: "/pricing"}}
	if j, err := h.c.SiteJourneys(h.ctx, testSystem, "shop", "shop.example.com", pricing, 2, 10); err != nil || len(j.Journeys) != 1 {
		t.Errorf("journeys by /pricing = %+v, %v; want / > /pricing alone", j, err)
	}
	if _, err := h.c.SiteJourneys(h.ctx, testSystem, "shop", "shop.example.com", q, 9, 10); CodeOf(err) != apitypes.CodeValidation {
		t.Errorf("9 steps gave %v", err)
	}
}
