package store

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
)

const sessionTail = 24 * time.Hour

// Sessions implements analytics.Store (ADR 0120): the sessions that began
// in q's range with an event matching its filters, newest first, each
// added up from all its events (sessionPage), and the replay chunks of
// the sessions listed looked up after. A page's sessions are picked by
// their times and counts, and only theirs are added up.
func (s *Store) Sessions(ctx context.Context, q analytics.SessionsQuery) (analytics.SessionsResult, error) {
	s.gate.RLock()
	defer s.gate.RUnlock()
	if err := check(q.Query); err != nil {
		return analytics.SessionsResult{}, err
	}
	if len(q.Goals) > analytics.MaxGoals {
		return analytics.SessionsResult{}, badQuery("at most %d goals", analytics.MaxGoals)
	}
	limit := q.Limit
	if limit <= 0 || limit > analytics.MaxSessions {
		limit = analytics.MaxSessions
	}
	to := q.To
	var cur *sessionCursor
	if q.Before != "" {
		at, id, ok := analytics.ParseSessionCursor(q.Before)
		bid, err := strconv.ParseUint(id, 10, 64)
		if !ok || err != nil {
			return analytics.SessionsResult{}, badQuery("before %q isn't a page's next", q.Before)
		}
		cur, to = &sessionCursor{at, bid}, min(to, at+1)
	}
	if to <= q.From {
		return analytics.SessionsResult{Sessions: []analytics.Session{}}, nil
	}

	var page sessionPage
	for span := sessionWindow.Milliseconds(); ; span *= 8 {
		from := max(q.From, to-span)
		var err error
		if page, err = s.sessionPage(ctx, q, from, to, cur, limit); err != nil {
			return analytics.SessionsResult{}, err
		}
		if len(page.sessions) > limit || from == q.From {
			break
		}
	}
	out := analytics.SessionsResult{Sessions: page.sessions}
	visitors := page.visitors
	if len(out.Sessions) > limit {
		out.Sessions, visitors = out.Sessions[:limit], visitors[:limit]
		out.Next = analytics.SessionCursor(page.keys[limit-1], out.Sessions[limit-1].ID)
	}
	return out, s.sessionReplays(ctx, q.Site, out.Sessions, visitors)
}

const sessionWindow = 24 * time.Hour

type sessionCursor struct {
	at int64
	id uint64
}

type sessionPage struct {
	sessions []analytics.Session
	keys     []int64
	visitors []uint64
}

