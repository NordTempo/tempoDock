package store

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
)

// Compare implements analytics.Store (ADR 0119): a site's visitors,
// sessions, bounces, goal conversions, page loads and LCP over each of
// q's windows, in their order. A scan per window and table, read
// together as one query each for events and vitals: each scan reads
// only its window's days, where joining the events to the windows cost
// five times as long. Counts are approximate as for filtered queries.
func (s *Store) Compare(ctx context.Context, q analytics.CompareQuery) ([]analytics.WindowStats, error) {
	s.gate.RLock()
	defer s.gate.RUnlock()
	if len(q.Windows) == 0 || len(q.Windows) > analytics.MaxWindows {
		return nil, badQuery("compare 1 to %d windows", analytics.MaxWindows)
	}
	if len(q.Goals) > analytics.MaxGoals {
		return nil, badQuery("at most %d goals", analytics.MaxGoals)
	}
	for _, w := range q.Windows {
		if w.To <= w.From {
			return nil, badQuery("the window is empty: from %d is not before to %d", w.From, w.To)
		}
	}
	// perWindow is the query: sel, the window's columns, for each window
	// (its index and bounds bound as f and t) over the table's rows in it.
	perWindow := func(p *params, table string, sel func(f string) string) string {
		site := p.add(uint32(q.Site))
		parts := make([]string, len(q.Windows))
		for i, w := range q.Windows {
			f, t := p.add(time.UnixMilli(w.From).UTC()), p.add(time.UnixMilli(w.To).UTC())
			parts[i] = "SELECT " + strconv.Itoa(i) + ", " + sel(f) + " FROM " + table + " WHERE site_id = " + site +
				" AND ts >= " + f + " AND ts < " + t
		}
		return strings.Join(parts, "\nUNION ALL ")
	}
	out := make([]analytics.WindowStats, len(q.Windows))
	pageview := strconv.Itoa(int(analytics.KindPageview))
	var p params
	converted := "0"
	if len(q.Goals) > 0 {
		var either []string
		for _, g := range q.Goals {
			cond, err := goalSQL(&p, g)
			if err != nil {
				return nil, err
			}
			either = append(either, cond)
		}
		converted = "approx_count_distinct(visitor_id) FILTER (WHERE " + strings.Join(either, " OR ") + ")"
	}
	// A session counts in the window it began in: its entry and its
	// second page view (engaged) only if it began there (a custom event
	// can start it before its first page view).
	rows, err := s.db.QueryContext(ctx, perWindow(&p, "events", func(f string) string {
		return "approx_count_distinct(visitor_id)::BIGINT, count(*) FILTER (WHERE entry AND session_start >= " + f +
			"), count(*) FILTER (WHERE engaged AND session_start >= " + f + "), " + converted + "::BIGINT, count(*) FILTER (WHERE kind = " + pageview + " AND first_byte > 0)"
	}), p...)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var i int
		var st analytics.WindowStats
		var engaged int64
		if err := rows.Scan(&i, &st.Visitors, &st.Sessions, &engaged, &st.Converted, &st.PageLoads); err != nil {
			_ = rows.Close()
			return nil, err
		}
		st.Bounced = max(st.Sessions-engaged, 0)
		out[i] = st
	}
	if err := finish(rows); err != nil {
		return nil, err
	}
	p = nil
	rows, err = s.db.QueryContext(ctx, perWindow(&p, "vitals", func(string) string { return p75("lcp") + ", count(lcp)" }), p...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var i int
		var lcp float64
		var n int64
		if err := rows.Scan(&i, &lcp, &n); err != nil {
			return nil, err
		}
		out[i].LCP, out[i].LCPSamples = lcp, n
	}
	return out, rows.Err()
}
