package store

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
)

// sessionTail is how long after its range a session that began in it is
// read: its later events.
const sessionTail = 24 * time.Hour

// Sessions implements analytics.Store (ADR 0120): the sessions that began
// in q's range with an event matching its filters, newest first, each
// added up from all its events. One scan of the range's events (and its
// tail) grouped by session, its errors joined, and the replay chunks of
// the sessions listed looked up after.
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
	if q.Before > 0 && q.Before < to {
		to = q.Before
	}
	if to <= q.From {
		return analytics.SessionsResult{Sessions: []analytics.Session{}}, nil
	}
	var p params
	site := p.add(uint32(q.Site))
	lo, hi := p.add(time.UnixMilli(q.From).UTC()), p.add(time.UnixMilli(to).UTC())
	tail := p.add(time.UnixMilli(to).Add(sessionTail).UTC())
	// Sessions that began in the range, read with their later events.
	scope := "site_id = " + site + " AND ts >= " + lo + " AND ts < " + tail + " AND session_start >= " + lo + " AND session_start < " + hi
	matched := ""
	if len(q.Filters) > 0 {
		matched = " AND session_id IN (SELECT session_id FROM events WHERE " + where(&p, q.Query, q.From, to) + ")"
	}
	goal := "false"
	if len(q.Goals) > 0 {
		var either []string
		for _, g := range q.Goals {
			cond, err := goalSQL(&p, g)
			if err != nil {
				return analytics.SessionsResult{}, err
			}
			either = append(either, cond)
		}
		goal = "bool_or(" + strings.Join(either, " OR ") + ")"
	}
	var only []string
	for _, f := range q.Only {
		switch f {
		case analytics.FlagLong:
			only = append(only, "en - st > INTERVAL 30 SECOND")
		case analytics.FlagBounced:
			only = append(only, "pages <= 1")
		case analytics.FlagGoal:
			only = append(only, "goal")
		case analytics.FlagSlow:
			only = append(only, "slow >= "+strconv.Itoa(analytics.SlowFirstByte))
		case analytics.FlagError:
			only = append(only, "errs > 0")
		case analytics.FlagReplay:
			only = append(only, "EXISTS (SELECT 1 FROM replay_chunks r WHERE r.site_id = "+site+" AND r.visitor_id = s.v AND r.ts_last >= s.st AND r.ts_first <= s.en)")
		default:
			return analytics.SessionsResult{}, badQuery("unknown session flag %q; use %s", f, flagList())
		}
	}
	filter := ""
	if len(only) > 0 {
		filter = " WHERE " + strings.Join(only, " AND ")
	}
	pv := strconv.Itoa(int(analytics.KindPageview))
	rows, err := s.db.QueryContext(ctx, `WITH e AS (
    SELECT session_id, any_value(visitor_id) AS v, min(ts) AS st, max(ts) AS en,
           count(*) FILTER (WHERE kind = `+pv+`) AS pages, count(*) FILTER (WHERE kind = `+strconv.Itoa(int(analytics.KindEvent))+`) AS evs,
           arg_min(path, ts) FILTER (WHERE kind = `+pv+`) AS entry, arg_max(path, ts) FILTER (WHERE kind = `+pv+`) AS exit,
           arg_min(channel, ts) AS channel, arg_min(referrer, ts) AS referrer, arg_min(country, ts) AS country,
           arg_min(region, ts) AS region, arg_min(city, ts) AS city, arg_min(browser, ts) AS browser, arg_min(os, ts) AS os,
           arg_min(device, ts) AS device, arg_min(screen_w::VARCHAR || 'x' || screen_h::VARCHAR, ts) AS screen,
           coalesce(max(first_byte), 0) AS slow, `+goal+` AS goal
    FROM events WHERE `+scope+matched+` AND kind IN (`+pv+`, `+strconv.Itoa(int(analytics.KindEvent))+`, `+strconv.Itoa(int(analytics.KindOutbound))+`)
    GROUP BY session_id
),
er AS (
    SELECT session_id, count(*) AS errs FROM errors
    WHERE site_id = `+site+` AND ts >= `+lo+` AND ts < `+tail+` AND session_id IN (SELECT session_id FROM e)
    GROUP BY session_id
),
s AS (SELECT e.*, coalesce(er.errs, 0) AS errs FROM e LEFT JOIN er USING (session_id))
SELECT session_id, v, epoch_ms(st), epoch_ms(en), pages, evs, errs, coalesce(entry, ''), coalesce(exit, ''), channel, referrer,
       country, region, city, browser, os, device, screen, slow, goal
FROM s`+filter+`
ORDER BY st DESC LIMIT `+strconv.Itoa(limit+1), p...)
	if err != nil {
		return analytics.SessionsResult{}, err
	}
	out := analytics.SessionsResult{Sessions: []analytics.Session{}}
	var visitors []uint64
	for rows.Next() {
		var x analytics.Session
		var id, v uint64
		if err := rows.Scan(&id, &v, &x.Start, &x.End, &x.Pages, &x.Events, &x.Errors, &x.Entry, &x.Exit, &x.Channel, &x.Referrer,
			&x.Country, &x.Region, &x.City, &x.Browser, &x.OS, &x.Device, &x.Screen, &x.SlowestByte, &x.Goal); err != nil {
			_ = rows.Close()
			return analytics.SessionsResult{}, err
		}
		x.ID, x.Visitor = strconv.FormatUint(id, 10), strconv.FormatUint(v, 10)
		out.Sessions = append(out.Sessions, x)
		visitors = append(visitors, v)
	}
	if err := rows.Close(); err != nil {
		return analytics.SessionsResult{}, err
	}
	if len(out.Sessions) > limit {
		out.Sessions, out.More, visitors = out.Sessions[:limit], true, visitors[:limit]
	}
	return out, s.sessionReplays(ctx, q.Site, out.Sessions, visitors)
}