func (s *Store) sessionPage(ctx context.Context, q analytics.SessionsQuery, from, to int64, cur *sessionCursor, limit int) (sessionPage, error) {
	var p params
	var only []string
	if cur != nil {

		atp := p.add(cur.at)
		only = append(only, "(k < "+atp+" OR (k = "+atp+" AND session_id < "+p.addU64(cur.id)+"))")
	}
	site := p.add(uint32(q.Site))
	lo, hi := p.add(time.UnixMilli(from).UTC()), p.add(time.UnixMilli(to).UTC())

	headMs := max(q.From, from-sessionTail.Milliseconds())
	tailMs := time.UnixMilli(to).Add(sessionTail).UnixMilli()
	head, tail := p.add(time.UnixMilli(headMs).UTC()), p.add(time.UnixMilli(tailMs).UTC())

	scope := "site_id = " + site + " AND ts >= " + head + " AND ts < " + tail + " AND session_start >= " + lo + " AND session_start < " + hi
	pv := strconv.Itoa(int(analytics.KindPageview))
	kinds := " AND kind IN (" + pv + ", " + strconv.Itoa(int(analytics.KindEvent)) + ", " + strconv.Itoa(int(analytics.KindOutbound)) + ")"
	matched := ""
	if len(q.Filters) > 0 {

		matched = " AND session_id IN (SELECT session_id FROM events WHERE " + where(&p, q.Query, headMs, tailMs) + ")"
	}
	having := func(event string) string {
		return " AND session_id IN (SELECT session_id FROM events WHERE " + scope + kinds + " AND " + event + ")"
	}
	errScope := "site_id = " + site + " AND ts >= " + head + " AND ts < " + tail
	goal := "false"
	if len(q.Goals) > 0 {
		var either []string
		for _, g := range q.Goals {
			cond, err := goalSQL(&p, g)
			if err != nil {
				return sessionPage{}, err
			}
			either = append(either, cond)
		}
		goal = "(" + strings.Join(either, " OR ") + ")"
	}
	for _, f := range q.Only {
		switch f {
		case analytics.FlagLong:
			only = append(only, "en - st > INTERVAL 30 SECOND")
		case analytics.FlagBounced:
			only = append(only, "pages <= 1")
		case analytics.FlagGoal:
			matched += having(goal)
		case analytics.FlagSlow:
			matched += having("first_byte >= " + strconv.Itoa(analytics.SlowFirstByte))
		case analytics.FlagError:
			matched += " AND session_id IN (SELECT session_id FROM errors WHERE " + errScope + ")"
		case analytics.FlagReplay:
			matched += " AND visitor_id IN (SELECT visitor_id FROM replay_chunks WHERE site_id = " + site + " AND ts_last >= " + head + " AND ts_first <= " + tail + " + " + replayLate + ")"
			only = append(only, "EXISTS (SELECT 1 FROM replay_chunks r WHERE r.site_id = "+site+" AND r.visitor_id = s.v AND r.ts_last >= s.st AND r.ts_first <= s.en + "+replayLate+")")
		default:
			return sessionPage{}, badQuery("unknown session flag %q; use %s", f, flagList())
		}
	}
	filter := ""
	if len(only) > 0 {
		filter = " WHERE " + strings.Join(only, " AND ")
	}
	rows, err := s.db.QueryContext(ctx, `WITH page AS MATERIALIZED (
    SELECT session_id, start FROM (
        SELECT session_id, min(session_start) AS start, epoch_ms(start) AS k, any_value(visitor_id) AS v, min(ts) AS st, max(ts) AS en,
               count(*) FILTER (WHERE kind = `+pv+`) AS pages
        FROM events WHERE `+scope+matched+kinds+` GROUP BY session_id
    ) s`+filter+`
    ORDER BY k DESC, session_id DESC LIMIT `+strconv.Itoa(limit+1)+`
),
e AS (
    SELECT session_id, epoch_ms(min(session_start)) AS k, any_value(visitor_id) AS v, min(ts) AS st, max(ts) AS en,
           count(*) FILTER (WHERE kind = `+pv+`) AS pages, count(*) FILTER (WHERE kind = `+strconv.Itoa(int(analytics.KindEvent))+`) AS evs,
           arg_min(path, ts) FILTER (WHERE kind = `+pv+`) AS entry, arg_max(path, ts) FILTER (WHERE kind = `+pv+`) AS exit,
           arg_min(channel, ts) AS channel, arg_min(referrer, ts) AS referrer, arg_min(country, ts) AS country,
           arg_min(region, ts) AS region, arg_min(city, ts) AS city, arg_min(browser, ts) AS browser, arg_min(os, ts) AS os,
           arg_min(device, ts) AS device, arg_min(screen_w::VARCHAR || 'x' || screen_h::VARCHAR, ts) AS screen,
           coalesce(max(first_byte), 0) AS slow, bool_or(`+goal+`) AS goal
    FROM events WHERE `+scope+kinds+` AND (session_id, session_start) IN (SELECT session_id, start FROM page)
    GROUP BY session_id
),
er AS (
    SELECT session_id, count(*) AS errs FROM errors WHERE `+errScope+` AND session_id IN (SELECT session_id FROM page)
    GROUP BY session_id
)
SELECT session_id, k, v, epoch_ms(st), epoch_ms(en), pages, evs, coalesce(errs, 0), coalesce(entry, ''), coalesce(exit, ''), channel, referrer,
       country, region, city, browser, os, device, screen, slow, goal
FROM e LEFT JOIN er USING (session_id)
ORDER BY k DESC, session_id DESC`, p...)
	if err != nil {
		return sessionPage{}, err
	}
	out := sessionPage{sessions: []analytics.Session{}}
	for rows.Next() {
		var x analytics.Session
		var id, v uint64
		var k int64
		if err := rows.Scan(&id, &k, &v, &x.Start, &x.End, &x.Pages, &x.Events, &x.Errors, &x.Entry, &x.Exit, &x.Channel, &x.Referrer,
			&x.Country, &x.Region, &x.City, &x.Browser, &x.OS, &x.Device, &x.Screen, &x.SlowestByte, &x.Goal); err != nil {
			_ = rows.Close()
			return sessionPage{}, err
		}
		x.ID, x.Visitor = strconv.FormatUint(id, 10), strconv.FormatUint(v, 10)
		out.sessions = append(out.sessions, x)
		out.visitors, out.keys = append(out.visitors, v), append(out.keys, k)
	}
	if err := finish(rows); err != nil {
		return sessionPage{}, err
	}
	return out, nil
}

func flagList() string {
	names := make([]string, len(analytics.SessionFlags))
	for i, f := range analytics.SessionFlags {
		names[i] = string(f)
	}
	return strings.Join(names, ", ")
}

