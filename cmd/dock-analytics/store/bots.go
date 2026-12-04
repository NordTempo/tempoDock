package store

import (
	"cmp"
	"context"
	"database/sql/driver"
	"errors"
	"slices"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
	"github.com/NordTempo/tempoDock/internal/analytics/bots"
)

// Bots left out of visits (ADR 0116). The ingest leaves out what it can
// tell from the request and the page (KindBot); the store adds what only
// the address's network tells: anything from a crawler's or scanner's
// network, and hits from a hosting provider's network that showed some
// signs of automation (Event.Signs). Either way only a count is kept.

// botsSchema holds the counts: a row per UTC day, site, bot, network and
// reason, pruned with the site's events (Prune). Bot is the catalog's ID ("" when no user agent named it),
// network the network's ID for the network reasons.
const botsSchema = `
CREATE TABLE IF NOT EXISTS bot_days (
    day     DATE NOT NULL,
    site_id UINTEGER NOT NULL,
    bot     VARCHAR NOT NULL,
    network VARCHAR NOT NULL,
    reason  UTINYINT NOT NULL,
    hits    UBIGINT NOT NULL,
    PRIMARY KEY (site_id, day, bot, network, reason)
);
`

// botKey is a bot_days row's key.
type botKey struct {
	day          int64 // Unix ms of the day's start
	site         int64
	bot, network string
	reason       analytics.BotReason
}

// leaveOutBots takes the bot hits out of a batch, counted in hits, and
// looks up each kept event's location once (filling it in and dropping
// the prefix, so append doesn't look it up again). A bot's other events
// than page loads are dropped without a count, as the ingest does.
// Without locate there are no networks to go by, and events pass as
// they are.
func leaveOutBots(events []analytics.Event, locate Locator) (kept []analytics.Event, hits map[botKey]uint64) {
	kept = events[:0:0]
	for i := range events {
		e := events[i]
		if e.Kind == analytics.KindBot {
			hits = addHit(hits, &e, e.Name, "", e.Reason)
			continue
		}
		// Coordinates come from the store's own lookup, never from the
		// writer: they go into places, which every site shares.
		e.Lat, e.Lon = 0, 0
		if locate != nil && e.IPPrefix != "" {
			loc := locate(e.IPPrefix)
			e.Country, e.Region, e.City, e.IPPrefix = loc.Country, loc.Region, loc.City, ""
			e.Lat, e.Lon = loc.Lat, loc.Lon
			if n, ok := bots.NetworkOf(loc.ASN); ok && (n.Crawler || e.Signs >= analytics.HostingSigns) {
				if e.Kind == analytics.KindPageview {
					reason := analytics.BotHosting
					if n.Crawler {
						reason = analytics.BotNetwork
					}
					hits = addHit(hits, &e, "", n.ID, reason)
				}
				continue
			}
		}
		kept = append(kept, e)
	}
	return kept, hits
}

// addHit counts one hit, making the map on the first.
func addHit(hits map[botKey]uint64, e *analytics.Event, bot, network string, reason analytics.BotReason) map[botKey]uint64 {
	if hits == nil {
		hits = map[botKey]uint64{}
	}
	hits[botKey{day: e.Time - e.Time%dayMs, site: e.Site, bot: bot, network: network, reason: reason}]++
	return hits
}

// dayMs is a day in milliseconds.
const dayMs = int64(24 * time.Hour / time.Millisecond)

// writeBotHits adds a batch's counts in the open transaction.
func writeBotHits(ctx context.Context, ex driver.ExecerContext, hits map[botKey]uint64) error {
	for k, n := range hits {
		_, err := ex.ExecContext(ctx, `INSERT INTO bot_days VALUES ($1, $2, $3, $4, $5, $6)
			ON CONFLICT DO UPDATE SET hits = hits + excluded.hits`, []driver.NamedValue{
			{Ordinal: 1, Value: time.UnixMilli(k.day).UTC()}, {Ordinal: 2, Value: uint32(k.site)},
			{Ordinal: 3, Value: k.bot}, {Ordinal: 4, Value: k.network},
			{Ordinal: 5, Value: uint8(k.reason)}, {Ordinal: 6, Value: n},
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// Bots counts a site's left-out page loads in a range, by bot, network
// and reason and per day. Counts are per day: a day counts whole when
// any of it is in the range.
func (s *Store) Bots(ctx context.Context, q analytics.BotsQuery) (analytics.BotsResult, error) {
	s.gate.RLock()
	defer s.gate.RUnlock()
	if err := check(q.Query); err != nil {
		return analytics.BotsResult{}, err
	}
	from := time.UnixMilli(q.From - q.From%dayMs).UTC()
	to := time.UnixMilli(q.To).UTC()
	var res analytics.BotsResult
	rows, err := s.db.QueryContext(ctx, `SELECT bot, network, reason, sum(hits)::BIGINT AS n FROM bot_days
		WHERE site_id = $1 AND day >= $2 AND day < $3 GROUP BY ALL ORDER BY n DESC, bot, network, reason LIMIT $4`,
		uint32(q.Site), from, to, analytics.MaxBotRows)
	if err != nil {
		return res, err
	}
	for rows.Next() {
		var r analytics.BotRow
		var reason uint8
		if err := rows.Scan(&r.Bot, &r.Network, &reason, &r.Hits); err != nil {
			_ = rows.Close()
			return res, err
		}
		r.Reason = analytics.BotReason(reason)
		res.Rows = append(res.Rows, r)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return res, err
	}
	days, err := s.db.QueryContext(ctx, `SELECT day, sum(hits)::BIGINT FROM bot_days
		WHERE site_id = $1 AND day >= $2 AND day < $3 GROUP BY day`, uint32(q.Site), from, to)
	if err != nil {
		return res, err
	}
	defer func() { _ = days.Close() }()
	for days.Next() {
		var d analytics.BotDay
		var day time.Time
		if err := days.Scan(&day, &d.Hits); err != nil {
			return res, err
		}
		d.Day = day.UnixMilli()
		res.Days = append(res.Days, d)
	}
	slices.SortFunc(res.Days, func(a, b analytics.BotDay) int { return cmp.Compare(a.Day, b.Day) })
	return res, days.Err()
}
