package store

import (
	"context"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
)

// TestBotsLeftOut writes the ingest's bot hits and page views from three
// kinds of network, and checks what counts as a visit and as a bot.
func TestBotsLeftOut(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	locate := func(prefix string) Location {
		switch prefix {
		case "198.51.100.0": // Censys: only scanners
			return Location{Country: "US", ASN: 398324}
		case "203.0.113.0": // Hetzner: hosting
			return Location{Country: "DE", ASN: 24940}
		}
		return Location{Country: "NO", City: "Oslo", ASN: 2119}
	}
	from := func(e analytics.Event, prefix string, signs uint8) analytics.Event {
		e.IPPrefix, e.Signs = prefix, signs
		return e
	}
	idle := func(e analytics.Event) analytics.Event {
		e.Idle = true
		return e
	}
	bot := analytics.Event{Time: day0.Add(time.Hour).UnixMilli(), Site: 1, Service: 10, Kind: analytics.KindBot, Name: "gptbot", Reason: analytics.BotUserAgent}
	batch := []analytics.Event{
		bot, bot,
		from(at(1, time.Hour, "/"), "198.51.100.0", 0),
		from(at(2, time.Hour, "/"), "203.0.113.0", analytics.HostingSigns),
		from(at(3, time.Hour, "/"), "203.0.113.0", 0), // someone on a VPN
		from(at(4, time.Hour, "/"), "192.0.2.0", analytics.HostingSigns),
		idle(from(at(5, time.Hour, "/"), "203.0.113.0", 0)),
		idle(from(at(6, time.Hour, "/"), "192.0.2.0", 0)), // a visitor who bounced
	}
	if _, _, err := s.Write(ctx, "server-1", 1, batch, locate); err != nil {
		t.Fatal(err)
	}
	// Counted again in a later batch: the day's row adds up.
	if _, _, err := s.Write(ctx, "server-1", 2, []analytics.Event{bot}, locate); err != nil {
		t.Fatal(err)
	}

	o, err := s.Overview(ctx, dayQuery)
	if err != nil {
		t.Fatal(err)
	}
	if o.Visitors != 3 || o.Pageviews != 3 {
		t.Errorf("visits: %+v, want the VPN user and the two visitors from Oslo", o)
	}
	res, err := s.Bots(ctx, analytics.BotsQuery{Query: dayQuery})
	if err != nil {
		t.Fatal(err)
	}
	want := []analytics.BotRow{
		{Bot: "gptbot", Reason: analytics.BotUserAgent, Hits: 3},
		{Network: "hetzner", Reason: analytics.BotHosting, Hits: 2},
		{Network: "censys", Reason: analytics.BotNetwork, Hits: 1},
	}
	if len(res.Rows) != len(want) {
		t.Fatalf("rows %+v, want %+v", res.Rows, want)
	}
	for i := range want {
		if res.Rows[i] != want[i] {
			t.Errorf("row %d: %+v, want %+v", i, res.Rows[i], want[i])
		}
	}
	if len(res.Days) != 1 || res.Days[0] != (analytics.BotDay{Day: day0.UnixMilli(), Hits: 6}) {
		t.Errorf("days %+v", res.Days)
	}
	// Pruning the site's events takes its bot counts too.
	if _, err := s.Prune(ctx, analytics.PruneQuery{Site: 1, Before: day0.Add(24 * time.Hour).UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	if res, err := s.Bots(ctx, analytics.BotsQuery{Query: dayQuery}); err != nil || len(res.Rows) != 0 {
		t.Errorf("after a prune: %+v, %v", res, err)
	}
	// Another site sees none of them.
	other := dayQuery
	other.Site = 2
	if res, err := s.Bots(ctx, analytics.BotsQuery{Query: other}); err != nil || len(res.Rows) != 0 {
		t.Errorf("site 2: %+v, %v", res, err)
	}
}
