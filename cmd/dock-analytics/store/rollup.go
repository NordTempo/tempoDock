package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
)

// Daily rollups (ADR 0037): per site and UTC day, each dimension's values
// with their visitors and counts, and the day's totals. An unfiltered
// dashboard adds up the days in its range and reads raw events only at
// the edges, so it costs the same however busy the site is; filtered
// queries read raw events. Rollups are kept when retention deletes old
// events.
//
// Days are UTC days, the days the visitor ID's salt changes on, so a
// day's visitors are nobody else's: visitors and sessions add up across
// days exactly.
//
// A day is rolled up once it is over. Events that arrive later for it (a
// spool's backlog) mark it stale, in the same transaction that writes
// them, and it is rolled up again. Queries treat stale and unbuilt days
// as raw. A day whose raw events were pruned is never rolled up again: its
// totals are all that is left of it, so a later event doesn't count.
const rollupSchema = `
CREATE TABLE IF NOT EXISTS rollups (
    day      DATE NOT NULL,
    site_id  UINTEGER NOT NULL,
    dim      VARCHAR NOT NULL,
    value    VARCHAR NOT NULL,
    visitors UINTEGER NOT NULL,
    n        UINTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS rollup_totals (
    day       DATE NOT NULL,
    site_id   UINTEGER NOT NULL,
    visitors  UINTEGER NOT NULL,
    pageviews UINTEGER NOT NULL,
    sessions  UINTEGER NOT NULL,
    engaged   UINTEGER NOT NULL,
    grew_ms   UBIGINT NOT NULL,
    events    UINTEGER NOT NULL
);
-- The days rolled up per site; stale ones got events after.
CREATE TABLE IF NOT EXISTS rollup_days (
    site_id UINTEGER NOT NULL,
    day     DATE NOT NULL,
    stale   BOOLEAN NOT NULL,
    PRIMARY KEY (site_id, day)
);
`

// prunedSchema is the days rolled up whose raw events, or some of them,
// are gone. A table of its own, so an older version can still open the
// store. Every start also adds the days such a version pruned: their
// totals count more events than the store has, and as events are pruned
// oldest first, so did the site's days before them.
const prunedSchema = `
CREATE TABLE IF NOT EXISTS pruned_days (
    site_id UINTEGER NOT NULL,
    day     DATE NOT NULL,
    PRIMARY KEY (site_id, day)
);
INSERT OR IGNORE INTO pruned_days
SELECT DISTINCT r.site_id, r.day FROM rollup_totals AS r JOIN (
    SELECT t.site_id, max(t.day) AS day FROM rollup_totals AS t LEFT JOIN (
        SELECT site_id, ts::DATE AS day, count(*) AS n FROM events GROUP BY site_id, ts::DATE
    ) AS e ON e.site_id = t.site_id AND e.day = t.day
    WHERE t.pageviews::BIGINT + t.events > coalesce(e.n, 0)
    GROUP BY t.site_id
) AS last ON last.site_id = r.site_id AND r.day <= last.day;
UPDATE rollup_days SET stale = false
WHERE stale AND EXISTS (SELECT 1 FROM pruned_days AS p WHERE p.site_id = rollup_days.site_id AND p.day = rollup_days.day);
`

func (s *Store) findPruned(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, prunedSchema); err != nil {
		return err
	}
	return tx.Commit()
}

type span struct {
	from, to time.Time
	raw      [][2]int64
}

func (s span) rolled() bool { return s.to.After(s.from) }

const day = 24 * time.Hour

func (s *Store) rollupSpan(ctx context.Context, site, from, to int64) (span, error) {
	first := time.UnixMilli(from).UTC().Add(day - time.Millisecond).Truncate(day)
	last := time.UnixMilli(to).UTC().Truncate(day)
	end := last
	if b := s.builtThrough(); b.Before(end) {
		end = b
	}
	if !end.After(first) {
		return span{raw: [][2]int64{{from, to}}}, nil
	}
	var stale sql.NullTime
	if err := s.db.QueryRowContext(ctx, "SELECT min(day)::TIMESTAMP FROM rollup_days WHERE site_id = $1 AND stale AND day >= $2 AND day < $3",
		uint32(site), first, end).Scan(&stale); err != nil {
		return span{}, err
	}
	if stale.Valid {
		end = stale.Time.UTC()
	}
	if !end.After(first) {
		return span{raw: [][2]int64{{from, to}}}, nil
	}
	sp := span{from: first, to: end}
	if from < first.UnixMilli() {
		sp.raw = append(sp.raw, [2]int64{from, first.UnixMilli()})
	}
	if end.UnixMilli() < to {
		sp.raw = append(sp.raw, [2]int64{end.UnixMilli(), to})
	}
	return sp, nil
}

