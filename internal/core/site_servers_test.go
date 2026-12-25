package core

import (
	"fmt"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// TestSiteServers reads which server answered a site's cities and how
// fast, with the server placed by its public address and named for
// operators only.
func TestSiteServers(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.c.cfg.PublicIP = "203.0.113.10" // the fake store puts it in Frankfurt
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
	for i, fb := range []int{40, 60, 0} {
		h.rt.AppendSpool(fmt.Appendf(nil, `{"t":%d,"s":%d,"sv":%d,"k":1,"p":"/","v":%d,"cc":"NO","rg":"Oslo","ci":"Oslo","la":59.91,"lo":10.75,"fb":%d}`,
			ms-1000, siteID, svcID, i+1, fb))
	}
	q := StatsQuery{From: now().Add(-time.Hour).UnixMilli(), To: now().Add(time.Hour).UnixMilli()}
	var got apitypes.SiteServers
	eventually(t, "the store to have the visits", func() bool {
		var err error
		got, err = h.c.SiteServers(h.ctx, testSystem, "shop", "shop.example.com", q)
		return err == nil && len(got.Routes) == 1 && got.Routes[0].Visitors == 3
	})
	local := h.c.localID
	if r := got.Routes[0]; r != (apitypes.Route{Country: "NO", Region: "Oslo", City: "Oslo", Lat: 59.91, Lon: 10.75, Visitors: 3, Server: local, FirstByteMs: 50}) {
		t.Errorf("route = %+v", r)
	}
	if len(got.Servers) != 1 {
		t.Fatalf("servers = %+v", got.Servers)
	}
	s := got.Servers[0]
	if s.ID != local || s.Name != h.c.localName() || s.City != "Frankfurt am Main" || s.Lat == nil || *s.Lat != 50.11 || s.FirstByteMs != 50 {
		t.Errorf("server = %+v, want the control plane by name, in Frankfurt, 50 ms", s)
	}
	member := Actor{Kind: "token", OrgID: 1, Name: "ro", TokenID: 1, Scope: apitypes.ScopeRead}
	got, err := h.c.SiteServers(h.ctx, member, "shop", "shop.example.com", q)
	if err != nil || len(got.Servers) != 1 || got.Servers[0].Name != "the control plane" || got.Servers[0].City != "Frankfurt am Main" {
		t.Errorf("a member sees %+v, %v; want the control plane in Frankfurt, unnamed", got.Servers, err)
	}
}
