package store

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
)

// personColumn is the column that names a person: the yearly person_id,
// or the daily visitor_id for a site that doesn't remember visitors
// (ADR 0122).
func personColumn(daily bool) string {
	if daily {
		return "visitor_id"
	}
	return "person_id"
}

// Users implements analytics.Store (ADR 0122): the people seen in q's
// range, the most sessions first. A second query reads when the listed
// people were first seen before the range, in the raw events kept.
func (s *Store) Users(ctx context.Context, q analytics.UsersQuery) ([]analytics.User, error) {
	s.gate.RLock()
	defer s.gate.RUnlock()
	if err := check(q.Query); err != nil {
		return nil, err
	}
	limit := q.Limit
	if limit <= 0 || limit > analytics.MaxUsers {
		limit = analytics.MaxUsers
	}
	col := personColumn(q.Daily)
	var p params
	// Sessions are the ones that began in the range (their entry page
	// view): a count, where distinct session IDs would hash them all. The
	// last place and device come in one arg_max.
	rows, err := s.db.QueryContext(ctx, `SELECT id, f, l, n, v, ch, x.country, x.city, x.browser, x.os, x.device FROM (
    SELECT `+col+` AS id, epoch_ms(min(ts)) AS f, epoch_ms(max(ts)) AS l, count(*) FILTER (WHERE entry) AS n,
           count(*) FILTER (WHERE kind = `+strconv.Itoa(int(analytics.KindPageview))+`) AS v, arg_min(channel, ts) AS ch,
           arg_max({'country': country, 'city': city, 'browser': browser, 'os': os, 'device': device}, ts) AS x
    FROM events WHERE `+where(&p, q.Query, q.From, q.To)+` AND `+col+` <> 0
    GROUP BY 1 ORDER BY n DESC, l DESC, id LIMIT `+strconv.Itoa(limit)+`
) ORDER BY n DESC, l DESC, id`, p...)
	if err != nil {
		return nil, err
	}
	out := []analytics.User{}
	index := map[uint64]int{}
	for rows.Next() {
		var id uint64
		var u analytics.User
		if err := rows.Scan(&id, &u.FirstSeen, &u.LastSeen, &u.Sessions, &u.Pageviews,
			&u.Channel, &u.Country, &u.City, &u.Browser, &u.OS, &u.Device); err != nil {
			_ = rows.Close()
			return nil, err
		}
		u.ID = fmt.Sprintf("%016x", id)
		index[id] = len(out)
		out = append(out, u)
	}
	if err := finish(rows); err != nil {
		return nil, err
	}
	if q.Daily || len(out) == 0 {
		return out, nil
	}
	return out, s.firstSeen(ctx, q.Site, q.From, index, out)
}

// firstSeen moves each listed person's FirstSeen back to their first
// event before from, when there is one.
func (s *Store) firstSeen(ctx context.Context, site, from int64, index map[uint64]int, out []analytics.User) error {
	var p params
	in := make([]string, 0, len(index))
	for id := range index {
		in = append(in, p.addU64(id))
	}
	rows, err := s.db.QueryContext(ctx, `SELECT person_id, epoch_ms(min(ts)) FROM events
WHERE site_id = `+p.add(uint32(site))+` AND ts < `+p.add(time.UnixMilli(from).UTC())+` AND person_id IN (`+strings.Join(in, ", ")+`)
GROUP BY 1`, p...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id uint64
		var first int64
		if err := rows.Scan(&id, &first); err != nil {
			return err
		}
		if i, ok := index[id]; ok {
			out[i].FirstSeen = first
		}
	}
	return rows.Err()
}