func (s *Store) builtThrough() time.Time {
	s.rollMu.Lock()
	defer s.rollMu.Unlock()
	return s.rolledTo
}

type siteDay struct {
	site int64
	day  time.Time
}

func (s *Store) markStale(ctx context.Context, ex driver.ExecerContext, events []analytics.Event, now time.Time) (bool, error) {
	today := now.UTC().Truncate(day).UnixMilli()
	var days map[siteDay]bool
	for i := range events {
		if t := events[i].Time; t < today {
			if days == nil {
				days = map[siteDay]bool{}
			}
			days[siteDay{events[i].Site, time.UnixMilli(t).UTC().Truncate(day)}] = true
		}
	}
	marked := false
	for d := range days {
		args := []driver.NamedValue{{Ordinal: 1, Value: uint32(d.site)}, {Ordinal: 2, Value: d.day}}
		res, err := ex.ExecContext(ctx, `INSERT OR REPLACE INTO rollup_days SELECT $1::UINTEGER, $2::DATE, true
WHERE NOT EXISTS (SELECT 1 FROM pruned_days WHERE site_id = $1::UINTEGER AND day = $2::DATE)`, args)
		if err != nil {
			return false, err
		}
		if n, err := res.RowsAffected(); err != nil {
			return false, err
		} else if n == 0 {
			continue
		}
		s.staleGen[d]++
		marked = true
	}
	return marked, nil
}

