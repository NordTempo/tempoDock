package store

import (
	"context"
	"database/sql"
	"strconv"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
)

const dimPageNext analytics.Dimension = "page_next"

const pageNextUnit = 100

const daysWithoutPageNext = `SELECT site_id, day::TIMESTAMP AS day FROM rollup_days
WHERE NOT stale AND day >= (SELECT min(ts)::DATE FROM events)
  AND (site_id, day) IN (SELECT (site_id, day) FROM rollups WHERE dim = 'page')
EXCEPT SELECT DISTINCT site_id, day::TIMESTAMP FROM rollups WHERE dim = '` + string(dimPageNext) + `'
EXCEPT SELECT site_id, day::TIMESTAMP FROM pruned_days
ORDER BY day, site_id`

func wholeDays(day, scope string) string {
	return `SELECT site_id FROM (SELECT site_id, sum(n) AS n FROM rollups WHERE dim = 'page' AND day = ` + day + ` GROUP BY ALL)
JOIN (SELECT site_id, count(*) AS n FROM events WHERE kind = 1 AND ` + scope + ` GROUP BY ALL) USING (site_id, n)`
}

func nextViews(cond string) string {
	return "SELECT *, lead(ts) OVER (PARTITION BY session_id ORDER BY ts) AS nx FROM events WHERE " + cond
}

func (s *Store) pagesPlan(ctx context.Context, q analytics.Query) (span, error) {
	if !s.filled.Load() {
		return span{raw: [][2]int64{{q.From, q.To}}}, nil
	}
	sp, err := s.plan(ctx, q)
	if err != nil || !sp.rolled() {
		return sp, err
	}
	days := `SELECT day FROM rollups WHERE site_id = $1 AND day >= $2 AND day < $3 AND dim = `
	var without sql.NullTime
	err = s.db.QueryRowContext(ctx, `SELECT max(day)::TIMESTAMP FROM (`+days+`'page' EXCEPT `+days+`'`+string(dimPageNext)+`')`,
		uint32(q.Site), sp.from, sp.to).Scan(&without)
	if without.Valid {
		sp.from = without.Time.UTC().Add(day)
	}
	return sp, err
}