// User implements analytics.Store (ADR 0122): the UTC days (Unix ms,
// oldest first) in q's range on which the person was seen.
func (s *Store) User(ctx context.Context, q analytics.UserQuery) ([]int64, error) {
	s.gate.RLock()
	defer s.gate.RUnlock()
	if q.To <= q.From {
		return nil, badQuery("the range is empty: from %d is not before to %d", q.From, q.To)
	}
	if (q.To-q.From)/86_400_000 > analytics.MaxActiveDays {
		return nil, badQuery("at most %d days", analytics.MaxActiveDays)
	}
	id, err := strconv.ParseUint(q.ID, 16, 64)
	if err != nil || id == 0 {
		return nil, badQuery("%q is not a person's ID; use one Users listed", q.ID)
	}
	var p params
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT epoch_ms(time_bucket(INTERVAL 1 DAY, ts)) FROM events
WHERE site_id = `+p.add(uint32(q.Site))+` AND ts >= `+p.add(time.UnixMilli(q.From).UTC())+` AND ts < `+p.add(time.UnixMilli(q.To).UTC())+
		` AND `+personColumn(q.Daily)+` = `+p.addU64(id)+` ORDER BY 1`, p...)
	if err != nil {
		return nil, err
	}
	out := []int64{}
	for rows.Next() {
		var d int64
		if err := rows.Scan(&d); err != nil {
			_ = rows.Close()
			return nil, err
		}
		out = append(out, d)
	}
	return out, finish(rows)
}

// retentionWidths are the periods a RetentionQuery takes. Weeks start on
// Monday, as DuckDB's time_bucket aligns them.
var retentionWidths = map[analytics.Bucket]struct {
	sql string
	ms  int64
}{
	analytics.BucketDay:  {"INTERVAL 1 DAY", 86_400_000},
	analytics.BucketWeek: {"INTERVAL 7 DAY", 7 * 86_400_000},
}

// Retention implements analytics.Store (ADR 0122): q's cohorts, oldest
// first. A person's cohort is the period of their first event in the raw
// events kept, unfiltered, so a person first seen before the range is in
// none; q's filters narrow which of their periods count as active.
func (s *Store) Retention(ctx context.Context, q analytics.RetentionQuery) ([]analytics.Cohort, error) {
	s.gate.RLock()
	defer s.gate.RUnlock()
	if err := check(q.Query); err != nil {
		return nil, err
	}
	w, ok := retentionWidths[q.Bucket]
	if !ok {
		return nil, badQuery("unknown bucket %q; use day or week", q.Bucket)
	}
	if (q.To-q.From+w.ms-1)/w.ms > analytics.MaxCohorts {
		return nil, badQuery("at most %d %ss; use a shorter range or week", analytics.MaxCohorts, q.Bucket)
	}
	var p params
	site := p.add(uint32(q.Site))
	from, to := p.add(time.UnixMilli(q.From).UTC()), p.add(time.UnixMilli(q.To).UTC())
	rows, err := s.db.QueryContext(ctx, `WITH firsts AS (
    SELECT person_id, min(ts) AS f FROM events WHERE site_id = `+site+` AND ts < `+to+` AND person_id <> 0
    GROUP BY 1 HAVING min(ts) >= `+from+`
), act AS (
    SELECT DISTINCT person_id, time_bucket(`+w.sql+`, ts) AS b FROM events WHERE `+where(&p, q.Query, q.From, q.To)+` AND person_id <> 0
)
SELECT epoch_ms(time_bucket(`+w.sql+`, f)) AS c, epoch_ms(b), count(*) FROM firsts JOIN act USING (person_id)
WHERE b >= time_bucket(`+w.sql+`, f) GROUP BY 1, 2 ORDER BY 1, 2`, p...)
	if err != nil {
		return nil, err
	}
	out := []analytics.Cohort{}
	for rows.Next() {
		var c, b, n int64
		if err := rows.Scan(&c, &b, &n); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if len(out) == 0 || out[len(out)-1].Start != c {
			out = append(out, analytics.Cohort{Start: c})
		}
		k := &out[len(out)-1]
		i := int((b - c) / w.ms)
		for len(k.Active) <= i {
			k.Active = append(k.Active, 0)
		}
		k.Active[i] = n
	}
	if err := finish(rows); err != nil {
		return nil, err
	}
	last := analytics.PeriodStart(q.To-1, q.Bucket)
	for i := range out {
		for n := int((last-out[i].Start)/w.ms) + 1; len(out[i].Active) < n; {
			out[i].Active = append(out[i].Active, 0)
		}
		out[i].Size = out[i].Active[0]
	}
	return out, nil
}