func (s *Store) kickRollups(now time.Time, stale bool) {
	today := now.UTC().Truncate(day)
	if !stale && today.Equal(s.lastWriteDay) {
		return
	}
	s.lastWriteDay = today
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// RunRollups builds rollups whenever a write makes work (kickRollups),
// until ctx ends. It waits on a channel, with no timer: an idle store
// builds nothing. It starts with one pass, for what an earlier run left.
func (s *Store) RunRollups(ctx context.Context, logf func(string, ...any)) {
	for {
		if err := s.BuildRollups(ctx); err != nil && ctx.Err() == nil {
			logf("rollups: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-s.kick:
		}
	}
}

// BuildRollups rolls up every day that is over and isn't (or is stale),
// oldest first, one day per transaction. A day that got events while it
// was being rolled up is marked stale and left for the next pass (the
// write that brought them kicks it); any other failure stops the pass
// there, so later days wait.
func (s *Store) BuildRollups(ctx context.Context) error {

	var fillErr error
	if !s.filled.Load() {
		if fillErr = s.fillEarlierDays(ctx); fillErr == nil {
			s.filled.Store(true)
		}
	}
	work, err := s.rollupWork(ctx)
	if err != nil {
		return err
	}
	today := s.now().UTC().Truncate(day)
	for i := 0; i < len(work); {
		j := i
		var sites []int64
		for ; j < len(work) && work[j].day.Equal(work[i].day); j++ {
			sites = append(sites, work[j].site)
		}
		if err := s.buildDay(ctx, work[i].day, sites); err != nil {
			s.setBuiltThrough(work[i].day)
			return fmt.Errorf("roll up %s: %w", work[i].day.Format(time.DateOnly), err)
		}
		i = j
	}
	s.setBuiltThrough(today)

	if fillErr == nil {
		fillErr = s.fillCities(ctx)
	}
	return fillErr
}

func (s *Store) fillCities(ctx context.Context) error {
	find := s.cities.Load()
	if find == nil || find == s.citiesDone.Load() {
		return nil
	}
	if s.citiesFor != find {
		s.citiesFor, s.citiesAfter = find, ""
	}
	_, next, err := s.FillCoordinates(ctx, *find, s.citiesAfter)
	switch {
	case err != nil:
		return fmt.Errorf("place cities seen before the store kept coordinates: %w", err)
	case next != "":
		s.citiesAfter = next
		select {
		case s.kick <- struct{}{}:
		default:
		}
	default:
		s.citiesDone.Store(find)
	}
	return nil
}

func (s *Store) rollupWork(ctx context.Context) ([]siteDay, error) {
	return s.siteDays(ctx, `
SELECT site_id, day::TIMESTAMP FROM rollup_days WHERE stale
UNION
(SELECT DISTINCT site_id, ts::DATE::TIMESTAMP FROM events WHERE ts >= $1 AND ts < $2
 EXCEPT SELECT site_id, day::TIMESTAMP FROM rollup_days)
ORDER BY 2`, s.builtThrough(), s.now().UTC().Truncate(day))
}

func (s *Store) siteDays(ctx context.Context, query string, args ...any) ([]siteDay, error) {
	s.gate.RLock()
	defer s.gate.RUnlock()
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var work []siteDay
	for rows.Next() {
		var d siteDay
		if err := rows.Scan(&d.site, &d.day); err != nil {
			return nil, err
		}
		d.day = d.day.UTC()
		work = append(work, d)
	}
	return work, rows.Err()
}

func (s *Store) setBuiltThrough(t time.Time) {
	s.rollMu.Lock()
	defer s.rollMu.Unlock()
	s.rolledTo = t
}

var rollupDims = append(slices.Clip(analytics.Dimensions), dimPlace, dimPageNext)

const fillTrimDays = 30

// fillEarlierDays gives days rolled up by a version without one of the
// store's own dimensions that dimension's rows, from their raw events: one
// day per transaction, with the memory given back every fillTrimDays.
// Rebuilding a day drops all its rows, so a day an older version rebuilds
// after a downgrade is found again too.
func (s *Store) fillEarlierDays(ctx context.Context) error {
	for _, f := range []struct {
		dim  analytics.Dimension
		days string
	}{{dimPlace, daysWithoutPlaces}, {dimPageNext, daysWithoutPageNext}} {
		days, err := s.siteDays(ctx, f.days)
		if err != nil {
			return fmt.Errorf("find rollups without a %s: %w", f.dim, err)
		}
		filled := 0
		for i := 0; i < len(days); {
			j := i
			for j < len(days) && days[j].day.Equal(days[i].day) {
				j++
			}
			if err := s.fillDay(ctx, f.dim, days[i:j]); err != nil {
				return fmt.Errorf("add each %s to the rollup of %s: %w", f.dim, days[i].day.Format(time.DateOnly), err)
			}
			if filled++; filled%fillTrimDays == 0 {
				if _, err := s.TryTrim(ctx); err != nil {
					return err
				}
			}
			i = j
		}
	}
	return nil
}

func (s *Store) fillDay(ctx context.Context, dim analytics.Dimension, sites []siteDay) error {
	d := sites[0].day
	var p params
	ids := make([]string, len(sites))
	for i, x := range sites {
		ids[i] = p.add(uint32(x.site))
	}
	date, lo, hi := "DATE '"+d.Format(time.DateOnly)+"'", p.add(d), p.add(d.Add(day))
	scope := "site_id IN (" + strings.Join(ids, ", ") + ") AND ts >= " + lo + " AND ts < " + hi
	sel := rollupSQL(dim, date, scope)
	if dim == dimPageNext {
		sel = "SELECT * FROM (" + sel + ") AS f (day, site_id, dim, value, visitors, n)\nWHERE site_id IN (" + wholeDays(date, scope) + ")"
	}
	s.sizing.Lock()
	defer s.sizing.Unlock()
	s.gate.RLock()
	defer s.gate.RUnlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, "INSERT INTO rollups "+sel, p...); err != nil {
		return err
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return tx.Commit()
}

func (s *Store) buildDay(ctx context.Context, d time.Time, sites []int64) error {
	s.gate.RLock()
	defer s.gate.RUnlock()
	gens := make([]int, len(sites))
	s.writeMu.Lock()
	for i, site := range sites {
		gens[i] = s.staleGen[siteDay{site, d}]
	}
	s.writeMu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var p params
	ids := make([]string, len(sites))
	for i, site := range sites {
		ids[i] = p.add(uint32(site))
	}
	in := "site_id IN (" + strings.Join(ids, ", ") + ")"
	dayP := p.add(d)
	lo, hi := p.add(d), p.add(d.Add(day))
	scope := in + " AND ts >= " + lo + " AND ts < " + hi
	for _, q := range []string{
		"DELETE FROM rollups WHERE day = " + dayP + " AND " + in,
		"DELETE FROM rollup_totals WHERE day = " + dayP + " AND " + in,
	} {
		if _, err := tx.ExecContext(ctx, q, p...); err != nil {
			return err
		}
	}
	parts := make([]string, 0, len(rollupDims))
	for _, dim := range rollupDims {
		parts = append(parts, rollupSQL(dim, dayP, scope))
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO rollups "+strings.Join(parts, "\nUNION ALL\n"), p...); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO rollup_totals
SELECT `+dayP+`, site_id, count(DISTINCT visitor_id), count(*) FILTER (WHERE kind = 1), count(*) FILTER (WHERE entry),
       count(*) FILTER (WHERE engaged), coalesce(sum(grew_ms), 0), count(*) FILTER (WHERE kind <> 1)
FROM events WHERE `+scope+` GROUP BY site_id`, p...); err != nil {
		return err
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	for i, site := range sites {
		if s.staleGen[siteDay{site, d}] != gens[i] {

			_ = tx.Rollback()
			for _, site := range sites {
				if _, err := s.db.ExecContext(ctx, "INSERT OR REPLACE INTO rollup_days VALUES ($1, $2, true)", uint32(site), d); err != nil {
					return err
				}
			}
			return nil
		}
	}
	for _, site := range sites {
		if _, err := tx.ExecContext(ctx, "INSERT OR REPLACE INTO rollup_days VALUES ($1, $2, false)", uint32(site), d); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	for _, site := range sites {
		delete(s.staleGen, siteDay{site, d})
	}
	return nil
}

func rollupSQL(d analytics.Dimension, dayP, scope string) string {
	head := "SELECT " + dayP + ", site_id, '" + string(d) + "', "
	switch d {
	case analytics.DimEntryPage:
		return head + "path, count(DISTINCT visitor_id), count(*) FROM events WHERE " + scope + " AND entry GROUP BY site_id, path"
	case analytics.DimExitPage:
		return head + fmt.Sprintf(`v, count(DISTINCT vis), count(*) FROM (
    SELECT site_id, %s AS v, any_value(visitor_id) AS vis FROM events WHERE %s AND kind = %d GROUP BY site_id, session_id
) GROUP BY site_id, v`, exitPage, scope, analytics.KindPageview)
	case dimPageNext:
		return head + fmt.Sprintf(`path, count(*) FILTER (WHERE entry AND nx IS NULL),
       least(round(coalesce(sum(epoch_ms(nx) - epoch_ms(ts)), 0) / %d), 4294967295)::BIGINT
FROM (%s) GROUP BY site_id, path`, pageNextUnit, nextViews(fmt.Sprintf("%s AND kind = %d", scope, analytics.KindPageview)))
	default:
	}
	c := columns[d]
	kind := ""
	if c.kind != 0 {
		kind = fmt.Sprintf(" AND kind = %d", c.kind)
	}
	return head + c.expr + ", count(DISTINCT visitor_id), count(*) FROM events WHERE " + scope + kind + " GROUP BY site_id, " + c.expr
}

func (s *Store) loadRollupState(ctx context.Context) error {
	var last sql.NullTime
	if err := s.db.QueryRowContext(ctx, "SELECT max(day)::TIMESTAMP FROM rollup_days WHERE NOT stale").Scan(&last); err != nil {
		return err
	}
	if last.Valid {
		s.setBuiltThrough(last.Time.UTC().Add(day))
	}
	return nil
}

const pruneStep = 7 * day

// Prune deletes a site's raw events and bot counts before q.Before (Unix
// ms), events a week at a time from the oldest, letting writes in
// between; but never from a day that isn't rolled up yet, so the day's
// totals stay. The space is reused after the next checkpoint.
func (s *Store) Prune(ctx context.Context, q analytics.PruneQuery) (analytics.PruneResult, error) {
	s.gate.RLock()
	defer s.gate.RUnlock()
	before := time.UnixMilli(q.Before).UTC()
	if b := s.builtThrough(); b.Before(before) {
		before = b
	}
	before, err := s.closeDays(ctx, q.Site, before)
	if err != nil {
		return analytics.PruneResult{}, err
	}
	var out analytics.PruneResult
	n, err := s.pruneTable(ctx, "events", q.Site, before)
	out.Deleted = n
	if err != nil {
		return out, err
	}
	// The site's bot counts go with its events (ADR 0116): kept as long,
	// and reclaimed with them when the store is over its size.
	if _, err := s.db.ExecContext(ctx, "DELETE FROM bot_days WHERE site_id = $1 AND day < $2::DATE", uint32(q.Site), time.UnixMilli(q.Before).UTC()); err != nil {
		return out, err
	}
	var errorsBefore time.Time
	if q.ErrorsBefore > 0 {
		errorsBefore = time.UnixMilli(q.ErrorsBefore).UTC()
	}
	out.ErrorsDeleted, err = s.pruneErrors(ctx, q.Site, errorsBefore, time.UnixMilli(q.Before).UTC())
	return out, err
}

// closeDays records that a site's days up to before are about to lose raw
// events, so no later event has them rolled up again. It stops at the
// first day that waits to be, and answers with where that is.
func (s *Store) closeDays(ctx context.Context, site int64, before time.Time) (time.Time, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	var stale sql.NullTime
	if err := s.db.QueryRowContext(ctx, "SELECT min(day)::TIMESTAMP FROM rollup_days WHERE site_id = $1 AND stale", uint32(site)).Scan(&stale); err != nil {
		return before, err
	}
	if stale.Valid && stale.Time.Before(before) {
		before = stale.Time
	}
	_, err := s.db.ExecContext(ctx, "INSERT OR IGNORE INTO pruned_days SELECT site_id, day FROM rollup_days WHERE site_id = $1 AND day::TIMESTAMP < $2", uint32(site), before)
	return before, err
}