// flagList is the session flags, for an error.
func flagList() string {
	names := make([]string, len(analytics.SessionFlags))
	for i, f := range analytics.SessionFlags {
		names[i] = string(f)
	}
	return strings.Join(names, ", ")
}

// sessionReplays sets each listed session's replay: the first recorded
// segment of its visitor in its time, which names the replay stitched
// from it (Replays). One query over the list's visitors and span.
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
	from, to := time.UnixMilli(lo).UTC(), time.UnixMilli(hi).UTC()
	rows, err := s.db.QueryContext(ctx, `SELECT visitor_id, segment, ts_first, ts_last FROM replay_chunks
WHERE site_id = `+sp+` AND day >= `+p.add(from.Truncate(24*time.Hour))+` AND day <= `+p.add(to)+`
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
			if visitors[i] == v && out[i].Replay == "" && last.UnixMilli() >= out[i].Start && first.UnixMilli() <= out[i].End {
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

// Journeys implements analytics.Store (ADR 0120): each matching session's
// first q.Steps page views as a path, the most taken first. One scan of
// the range's page views, grouped by session, then by path.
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
	var p params
	site := p.add(uint32(q.Site))
	lo, hi := p.add(time.UnixMilli(q.From).UTC()), p.add(time.UnixMilli(q.To).UTC())
	tail := p.add(time.UnixMilli(q.To).Add(sessionTail).UTC())
	matched := ""
	if len(q.Filters) > 0 {
		matched = " AND session_id IN (SELECT session_id FROM events WHERE " + where(&p, q.Query, q.From, q.To) + ")"
	}
	rows, err := s.db.QueryContext(ctx, `WITH s AS (
    SELECT list(path ORDER BY ts)[1:`+strconv.Itoa(q.Steps)+`] AS pages FROM events
    WHERE site_id = `+site+` AND ts >= `+lo+` AND ts < `+tail+` AND session_start >= `+lo+` AND session_start < `+hi+`
      AND kind = `+strconv.Itoa(int(analytics.KindPageview))+matched+`
    GROUP BY session_id
)
SELECT pages, count(*) FROM s GROUP BY pages ORDER BY 2 DESC, pages LIMIT `+strconv.Itoa(limit), p...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []analytics.Journey{}
	for rows.Next() {
		var pages []any
		var j analytics.Journey
		if err := rows.Scan(&pages, &j.Sessions); err != nil {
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