// Pages implements analytics.Store (ADR 0121): q's pages, the most
// visited first, each with its entries, bounces, exits and time on page.
// Without filters the rolled-up days in the range are added up, as the
// dashboard's are: each day's page, entry_page and exit_page rows, and its
// page_next rows, which hold a page's bounces as their visitors and its
// time to the next views, in units of 100 ms, as their count. A day with
// page views but no page_next rows had lost raw page views before it could
// get them (wholeDays): it and the days before it are left out. The most visited pages
// are picked first, so a site with very many paths reads the rest only
// for those.
//
// Raw page views are read for the rest of the range, for filters, and for
// all of it until earlier days have page_next rows (fillEarlierDays): each
// one's next in its session over all the site's page views (and a day past
// the range, as sessions are: custom events can keep a session going past
// a session gap without a page view), then q's filters narrow what is
// counted. A second query reads the listed pages' visitors per bucket
// (pageDays for days).
func (s *Store) Pages(ctx context.Context, q analytics.PagesQuery) ([]analytics.PageStats, error) {
	s.gate.RLock()
	defer s.gate.RUnlock()
	if err := check(q.Query); err != nil {
		return nil, err
	}
	width, err := bucketOf(q.Bucket, q.Query)
	if err != nil {
		return nil, err
	}
	limit := q.Limit
	if limit <= 0 || limit > analytics.MaxPages {
		limit = analytics.MaxPages
	}
	sp, err := s.pagesPlan(ctx, q.Query)
	if err != nil {
		return nil, err
	}
	out := []analytics.PageStats{}
	if !sp.rolled() && len(sp.raw) == 0 {
		return out, nil
	}
	var p params
	pv := strconv.Itoa(int(analytics.KindPageview))
	var with, seen, more []string
	if sp.rolled() {
		days := " FROM rollups WHERE site_id = " + p.add(uint32(q.Site)) + " AND day >= " + p.add(sp.from) + " AND day < " + p.add(sp.to)
		rolled := func(dim analytics.Dimension) string { return days + " AND dim = '" + string(dim) + "'" }
		seen = append(seen, "SELECT value, visitors, n"+rolled(analytics.DimPage))
		more = append(more, "SELECT value, n, 0, 0, 0"+rolled(analytics.DimEntryPage), "SELECT value, 0, 0, n, 0"+rolled(analytics.DimExitPage),
			"SELECT value, 0, visitors, 0, n::BIGINT * "+strconv.Itoa(pageNextUnit)+rolled(dimPageNext))
	}
	for i, r := range sp.raw {
		views := "site_id = " + p.add(uint32(q.Site)) + " AND ts >= " + p.add(time.UnixMilli(r[0]).UTC()) +
			" AND ts < " + p.add(time.UnixMilli(r[1]).Add(sessionTail).UTC()) + " AND kind = " + pv
		raw := "raw" + strconv.Itoa(i)
		with = append(with, raw+` AS MATERIALIZED (SELECT path, `+distinct(q.Query, "visitor_id")+` AS visitors, count(*) AS views,
       count(*) FILTER (WHERE entry) AS entries, count(*) FILTER (WHERE entry AND nx IS NULL) AS bounces,
       count(*) FILTER (WHERE nx IS NULL) AS exits, coalesce(sum(epoch_ms(nx) - epoch_ms(ts)), 0) AS ms
FROM (`+nextViews(views)+`) WHERE `+where(&p, q.Query, r[0], r[1])+` GROUP BY path)`)
		seen = append(seen, "SELECT path, visitors, views FROM "+raw)
		more = append(more, "SELECT path, entries, bounces, exits, ms FROM "+raw)
	}
	with = append(with, `top AS MATERIALIZED (SELECT path, sum(visitors)::BIGINT AS visitors, sum(views)::BIGINT AS views
FROM (`+strings.Join(seen, "\nUNION ALL\n")+`) AS seen (path, visitors, views)
GROUP BY path ORDER BY 2 DESC, 3 DESC, path LIMIT `+strconv.Itoa(limit)+`)`)
	rows, err := s.db.QueryContext(ctx, `WITH `+strings.Join(with, ",\n")+`
SELECT path, visitors, views, sum(entries)::BIGINT, sum(bounces)::BIGINT, sum(exits)::BIGINT,
       coalesce(sum(ms) / nullif(views - sum(exits), 0), 0)::BIGINT
FROM top JOIN (`+strings.Join(more, "\nUNION ALL\n")+`) AS more (path, entries, bounces, exits, ms) USING (path)
GROUP BY path, visitors, views ORDER BY 2 DESC, 3 DESC, path`, p...)
	if err != nil {
		return nil, err
	}
	index := map[string]int{}
	for rows.Next() {
		var x analytics.PageStats
		if err := rows.Scan(&x.Path, &x.Visitors, &x.Views, &x.Entries, &x.Bounces, &x.Exits, &x.TimeOnPage); err != nil {
			_ = rows.Close()
			return nil, err
		}
		index[x.Path] = len(out)
		out = append(out, x)
	}
	if err := finish(rows); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return out, nil
	}
	if err := s.pageLCP(ctx, q.Query, index, out); err != nil {
		return nil, err
	}
	if width == "" {
		return out, nil
	}
	add := func(i int, pt analytics.CountPoint) { out[i].Series = append(out[i].Series, pt) }
	if q.Bucket != analytics.BucketDay {
		return out, s.keyedSeries(ctx, where, q.Query, width, "path", distinct(q.Query, "visitor_id"), "kind = "+pv, index, add)
	}
	return out, s.pageDays(ctx, q.Query, sp, index, add)
}

func (s *Store) pageLCP(ctx context.Context, q analytics.Query, index map[string]int, out []analytics.PageStats) error {
	var p params
	w, err := errorWhere(&p, q)
	if err != nil {
		return nil
	}
	in := make([]string, 0, len(index))
	for k := range index {
		in = append(in, p.add(k))
	}
	rows, err := s.db.QueryContext(ctx, `SELECT path, `+p75("lcp")+` FROM vitals WHERE `+w+` AND lcp IS NOT NULL
AND path IN (`+strings.Join(in, ", ")+`) GROUP BY path`, p...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var path string
		var lcp float64
		if err := rows.Scan(&path, &lcp); err != nil {
			return err
		}
		if i, ok := index[path]; ok && lcp >= 0 {
			out[i].LCP = lcp
		}
	}
	return rows.Err()
}

