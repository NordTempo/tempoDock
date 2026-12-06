package store

import (
	"context"
	"database/sql"
	"time"
)

// SessionGap is the longest pause within a session: a visitor's next
// event after a longer one starts a new session (ADR 0037).
const SessionGap = 30 * time.Minute

const maxVisitorSessions = 4

type sessions struct {
	m map[sessionKey][]*sessionState

	sweepAt int
	now     func() time.Time

	journal []undo
}

type sessionKey struct {
	site    int64
	visitor uint64
}

type sessionState struct {
	id  uint64
	src source

	start int64

	pageviews uint8

	first, last int64

	touched time.Time
}

type undo struct {
	key    sessionKey
	states []sessionState
	had    bool
}

type source struct {
	referrer, channel                 string
	utmSource, utmMedium, utmCampaign string
	utmTerm, utmContent               string
}

type mark struct {
	session uint64
	src     source

	start int64

	entry, engaged bool

	grew int64
}

const minSweep = 4096

func newSessions() *sessions {
	return &sessions{m: map[sessionKey][]*sessionState{}, sweepAt: minSweep, now: time.Now}
}

func (s *sessions) begin() { s.journal = make([]undo, 0, 16) }

func (s *sessions) commit() { s.journal = nil }

func (s *sessions) rollback() {
	for i := len(s.journal) - 1; i >= 0; i-- {
		u := s.journal[i]
		if !u.had {
			delete(s.m, u.key)
			continue
		}
		states := make([]*sessionState, len(u.states))
		for j := range u.states {
			st := u.states[j]
			states[j] = &st
		}
		s.m[u.key] = states
	}
	s.journal = nil
}

func (s *sessions) save(k sessionKey) {
	if s.journal == nil {
		return
	}
	states, had := s.m[k]
	u := undo{key: k, had: had, states: make([]sessionState, len(states))}
	for i, st := range states {
		u.states[i] = *st
	}
	s.journal = append(s.journal, u)
}

func (s *sessions) assign(site int64, visitor uint64, t int64, pageview bool, src source) mark {
	gap := SessionGap.Milliseconds()
	now := s.now()
	k := sessionKey{site, visitor}
	s.save(k)
	states := s.m[k]
	for _, st := range states {
		if t < st.first-gap || t > st.last+gap {
			continue
		}
		m := mark{session: st.id, src: st.src, start: st.start, grew: max(0, t-st.last) + max(0, st.first-t)}
		if pageview && st.pageviews < 2 {
			st.pageviews++
			m.entry, m.engaged = st.pageviews == 1, st.pageviews == 2
		}
		st.first, st.last, st.touched = min(st.first, t), max(st.last, t), now
		return m
	}
	st := &sessionState{id: sessionID(site, visitor, t), src: src, start: t, first: t, last: t, touched: now}
	if pageview {
		st.pageviews = 1
	}
	if len(states) == maxVisitorSessions {

		oldest := 0
		for i := range states {
			if states[i].touched.Before(states[oldest].touched) {
				oldest = i
			}
		}
		states = append(states[:oldest], states[oldest+1:]...)
	}
	s.m[k] = append(states, st)
	if len(s.m) >= s.sweepAt {
		s.sweep(now)
	}
	return mark{session: st.id, src: src, start: t, entry: pageview}
}

func (s *sessions) peek(site int64, visitor uint64, t int64) uint64 {
	gap := SessionGap.Milliseconds()
	for _, st := range s.m[sessionKey{site, visitor}] {
		if t >= st.first-gap && t <= st.last+gap {
			return st.id
		}
	}
	return 0
}

func (s *sessions) sweep(now time.Time) {
	for k, states := range s.m {
		live := states[:0:0]
		for _, st := range states {
			if now.Sub(st.touched) <= SessionGap {
				live = append(live, st)
			}
		}
		if len(live) == len(states) {
			continue
		}
		s.save(k)
		if len(live) == 0 {
			delete(s.m, k)
		} else {
			s.m[k] = live
		}
	}
	s.sweepAt = max(minSweep, 2*len(s.m))
}

func (s *sessions) prime(ctx context.Context, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, `
SELECT site_id, visitor_id, session_id, epoch_ms(min(session_start)), epoch_ms(min(ts)), epoch_ms(max(ts)),
       bool_or(entry)::UTINYINT + bool_or(engaged)::UTINYINT,
       arg_max(referrer, ts), arg_max(channel, ts), arg_max(utm_source, ts), arg_max(utm_medium, ts),
       arg_max(utm_campaign, ts), arg_max(utm_term, ts), arg_max(utm_content, ts)
FROM events
WHERE ts > (SELECT max(ts) FROM events) - INTERVAL 30 MINUTE
GROUP BY site_id, visitor_id, session_id`)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	now := s.now()
	for rows.Next() {
		var k sessionKey
		st := &sessionState{touched: now}
		src := &st.src
		if err := rows.Scan(&k.site, &k.visitor, &st.id, &st.start, &st.first, &st.last, &st.pageviews, &src.referrer, &src.channel,
			&src.utmSource, &src.utmMedium, &src.utmCampaign, &src.utmTerm, &src.utmContent); err != nil {
			return err
		}
		if len(s.m[k]) < maxVisitorSessions {
			s.m[k] = append(s.m[k], st)
		}
	}
	return rows.Err()
}

func sessionID(site int64, visitor uint64, t int64) uint64 {
	x := visitor ^ uint64(t)*0x9e3779b97f4a7c15 ^ uint64(site)<<48
	x ^= x >> 30
	x *= 0xbf58476d1ce4e5b9
	x ^= x >> 27
	x *= 0x94d049bb133111eb
	x ^= x >> 31
	return x
}
