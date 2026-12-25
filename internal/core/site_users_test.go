package core

import (
	"fmt"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// TestSiteUsersAndRetention lists today's visitors while the site
// doesn't remember them, and people and cohorts once it does.
func TestSiteUsersAndRetention(t *testing.T) {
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
	// Today's visitors are the current UTC day's: the visits sit at its
	// start, and a run that would cross midnight is skipped.
	day := now().Truncate(24 * time.Hour)
	if day.Add(24*time.Hour).Sub(now()) < time.Minute {
		t.Skip("too close to midnight UTC for today's visitors")
	}
	ms := day.UnixMilli()
	ev := func(v, person, off int64) []byte {
		return fmt.Appendf(nil, `{"t":%d,"s":%d,"sv":%d,"rl":%d,"k":1,"p":"/","v":%d,"pn":%d}`, ms+off, site, svc, rel, v, person)
	}
	h.rt.AppendSpool(ev(1, 7, 0), ev(3, 7, 1), ev(2, 8, 2))
	q := StatsQuery{From: now().Add(-72 * time.Hour).UnixMilli(), To: now().Add(time.Hour).UnixMilli()}
	var users apitypes.SiteUsers
	eventually(t, "the store to have the visits", func() bool {
		var err error
		users, err = h.c.SiteUsers(h.ctx, testSystem, "shop", "shop.example.com", q, 10)
		return err == nil && len(users.Users) == 3
	})
	if !users.Daily || users.From <= q.From {
		t.Errorf("users = %+v, want today's 3 daily visitors", users)
	}
	if ret, err := h.c.SiteRetention(h.ctx, testSystem, "shop", "shop.example.com", q, ""); err != nil || ret.Remembers || ret.Notice == "" {
		t.Errorf("retention = %+v, %v; want a notice to turn on Remember visitors", ret, err)
	}

	on := true
	if _, err := h.c.UpdateSite(h.ctx, testSystem, "shop", "shop.example.com", apitypes.UpdateSiteRequest{Settings: apitypes.SiteSettings{RememberVisitors: &on}}); err != nil {
		t.Fatal(err)
	}
	if users, err := h.c.SiteUsers(h.ctx, testSystem, "shop", "shop.example.com", q, 10); err != nil || users.Daily || len(users.Users) != 2 || users.Users[0].ID != "0000000000000007" || users.Users[0].Sessions != 2 {
		t.Errorf("users = %+v, %v; want person 7 with 2 visits, then 8", users, err)
	}
	if days, err := h.c.SiteUser(h.ctx, testSystem, "shop", "shop.example.com", "0000000000000007", q); err != nil || len(days.Days) != 1 {
		t.Errorf("person 7's days = %+v, %v; want today", days, err)
	}
	ret, err := h.c.SiteRetention(h.ctx, testSystem, "shop", "shop.example.com", q, "")
	if err != nil || !ret.Remembers || ret.Bucket != "day" || len(ret.Cohorts) != 1 || ret.Cohorts[0].Size != 2 {
		t.Errorf("retention = %+v, %v; want today's cohort of 2 by day", ret, err)
	}
	year := StatsQuery{From: now().AddDate(-1, 0, 0).UnixMilli(), To: now().UnixMilli()}
	if _, err := h.c.SiteRetention(h.ctx, testSystem, "shop", "shop.example.com", year, ""); CodeOf(err) != apitypes.CodeValidation {
		t.Errorf("a year of weeks gave %v, want a validation error", err)
	}
}