func (s *Store) pageDays(ctx context.Context, q analytics.Query, sp span, index map[string]int, add func(int, analytics.CountPoint)) error {
	var p params
	in := make([]string, 0, len(index))
	for k := range index {
		in = append(in, p.add(k))
	}
	paths := strings.Join(in, ", ")
	var parts []string
	if sp.rolled() {
		parts = append(parts, `SELECT value, epoch_ms(day::TIMESTAMP), visitors FROM rollups WHERE site_id = `+p.add(uint32(q.Site))+
			` AND dim = '`+string(analytics.DimPage)+`' AND day >= `+p.add(sp.from)+` AND day < `+p.add(sp.to)+` AND value IN (`+paths+`)`)
	}
	for _, r := range sp.raw {
		parts = append(parts, `SELECT path, epoch_ms(time_bucket(INTERVAL 1 DAY, ts)), `+distinct(q, "visitor_id")+` FROM events
WHERE `+where(&p, q, r[0], r[1])+` AND kind = `+strconv.Itoa(int(analytics.KindPageview))+` AND path IN (`+paths+`) GROUP BY 1, 2`)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT k, b, sum(n)::BIGINT FROM (`+strings.Join(parts, "\nUNION ALL\n")+`) AS parts (k, b, n)
GROUP BY k, b ORDER BY b`, p...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var k string
		var pt analytics.CountPoint
		if err := rows.Scan(&k, &pt.T, &pt.Count); err != nil {
			return err
		}
		if i, ok := index[k]; ok {
			add(i, pt)
		}
	}
	return rows.Err()
}

// Events implements analytics.Store (ADR 0121): q's custom events, the
// most frequent first, with their counts per bucket.
func (s *Store) Events(ctx context.Context, q analytics.EventsQuery) ([]analytics.EventStats, error) {
	s.gate.RLock()
	defer s.gate.RUnlock()
	if err := check(q.Query); err != nil {
		return nil, err
	}
	width, err := bucketOf(q.Bucket, q.Query)
	if err != nil {
		return nil, err
	}
	if len(q.Names) > analytics.MaxEvents {
		return nil, badQuery("at most %d event names", analytics.MaxEvents)
	}
	limit := q.Limit
	if limit <= 0 || limit > analytics.MaxEvents {
		limit = analytics.MaxEvents
	}
	var p params
	ev := "kind = " + strconv.Itoa(int(analytics.KindEvent))
	names := ""
	if len(q.Names) > 0 {
		in := make([]string, len(q.Names))
		for i, n := range q.Names {
			in[i] = p.add(n)
		}
		names = " AND name IN (" + strings.Join(in, ", ") + ")"
	}
	rows, err := s.db.QueryContext(ctx, `SELECT name, count(*), approx_count_distinct(visitor_id) FROM events
WHERE `+eventWhere(&p, q.Query, q.From, q.To)+` AND `+ev+names+`
GROUP BY name ORDER BY 2 DESC, name LIMIT `+strconv.Itoa(limit), p...)
	if err != nil {
		return nil, err
	}
	out := []analytics.EventStats{}
	index := map[string]int{}
	for rows.Next() {
		var x analytics.EventStats
		if err := rows.Scan(&x.Name, &x.Count, &x.Visitors); err != nil {
			_ = rows.Close()
			return nil, err
		}
		index[x.Name] = len(out)
		out = append(out, x)
	}
	if err := finish(rows); err != nil {
		return nil, err
	}
	if width == "" || len(out) == 0 {
		return out, nil
	}
	return out, s.keyedSeries(ctx, eventWhere, q.Query, width, "name", "count(*)", ev, index, func(i int, pt analytics.CountPoint) {
		out[i].Series = append(out[i].Series, pt)
	})
}

func (s *Store) keyedSeries(ctx context.Context, w func(*params, analytics.Query, int64, int64) string, q analytics.Query, width, col, agg, cond string,
	index map[string]int, add func(int, analytics.CountPoint)) error {
	var p params
	in := make([]string, 0, len(index))
	for k := range index {
		in = append(in, p.add(k))
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+col+`, epoch_ms(time_bucket(`+width+`, ts)) AS b, `+agg+` FROM events
WHERE `+w(&p, q, q.From, q.To)+` AND `+cond+` AND `+col+` IN (`+strings.Join(in, ", ")+`)
GROUP BY 1, b ORDER BY b`, p...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var k string
		var pt analytics.CountPoint
		if err := rows.Scan(&k, &pt.T, &pt.Count); err != nil {
			return err
		}
		if i, ok := index[k]; ok {
			add(i, pt)
		}
	}
	return rows.Err()
}

// EventProps implements analytics.Store (ADR 0121): how often q's event
// carried each value of each of its properties, the most frequent first.
// Properties are the JSON object dock.track sent; a value is read as
// text. A key is quoted in the JSON path with its backslashes and quotes
// escaped, so any key reads its own value.
func (s *Store) EventProps(ctx context.Context, q analytics.EventPropsQuery) ([]analytics.EventProp, error) {
	s.gate.RLock()
	defer s.gate.RUnlock()
	if err := check(q.Query); err != nil {
		return nil, err
	}
	if q.Event == "" {
		return nil, badQuery("name the event whose properties to read")
	}
	limit := q.Limit
	if limit <= 0 || limit > analytics.MaxEventProps {
		limit = analytics.MaxEventProps
	}
	var p params
	rows, err := s.db.QueryContext(ctx, `SELECT k, coalesce(json_extract_string(props, '$."' || replace(replace(k, '\', '\\'), '"', '\"') || '"'), '') AS v,
       count(*), approx_count_distinct(visitor_id)
FROM (SELECT props, visitor_id, unnest(json_keys(props)) AS k FROM events
      WHERE `+eventWhere(&p, q.Query, q.From, q.To)+` AND kind = `+strconv.Itoa(int(analytics.KindEvent))+`
        AND name = `+p.add(q.Event)+` AND props <> '')
GROUP BY k, v ORDER BY 3 DESC, k, v LIMIT `+strconv.Itoa(limit), p...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []analytics.EventProp{}
	for rows.Next() {
		var x analytics.EventProp
		if err := rows.Scan(&x.Key, &x.Value, &x.Count, &x.Visitors); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}
