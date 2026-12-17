package sites

import (
	"context"

	"github.com/NordTempo/tempoDock/internal/analytics"
	"github.com/NordTempo/tempoDock/internal/analytics/bots"
	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/store"
)

const (
	siteBotRequests = 100
	trafficHour     = 3600
)

// Bots returns what bots did on a site in a range (ADR 0116): each
// bot's requests at the proxy to the site's service (from the traffic
// counts, so crawlers that never run the script count too), and the
// page loads the ingest and the store left out of its visits. An
// unreachable store gives the proxy's counts and StoreOnline false.
func (s *Service) Bots(ctx context.Context, site Site, q StatsQuery) (apitypes.SiteBots, error) {
	query, err := s.Query(ctx, site, StatsQuery{Range: q.Range, From: q.From, To: q.To})
	if err != nil {
		return apitypes.SiteBots{}, err
	}
	out := apitypes.SiteBots{Site: site.Row.Name, From: query.From, To: query.To,
		LeftOut: []apitypes.BotLeftOut{}, LeftOutDays: []apitypes.DayCount{},
		Requests: []apitypes.BotRequests{}, RequestDays: []apitypes.BotDay{}, Companies: bots.Operators()}
	if site.Row.ServiceID != nil {
		since, until := query.From/1000, (query.To+999)/1000
		since -= since % trafficHour
		rows, err := s.d.Store.TrafficBots(ctx, store.TrafficBotsParams{ServiceID: *site.Row.ServiceID, Since: since, Until: until, Lim: siteBotRequests})
		if err != nil {
			return out, err
		}
		set, err := s.Settings(ctx, site.Row)
		if err != nil {
			return out, err
		}
		rules := CrawlerRules(set)
		for _, r := range rows {
			b := bots.ByID(r.Bot)
			out.Requests = append(out.Requests, apitypes.BotRequests{Bot: botInfo(b), Requests: r.Requests, Bytes: r.Bytes,
				Refused: r.Refused, Slowed: r.Slowed, Action: string(rules.Of(b))})
		}
		days, err := s.d.Store.TrafficBotDays(ctx, store.TrafficBotDaysParams{ServiceID: *site.Row.ServiceID, Since: since, Until: until})
		if err != nil {
			return out, err
		}
		for _, d := range days {
			out.RequestDays = append(out.RequestDays, apitypes.BotDay{Day: d.Day * 1000, Bots: d.Bots, Requests: d.Requests})
		}
	}
	cl := s.d.Host.Client()
	if cl == nil {
		out.StoreError = AnalyticsOff
		return out, nil
	}
	res, err := cl.Bots(ctx, analytics.BotsQuery{Site: query.Site, From: query.From, To: query.To})
	if out.StoreOnline, out.StoreError, err = StoreStatus(err); err != nil || !out.StoreOnline {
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
			row.Reason = "signs"
		}
		out.LeftOut = append(out.LeftOut, row)
	}
	for _, d := range res.Days {
		out.LeftOutDays = append(out.LeftOutDays, apitypes.DayCount{Day: d.Day, Count: d.Hits})
	}
	return out, nil
}

var botReasons = map[analytics.BotReason]string{
	analytics.BotUserAgent: "user_agent", analytics.BotAutomation: "automation", analytics.BotHeaders: "headers",
	analytics.BotSigns: "signs", analytics.BotNetwork: "network", analytics.BotHosting: "hosting",
	analytics.BotRate: "rate", analytics.BotNoPage: "no_page", analytics.BotIdle: "idle",
}

func botInfo(b bots.Bot) apitypes.Bot {
	return apitypes.Bot{ID: b.ID, Name: b.Name, Operator: b.Operator, Kind: string(b.Kind)}
}

// CrawlerRules are a site's crawler rules (ADR 0123) as the proxy takes
// them; nil for none.
func CrawlerRules(set apitypes.SiteSettings) bots.Rules {
	if set.Crawlers == nil || len(*set.Crawlers) == 0 {
		return nil
	}
	r := make(bots.Rules, len(*set.Crawlers))
	for k, v := range *set.Crawlers {
		r[k] = bots.Action(v)
	}
	return r
}