var replayLate = "INTERVAL " + strconv.Itoa(int(SessionGap.Minutes())) + " MINUTE"

func (s *Store) sessionReplays(ctx context.Context, site int64, out []analytics.Session, visitors []uint64) error {
	if len(out) == 0 {
		return nil
	}
	lo, hi := out[0].Start, out[0].End
	var p params
	sp := p.add(uint32(site))
	in := make([]string, 0, len(visitors))
	for i, v := range visitors {
		in = append(in, p.addU64(v))
		lo, hi = min(lo, out[i].Start), max(hi, out[i].End)
	}
	late := SessionGap.Milliseconds()
	from, to := time.UnixMilli(lo).UTC(), time.UnixMilli(hi+late).UTC()

	rows, err := s.db.QueryContext(ctx, `SELECT visitor_id, segment, ts_first, ts_last FROM replay_chunks
WHERE site_id = `+sp+` AND day >= `+p.add(from.Truncate(24*time.Hour).Add(-24*time.Hour))+` AND day <= `+p.add(to)+`
  AND ts_last >= `+p.add(from)+` AND ts_first <= `+p.add(to)+` AND visitor_id IN (`+strings.Join(in, ", ")+`)
ORDER BY ts_first`, p...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var v, seg uint64
		var first, last time.Time
		if err := rows.Scan(&v, &seg, &first, &last); err != nil {
			return err
		}
		for i := range out {
			if visitors[i] == v && out[i].Replay == "" && last.UnixMilli() >= out[i].Start && first.UnixMilli() <= out[i].End+late {
				out[i].Replay = groupHex(seg)
			}
		}
	}
	return rows.Err()
}

