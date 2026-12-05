package core

import (
	"context"

	"github.com/NordTempo/tempoDock/internal/analytics"
	"github.com/NordTempo/tempoDock/internal/analytics/bots"
	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/store"
)

// siteBotRequests caps the bots SiteBots lists from the proxy.
const siteBotRequests = 100

// SiteBots returns what bots did on a site in a range (ADR 0116): each
// bot's requests at the proxy to the site's service (from the traffic
// counts, so crawlers that never run the script count too), and the
// page loads the ingest and the store left out of its visits. An
// unreachable store gives the proxy's counts and StoreOnline false.
func (c *Core) SiteBots(ctx context.Context, a Actor, project, name string, q StatsQuery) (apitypes.SiteBots, error) {
	s, err := c.loadSite(ctx, a, project, name, apitypes.ScopeRead, "reading a site's bots")
	if err != nil {
		return apitypes.SiteBots{}, err
	}
	query, err := c.statsQuery(ctx, s, StatsQuery{Range: q.Range, From: q.From, To: q.To})
	if err != nil {
		return apitypes.SiteBots{}, err
	}
	out := apitypes.SiteBots{Site: s.site.Name, From: query.From, To: query.To,
		LeftOut: []apitypes.BotLeftOut{}, LeftOutDays: []apitypes.DayCount{},
		Requests: []apitypes.BotRequests{}, RequestDays: []apitypes.BotDay{}, Companies: bots.Operators()}
	if s.site.ServiceID != nil {
		// Hours whose start is in the range, as the traffic counts keep.
		since, until := query.From/1000, (query.To+999)/1000
		since -= since % trafficHour
		rows, err := c.store.TrafficBots(ctx, store.TrafficBotsParams{ServiceID: *s.site.ServiceID, Since: since, Until: until, Lim: siteBotRequests})
		if err != nil {
			return out, err
		}
		defaults, err := c.siteDefaults(ctx)
		if err != nil {
			return out, err
		}
		rules := crawlerRules(mergeSettings(defaults, siteOverrides(s.site)))
		for _, r := range rows {
			b := bots.ByID(r.Bot)
			out.Requests = append(out.Requests, apitypes.BotRequests{Bot: botInfo(b), Requests: r.Requests, Bytes: r.Bytes,
				Refused: r.Refused, Slowed: r.Slowed, Action: string(rules.Of(b))})
		}
		days, err := c.store.TrafficBotDays(ctx, store.TrafficBotDaysParams{ServiceID: *s.site.ServiceID, Since: since, Until: until})
		if err != nil {
			return out, err
		}
		for _, d := range days {
			out.RequestDays = append(out.RequestDays, apitypes.BotDay{Day: d.Day * 1000, Bots: d.Bots, Requests: d.Requests})
		}
	}
	cl, _ := c.analyticsClient()
	if cl == nil {
		out.StoreError = analyticsOff
		return out, nil
	}
	res, err := cl.Bots(ctx, analytics.BotsQuery{Query: analytics.Query{Site: query.Site, From: query.From, To: query.To}})
	if out.StoreOnline, out.StoreError, err = storeStatus(err); err != nil || !out.StoreOnline {
		return out, err
	}
	for _, r := range res.Rows {
		row := apitypes.BotLeftOut{Reason: botReasons[r.Reason], Hits: r.Hits}
		if r.Bot != "" {
			b := botInfo(bots.ByID(r.Bot))
			row.Bot = &b
		}
		if r.Network != "" {
			n := bots.NetworkByID(r.Network)
			row.Network = &apitypes.BotNetwork{ID: n.ID, Name: n.Name, Crawler: n.Crawler}
		}
		if row.Reason == "" {
			row.Reason = "signs" // a reason newer than this Dock
		}
		out.LeftOut = append(out.LeftOut, row)
	}
	for _, d := range res.Days {
		out.LeftOutDays = append(out.LeftOutDays, apitypes.DayCount{Day: d.Day, Count: d.Hits})
	}
	return out, nil
}

// botReasons name analytics.BotReason in the API.
var botReasons = map[analytics.BotReason]string{
	analytics.BotUserAgent: "user_agent", analytics.BotAutomation: "automation", analytics.BotHeaders: "headers",
	analytics.BotSigns: "signs", analytics.BotNetwork: "network", analytics.BotHosting: "hosting",
	analytics.BotRate: "rate",
}

// botInfo is a catalog bot in the API.
func botInfo(b bots.Bot) apitypes.Bot {
	return apitypes.Bot{ID: b.ID, Name: b.Name, Operator: b.Operator, Kind: string(b.Kind)}
}
