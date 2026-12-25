package core

import (
	"fmt"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/node"
)

// TestSiteBots reads a site's bots from both places: each bot's requests
// at the proxy, from the traffic tick, and the page loads the ingest left
// out, from the store.
func TestSiteBots(t *testing.T) {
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

	at := now().Truncate(time.Hour).Add(time.Minute)
	col := newCollector()
	h.trafficTick(col, at, node.HostTraffic{Host: "shop.example.com", Requests: 12, Status: [4]uint64{12},
		Bots: []node.BotCount{{ID: "gptbot", Requests: 4, Bytes: 2000}, {ID: "curl", Requests: 1, Bytes: 10}}})
	h.trafficTick(col, at.Add(time.Minute), node.HostTraffic{Host: "shop.example.com", Requests: 2, Status: [4]uint64{2},
		Bots: []node.BotCount{{ID: "gptbot", Requests: 2, Bytes: 1000, Refused: 1, Slowed: 1}}})
	block := map[string]string{"OpenAI": "block"}
	if _, err := h.c.UpdateSite(h.ctx, testSystem, "shop", "shop.example.com", apitypes.UpdateSiteRequest{Settings: apitypes.SiteSettings{Crawlers: &block}}); err != nil {
		t.Fatal(err)
	}
	ms := now().UnixMilli()
	for range 3 {
		h.rt.AppendSpool(fmt.Appendf(nil, `{"t":%d,"s":%d,"sv":%d,"k":6,"n":"headless-chrome","br":1,"p":""}`, ms-1000, siteID, svcID))
	}
	h.rt.AppendSpool(fmt.Appendf(nil, `{"t":%d,"s":%d,"sv":%d,"k":6,"br":2,"p":""}`, ms-1000, siteID, svcID))

	q := StatsQuery{From: at.Add(-time.Hour).UnixMilli(), To: now().Add(time.Hour).UnixMilli()}
	var got apitypes.SiteBots
	eventually(t, "the store to count the left-out page loads", func() bool {
		var err error
		got, err = h.c.SiteBots(h.ctx, testSystem, "shop", "shop.example.com", q)
		return err == nil && got.StoreOnline && len(got.LeftOut) == 2
	})
	if len(got.Requests) != 2 || got.Requests[0].Bot.ID != "gptbot" || got.Requests[0].Requests != 6 || got.Requests[0].Bytes != 3000 ||
		got.Requests[0].Bot.Operator != "OpenAI" || got.Requests[0].Bot.Kind != "ai-training" || got.Requests[1].Bot.ID != "curl" ||
		got.Requests[0].Refused != 1 || got.Requests[0].Slowed != 1 || got.Requests[0].Action != "block" || got.Requests[1].Action != "allow" {
		t.Errorf("requests at the proxy = %+v", got.Requests)
	}
	if len(got.RequestDays) != 1 || got.RequestDays[0].Bots != 7 || got.RequestDays[0].Requests != 14 {
		t.Errorf("request days = %+v", got.RequestDays)
	}
	if l := got.LeftOut[0]; l.Bot == nil || l.Bot.Name != "HeadlessChrome" || l.Reason != "user_agent" || l.Hits != 3 {
		t.Errorf("left out first = %+v", l)
	}
	if l := got.LeftOut[1]; l.Bot != nil || l.Reason != "automation" || l.Hits != 1 {
		t.Errorf("left out second = %+v", l)
	}
}
