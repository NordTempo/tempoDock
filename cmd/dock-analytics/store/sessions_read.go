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
// added up from all its events (sessionPage), and the replay chunks of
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
	// The newest sessions are read from the newest day first, then eight
	// times as far back each time the page isn't full: a year of a busy
	// site is mostly never read.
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

// sessionWindow is how far back Sessions first reads.
const sessionWindow = 24 * time.Hour

// sessionCursor is a SessionsQuery.Before: the last session's start
// (Unix ms) and ID.
type sessionCursor struct {
	at int64
	id uint64
}

// sessionPage is the sessions one window gave, with each one's order key
// (its start, Unix ms) and visitor.
type sessionPage struct {
	sessions []analytics.Session
	keys     []int64
	visitors []uint64
}

// sessionPage reads up to limit+1 of the sessions that began in [from,
// to) and come after cur (nil for none), newest first. One scan of the
// window's events (and its tail) grouped by session, its errors joined.
func (s *Store) sessionPage(ctx context.Context, q analytics.SessionsQuery, from, to int64, cur *sessionCursor, limit int) (sessionPage, error) {
	var p params
	var only []string
	if cur != nil {
		// Past the cursor, in the order the page was read: start, then ID.
		atp := p.add(cur.at)
		only = append(only, "(k < "+atp+" OR (k = "+atp+" AND session_id < "+p.addU64(cur.id)+"))")
	}
	site := p.add(uint32(q.Site))
	lo, hi := p.add(time.UnixMilli(from).UTC()), p.add(time.UnixMilli(to).UTC())
	// A session's events are read from a day before the window (a late
	// event can be older than the session's start; never before the
	// range, as a whole-range read) to a day after it.
	headMs := max(q.From, from-sessionTail.Milliseconds())
	tailMs := time.UnixMilli(to).Add(sessionTail).UnixMilli()
	head, tail := p.add(time.UnixMilli(headMs).UTC()), p.add(time.UnixMilli(tailMs).UTC())
	// Sessions that began in the window, read with their events around it.
	scope := "site_id = " + site + " AND ts >= " + head + " AND ts < " + tail + " AND session_start >= " + lo + " AND session_start < " + hi
	matched := ""
	if len(q.Filters) > 0 {
		// Any of the session's events may match, its later ones too.
		matched = " AND session_id IN (SELECT session_id FROM events WHERE " + where(&p, q.Query, headMs, tailMs) + ")"
	}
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
		goal = "bool_or(" + strings.Join(either, " OR ") + ")"
	}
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
			only = append(only, "EXISTS (SELECT 1 FROM replay_chunks r WHERE r.site_id = "+site+" AND r.visitor_id = s.v AND r.ts_last >= s.st AND r.ts_first <= s.en + "+replayLate+")")
		default:
			return sessionPage{}, badQuery("unknown session flag %q; use %s", f, flagList())
		}
	}
	filter := ""
	if len(only) > 0 {
		filter = " WHERE " + strings.Join(only, " AND ")
	}
	pv := strconv.Itoa(int(analytics.KindPageview))
	rows, err := s.db.QueryContext(ctx, `WITH e AS (
    SELECT session_id, epoch_ms(min(session_start)) AS k, any_value(visitor_id) AS v, min(ts) AS st, max(ts) AS en,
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
    WHERE site_id = `+site+` AND ts >= `+head+` AND ts < `+tail+` AND session_id IN (SELECT session_id FROM e)
    GROUP BY session_id
),
s AS (SELECT e.*, coalesce(er.errs, 0) AS errs FROM e LEFT JOIN er USING (session_id))
SELECT session_id, k, v, epoch_ms(st), epoch_ms(en), pages, evs, errs, coalesce(entry, ''), coalesce(exit, ''), channel, referrer,
       country, region, city, browser, os, device, screen, slow, goal
FROM s`+filter+`
ORDER BY k DESC, session_id DESC LIMIT `+strconv.Itoa(limit+1), p...)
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

// flagList is the session flags, for an error.
func flagList() string {
	names := make([]string, len(analytics.SessionFlags))
	for i, f := range analytics.SessionFlags {
		names[i] = string(f)
	}
	return strings.Join(names, ", ")
}

// replayLate is how long after a session's last event its replay may
// begin, in SQL: the recorder loads after the page view it follows, so a
// one-page visit's recording starts after the visit's only event. A
// session gap, since the visitor's next session can't begin sooner.
var replayLate = "INTERVAL " + strconv.Itoa(int(SessionGap.Minutes())) + " MINUTE"

// sessionReplays sets each listed session's replay: the first recorded
// segment of its visitor in its time (or begun up to a session gap after
// it, replayLate), which names the replay stitched from it (Replays). One
// query over the list's visitors and span.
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
	// A chunk's day is its own start's, so one begun the day before can
	// reach into a session after midnight.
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

// Journeys implements analytics.Store (ADR 0120): each matching session's
// first q.Steps page views as a path, the most taken first. One scan of
// the range's page views, grouped by session, then by path: arg_min with
// a count keeps only each session's first pages, where a list of all its
// pages ran a year of a busy site out of memory.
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
	tailMs := time.UnixMilli(q.To).Add(sessionTail).UnixMilli()
	tail := p.add(time.UnixMilli(tailMs).UTC())
	matched := ""
	if len(q.Filters) > 0 {
		// Any of the session's events may match, its later ones too.
		matched = " AND session_id IN (SELECT session_id FROM events WHERE " + where(&p, q.Query, q.From, tailMs) + ")"
	}
	// A page view of the page before it (a reload, or a link to the same
	// page) is no step: of twice the steps' first page views, those that
	// repeat the one before are left out, then the steps taken. The bound
	// keeps each session's state fixed (arg_min's top N); a session that
	// repeats pages more than that shows fewer steps, as if it left.
	rows, err := s.db.QueryContext(ctx, `WITH s AS (
    SELECT arg_min(path, ts, `+strconv.Itoa(2*q.Steps)+`) AS seen FROM events
    WHERE site_id = `+site+` AND ts >= `+lo+` AND ts < `+tail+` AND session_start >= `+lo+` AND session_start < `+hi+`
      AND kind = `+strconv.Itoa(int(analytics.KindPageview))+matched+`
    GROUP BY session_id
)
SELECT list_filter(seen, lambda x, i: i = 1 OR x <> seen[i - 1])[1:`+strconv.Itoa(q.Steps)+`] AS pages, count(*)
FROM s GROUP BY pages ORDER BY 2 DESC, pages LIMIT `+strconv.Itoa(limit), p...)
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
