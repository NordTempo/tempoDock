package core

import (
	"fmt"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// TestSitePlaces reads a site's cities with their coordinates, filtered
// as the dashboard is.
func TestSitePlaces(t *testing.T) {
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
	for i, city := range []string{`"cc":"NO","rg":"Oslo","ci":"Oslo","la":59.91,"lo":10.75`, `"cc":"NO","rg":"Oslo","ci":"Oslo","la":59.91,"lo":10.75`, `"cc":"SE","ci":"Malmö","la":55.6,"lo":13`} {
		h.rt.AppendSpool(fmt.Appendf(nil, `{"t":%d,"s":%d,"sv":%d,"k":1,"p":"/","v":%d,%s}`, ms-1000, siteID, svcID, i+1, city))
	}
	q := StatsQuery{From: now().Add(-time.Hour).UnixMilli(), To: now().Add(time.Hour).UnixMilli()}
	var got apitypes.SitePlaces
	eventually(t, "the store to have both cities", func() bool {
		var err error
		got, err = h.c.SitePlaces(h.ctx, testSystem, "shop", "shop.example.com", q)
		return err == nil && len(got.Places) == 2
	})
	if p := got.Places[0]; p != (apitypes.Place{Country: "NO", Region: "Oslo", City: "Oslo", Lat: 59.91, Lon: 10.75, Visitors: 2}) {
		t.Errorf("first place = %+v", p)
	}
	q.Filters = []analytics.Filter{{Dimension: analytics.DimCountry, Op: analytics.OpIs, Value: "SE"}}
	got, err := h.c.SitePlaces(h.ctx, testSystem, "shop", "shop.example.com", q)
	if err != nil || len(got.Places) != 1 || got.Places[0].City != "Malmö" {
		t.Errorf("filtered by Sweden: %+v, %v", got, err)
	}
}