// Session implements analytics.Store (ADR 0120): one session's events and
// errors, oldest first, at most MaxSessionEvents, read from the day it
// began and the next.
func (s *Store) Session(ctx context.Context, q analytics.SessionQuery) ([]analytics.SessionEvent, error) {
	s.gate.RLock()
	defer s.gate.RUnlock()
	id, err := strconv.ParseUint(q.Session, 10, 64)
	if err != nil {
		return nil, badQuery("session %q isn't a session ID", q.Session)
	}
	var p params
	site, sid := p.add(uint32(q.Site)), p.addU64(id)
	at := time.UnixMilli(q.At).UTC()
	lo, hi := p.add(at.Add(-time.Hour)), p.add(at.Add(sessionTail))
	rows, err := s.db.QueryContext(ctx, `SELECT epoch_ms(ts), kind, name, path, props, first_byte, server_id, release_id FROM events
WHERE site_id = `+site+` AND ts >= `+lo+` AND ts < `+hi+` AND session_id = `+sid+` AND kind IN (`+
		fmt.Sprintf("%d, %d, %d", analytics.KindPageview, analytics.KindEvent, analytics.KindOutbound)+`)
UNION ALL
SELECT epoch_ms(ts), `+strconv.Itoa(int(analytics.KindError))+`, type, path, message, 0, 0, release_id FROM errors
WHERE site_id = `+site+` AND ts >= `+lo+` AND ts < `+hi+` AND session_id = `+sid+`
ORDER BY 1 LIMIT `+strconv.Itoa(analytics.MaxSessionEvents), p...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []analytics.SessionEvent{}
	for rows.Next() {
		var e analytics.SessionEvent
		var server, rel uint32
		if err := rows.Scan(&e.At, &e.Kind, &e.Name, &e.Path, &e.Props, &e.FirstByte, &server, &rel); err != nil {
			return nil, err
		}
		e.Server, e.Release = int64(server), int64(rel)
		out = append(out, e)
	}
	return out, rows.Err()
}

const journeySlice = 3_200_000

// Journeys implements analytics.Store (ADR 0120): each matching session's
// first q.Steps page views as a path, the most taken first. Pages are
// numbered in their sort order, so paths are grouped and sorted as
// numbers. Grouping by session holds every session's first pages in
// memory, so it groups one slice of the range at a time (journeySlices):
// a session is in the slice it began in, so the slices add up to the
// range.
func (s *Store) Journeys(ctx context.Context, q analytics.JourneysQuery) ([]analytics.Journey, error) {
	s.gate.RLock()
	defer s.gate.RUnlock()
	if err := check(q.Query); err != nil {
		return nil, err
	}
	if q.Steps < 2 || q.Steps > analytics.MaxSteps {
		return nil, badQuery("steps must be 2 to %d", analytics.MaxSteps)
	}
	limit := q.Limit
	if limit <= 0 || limit > analytics.MaxJourneys {
		limit = analytics.MaxJourneys
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	began := func(p *params, from, to int64) string {
		return "session_start >= " + p.add(time.UnixMilli(from).UTC()) + " AND session_start < " + p.add(time.UnixMilli(to).UTC())
	}
	tail := time.UnixMilli(q.To).Add(sessionTail).UnixMilli()
	views := func(p *params, from, to int64) string {
		in := began(p, from, to)
		w := where(p, analytics.Query{Site: q.Site}, q.From, tail) + " AND kind = " + strconv.Itoa(int(analytics.KindPageview)) + " AND " + in
		if len(q.Filters) > 0 {
			w += " AND session_id IN (SELECT session_id FROM journey_sessions WHERE " + in + ")"
		}
		return w
	}
	if len(q.Filters) > 0 {
		var p params
		if _, err := tx.ExecContext(ctx, `CREATE TEMP TABLE journey_sessions AS SELECT DISTINCT session_id, session_start FROM events
WHERE `+where(&p, q.Query, q.From, tail)+` AND `+began(&p, q.From, q.To), p...); err != nil {
			return nil, err
		}
	}
	var p params
	if _, err := tx.ExecContext(ctx, `CREATE TEMP TABLE journey_pages AS
SELECT path, (row_number() OVER (ORDER BY path))::INTEGER AS id FROM (SELECT DISTINCT path FROM events WHERE `+views(&p, q.From, q.To)+`)`, p...); err != nil {
		return nil, err
	}
	slices, err := journeySlices(ctx, tx, q, views, s.journeySlice/int64(q.Steps))
	if err != nil {
		return nil, err
	}
	var cols, first, names, joins []string
	for i := range q.Steps {
		n := strconv.Itoa(i + 1)
		cols, first = append(cols, "p"+n), append(first, "coalesce(seen["+n+"], 0) AS p"+n)
		names, joins = append(names, "j"+n+".path"), append(joins, "LEFT JOIN journey_pages j"+n+" ON j"+n+".id = p"+n)
	}
	path := strings.Join(cols, ", ")
	if _, err := tx.ExecContext(ctx, "CREATE TEMP TABLE journey_paths ("+strings.Join(cols, " INTEGER, ")+" INTEGER, sessions BIGINT)"); err != nil {
		return nil, err
	}
	for _, r := range slices {
		var p params
		if _, err := tx.ExecContext(ctx, `INSERT INTO journey_paths SELECT `+strings.Join(first, ", ")+`, count(*) FROM (
    SELECT list_filter(seen, lambda x, i: i = 1 OR x <> seen[i - 1]) AS seen FROM (
        SELECT arg_min(id, ts, `+strconv.Itoa(2*q.Steps)+`) AS seen FROM events JOIN journey_pages USING (path)
        WHERE `+views(&p, r[0], r[1])+` GROUP BY session_id
    )
) GROUP BY ALL`, p...); err != nil {
			return nil, err
		}
	}
	order := " ORDER BY n DESC, " + path
	rows, err := tx.QueryContext(ctx, `WITH top AS (
    SELECT `+path+`, sum(sessions)::BIGINT AS n FROM journey_paths GROUP BY `+path+order+` LIMIT `+strconv.Itoa(limit)+`
)
SELECT n, [`+strings.Join(names, ", ")+`] FROM top `+strings.Join(joins, " ")+order)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []analytics.Journey{}
	for rows.Next() {
		var pages []any
		var j analytics.Journey
		if err := rows.Scan(&j.Sessions, &pages); err != nil {
			return nil, err
		}
		for _, x := range pages {
			if s, ok := x.(string); ok {
				j.Pages = append(j.Pages, s)
			}
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

func journeySlices(ctx context.Context, tx *sql.Tx, q analytics.JourneysQuery, views func(*params, int64, int64) string, most int64) ([][2]int64, error) {
	var p params
	rows, err := tx.QueryContext(ctx, `SELECT epoch_ms(time_bucket(INTERVAL 1 HOUR, session_start)), count(*) FROM events
WHERE `+views(&p, q.From, q.To)+` GROUP BY 1 ORDER BY 1`, p...)
	if err != nil {
		return nil, err
	}
	var out [][2]int64
	from, held := q.From, int64(0)
	for rows.Next() {
		var hour, n int64
		if err := rows.Scan(&hour, &n); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if held > 0 && held+n > most {
			out, from, held = append(out, [2]int64{from, hour}), hour, 0
		}
		held += n
	}
	return append(out, [2]int64{from, q.To}), finish(rows)
}
