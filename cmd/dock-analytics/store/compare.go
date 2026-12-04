package store

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
)

// Compare implements analytics.Store (ADR 0119): a site's visitors,
// sessions, bounces, goal conversions, page loads and LCP over each of q's windows,
// in their order. Two scans, events and vitals, each joined to the
// windows, reading only the days from the first window's start to the
// last one's end; counts are approximate as for filtered queries.
func (s *Store) Compare(ctx context.Context, q analytics.CompareQuery) ([]analytics.WindowStats, error) {
	s.gate.RLock()
	defer s.gate.RUnlock()
	if len(q.Windows) == 0 || len(q.Windows) > analytics.MaxWindows {
		return nil, badQuery("compare 1 to %d windows", analytics.MaxWindows)
	}
	if len(q.Goals) > analytics.MaxGoals {
		return nil, badQuery("at most %d goals", analytics.MaxGoals)
	}
	lo, hi := q.Windows[0].From, q.Windows[0].To
	for _, w := range q.Windows {
		if w.To <= w.From {
			return nil, badQuery("the window is empty: from %d is not before to %d", w.From, w.To)
		}
		lo, hi = min(lo, w.From), max(hi, w.To)
	}
	// The windows as a table (i, f, t), and the scan's bounds on the
	// joined table's site and time, so it reads only their days.
	windows := func(p *params, table string) (with, on string) {
		rows := make([]string, len(q.Windows))
		for i, w := range q.Windows {
			rows[i] = "(" + strconv.Itoa(i) + ", " + p.add(time.UnixMilli(w.From).UTC()) + "::TIMESTAMP, " +
				p.add(time.UnixMilli(w.To).UTC()) + "::TIMESTAMP)"
		}
		with = "WITH w(i, f, t) AS (VALUES " + strings.Join(rows, ", ") + ")"
		on = table + ".site_id = " + p.add(uint32(q.Site)) + " AND " + table + ".ts >= " + p.add(time.UnixMilli(lo).UTC()) +
			" AND " + table + ".ts < " + p.add(time.UnixMilli(hi).UTC()) + " AND " + table + ".ts >= w.f AND " + table + ".ts < w.t"
		return with, on
	}
	out := make([]analytics.WindowStats, len(q.Windows))
	pageview := strconv.Itoa(int(analytics.KindPageview))
	var p params
	with, on := windows(&p, "events")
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
	// A session counts in the window it began in: its entry there, and
	// its second page view (engaged) only if the session began there too.
	rows, err := s.db.QueryContext(ctx, with+`
SELECT w.i, approx_count_distinct(visitor_id)::BIGINT,
       count(*) FILTER (WHERE entry), count(*) FILTER (WHERE engaged AND session_start >= w.f), `+converted+`::BIGINT,
       count(*) FILTER (WHERE kind = `+pageview+` AND first_byte > 0)
FROM w LEFT JOIN events ON `+on+`
GROUP BY w.i`, p...)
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
	if err := rows.Close(); err != nil {
		return nil, err
	}
	p = nil
	with, on = windows(&p, "vitals")
	rows, err = s.db.QueryContext(ctx, with+`
SELECT w.i, `+p75("lcp")+`, count(lcp) FROM w LEFT JOIN vitals ON `+on+` GROUP BY w.i`, p...)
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
