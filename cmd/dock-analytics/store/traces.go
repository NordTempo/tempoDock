package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	duckdb "github.com/duckdb/duckdb-go/v2"

	"github.com/NordTempo/tempoDock/internal/analytics"
)

// Traces is the trace store: spans in a DuckDB database of their own, run
// as its own dock-analytics process (`dock-analytics traces`) with its own
// memory limit, so traces and analytics never share a container's
// headroom. Bursts of writes grow DuckDB's memory past its memory_limit;
// in one process, a trace backlog on top of analytics' left too little.
//
// Spans go in one table per UTC day of their start, spans_YYYYMMDD, in
// arrival order, so min/max zone maps on start_us skip row groups for any
// time-bounded read. Expiring a day is a DROP TABLE: no delete scan, no
// tombstones, and DuckDB reuses the freed blocks, so the file stays about
// the size of the days kept.
//
// Like events, spans have one writer, the control plane's forwarder, and
// each batch carries its source's position, saved with its rows: a batch
// sent again is skipped. Caps (analytics.TraceLimits) are counted per UTC
// day of arrival in the usage table and in memory. It is safe for
// concurrent use: queries run in parallel, writes one at a time.
type Traces struct {
	db          *sql.DB
	connector   *duckdb.Connector
	memoryLimit string

	gate sync.RWMutex

	mu sync.Mutex

	usageDay time.Time
	usage    map[usageKey]*usageRow
	orgSpans map[int64]int64

	keepFrom time.Time

	writes    int
	unchecked int64
	failed    int

	full map[int64]bool

	daysMu sync.RWMutex
	days   map[time.Time]bool
	mdays  map[time.Time]bool

	rolled map[time.Time]bool

	seriesDay  time.Time
	series     map[int64]*todaySeries
	nextSeries uint32

	rolledTo time.Time

	now func() time.Time
}

const tracesSchema = `
CREATE TABLE IF NOT EXISTS cursors (
    source   VARCHAR PRIMARY KEY,
    position UBIGINT NOT NULL
);
-- What each service wrote and had rejected a day (arrival), for the caps.
CREATE TABLE IF NOT EXISTS usage (
    day        DATE NOT NULL,
    org_id     UINTEGER NOT NULL,
    service_id UINTEGER NOT NULL,
    spans      UBIGINT NOT NULL,
    errors     UBIGINT NOT NULL,
    bytes      UBIGINT NOT NULL,
    rejected   UBIGINT NOT NULL,
    PRIMARY KEY (day, org_id, service_id)
);
`

const dayTableSchema = `
CREATE TABLE IF NOT EXISTS %s (
    start_us    BIGINT NOT NULL,
    dur_us      BIGINT NOT NULL,
    org_id      UINTEGER NOT NULL,
    project_id  UINTEGER NOT NULL,
    env_id      UINTEGER NOT NULL,
    service_id  UINTEGER NOT NULL,
    release_id  UINTEGER NOT NULL,
    -- IDs as BIGINT with their bits as they are: database/sql can't bind
    -- a uint64 with the high bit set.
    trace_hi    BIGINT NOT NULL,
    trace_lo    BIGINT NOT NULL,
    span_id     BIGINT NOT NULL,
    parent_id   BIGINT NOT NULL,
    name        VARCHAR NOT NULL,
    kind        UTINYINT NOT NULL,
    status      UTINYINT NOT NULL,
    entry       BOOLEAN NOT NULL,
    method      VARCHAR NOT NULL,
    route       VARCHAR NOT NULL,
    http_status USMALLINT NOT NULL,
    error_fp    VARCHAR NOT NULL,
    kept        UTINYINT NOT NULL,
    attrs       VARCHAR NOT NULL,
    events      VARCHAR NOT NULL,
    host        VARCHAR DEFAULT '',
    host_path   VARCHAR DEFAULT ''
)`

const spanColumns = `org_id, project_id, env_id, service_id, release_id, trace_hi, trace_lo, span_id, parent_id,
    start_us, dur_us, name, kind, status, entry, method, route, http_status, error_fp, kept, attrs, events`

const maxTraceAge = 30 * 24 * time.Hour

const (
	sizeCheckEvery = 100
	sizeCheckShare = 16
)

type usageKey struct{ org, service int64 }

type usageRow struct{ spans, errors, bytes, rejected int64 }

// OpenTraces opens (creating if needed) the trace store's database at
// path, "" in memory for tests.
func OpenTraces(ctx context.Context, path string, opts Options) (*Traces, error) {
	if path != "" {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, err
		}
	}
	connector, memoryLimit, err := connect(path, opts)
	if err != nil {
		return nil, fmt.Errorf("open the traces database: %w", err)
	}
	s := &Traces{db: sql.OpenDB(connector), connector: connector, memoryLimit: memoryLimit, days: map[time.Time]bool{}, mdays: map[time.Time]bool{}, rolled: map[time.Time]bool{}, now: time.Now}
	if err := s.load(ctx); err != nil {
		_ = s.Close()
		return nil, err
	}
	return s, nil
}

func (s *Traces) load(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, tracesSchema+metricsSchema); err != nil {
		return fmt.Errorf("create the traces tables: %w", err)
	}
	rows, err := s.db.QueryContext(ctx, "SELECT table_name FROM duckdb_tables() WHERE database_name = current_database() AND (starts_with(table_name, 'spans_') OR starts_with(table_name, 'metrics_'))")
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return err
		}
		if rest, ok := strings.CutPrefix(name, "spans_"); ok {
			if d, err := time.Parse("20060102", rest); err == nil {
				s.days[d] = true
			}
		} else if d, err := time.Parse("20060102", strings.TrimPrefix(name, "metrics_")); err == nil {
			s.mdays[d] = true
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for d := range s.days {
		for _, col := range [...]string{"host", "host_path"} {
			if _, err := s.db.ExecContext(ctx, "ALTER TABLE "+dayTable(d)+" ADD COLUMN IF NOT EXISTS "+col+" VARCHAR DEFAULT ''"); err != nil {
				return fmt.Errorf("add %s to the spans of %s: %w", col, d.Format(time.DateOnly), err)
			}
		}
	}
	rolled, err := s.db.QueryContext(ctx, "SELECT day FROM metric_rolled")
	if err != nil {
		return err
	}
	defer func() { _ = rolled.Close() }()
	for rolled.Next() {
		var d time.Time
		if err := rolled.Scan(&d); err != nil {
			return err
		}
		s.rolled[utcDay(d)] = true
	}
	if err := rolled.Err(); err != nil {
		return err
	}
	today := utcDay(s.now())
	if err := s.loadUsage(ctx, today); err != nil {
		return err
	}
	return s.loadSeries(ctx, today)
}

// Close checkpoints and closes the database.
func (s *Traces) Close() error {
	_, _ = s.db.Exec("CHECKPOINT")
	err := s.db.Close()
	return errors.Join(err, s.connector.Close())
}

// Checkpoint writes the write-ahead log into the database file.
func (s *Traces) Checkpoint(ctx context.Context) error {
	s.gate.RLock()
	defer s.gate.RUnlock()
	_, err := s.db.ExecContext(ctx, "CHECKPOINT")
	return err
}

// Trim gives DuckDB's cached memory back, as Store.Trim does.
func (s *Traces) Trim(ctx context.Context) error {
	s.gate.Lock()
	defer s.gate.Unlock()
	return trimDB(ctx, s.db, s.memoryLimit)
}

// TryTrim trims if nothing is running, and reports whether it did.
func (s *Traces) TryTrim(ctx context.Context) (bool, error) {
	if !s.gate.TryLock() {
		return false, nil
	}
	defer s.gate.Unlock()
	return true, trimDB(ctx, s.db, s.memoryLimit)
}

// FileBytes is the database file's size, 0 in memory.
func (s *Traces) FileBytes(ctx context.Context) (int64, error) {
	s.gate.RLock()
	defer s.gate.RUnlock()
	var path string
	if err := s.db.QueryRowContext(ctx, "SELECT coalesce(path, '') FROM duckdb_databases() WHERE database_name = current_database()").Scan(&path); err != nil || path == "" {
		return 0, err
	}
	fi, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	return fi.Size(), nil
}

func (s *Traces) loadUsage(ctx context.Context, day time.Time) error {
	t := s
	t.usageDay, t.usage, t.orgSpans = day, map[usageKey]*usageRow{}, map[int64]int64{}
	rows, err := s.db.QueryContext(ctx, "SELECT org_id, service_id, spans, errors, bytes, rejected FROM usage WHERE day = $1", day)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var k usageKey
		var u usageRow
		if err := rows.Scan(&k.org, &k.service, &u.spans, &u.errors, &u.bytes, &u.rejected); err != nil {
			return err
		}
		t.usage[k] = &u
		t.orgSpans[k.org] += u.spans
	}
	return rows.Err()
}

func utcDay(t time.Time) time.Time {
	y, m, d := t.UTC().Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

func dayTable(day time.Time) string { return "spans_" + day.Format("20060102") }

func spanBytes(sp *analytics.Span) int64 {
	return int64(64 + len(sp.Name) + len(sp.Method) + len(sp.Route) + len(sp.ErrorFP) + len(sp.Host) + len(sp.HostPath) + len(sp.Attrs) + len(sp.Events))
}

// WriteSpans appends spans from source, a spool whose spans up to
// position are then all written, applying lim. A batch whose position
// isn't past the source's cursor was written before and is skipped.
// Spans past a cap, or for a day the store doesn't take, are rejected and
// counted.
func (s *Traces) WriteSpans(ctx context.Context, source string, position uint64, spans []analytics.Span, lim analytics.TraceLimits) (res analytics.SpanWriteResult, err error) {
	s.gate.RLock()
	defer s.gate.RUnlock()
	t := s
	t.mu.Lock()
	defer t.mu.Unlock()

	now := s.now()
	today := utcDay(now)
	if !today.Equal(t.usageDay) {
		if err := s.loadUsage(ctx, today); err != nil {
			return res, err
		}
	}
	keepFrom := later(t.keepFrom, today.Add(-maxTraceAge))
	lastDay := today.Add(24 * time.Hour)

	byDay := map[time.Time][]*analytics.Span{}
	delta := map[usageKey]*usageRow{}
	orgDelta := map[int64]int64{}
	invalid := 0
	for i := range spans {
		sp := &spans[i]
		if sp.Org <= 0 || sp.Service <= 0 {
			invalid++
			continue
		}
		k := usageKey{sp.Org, sp.Service}
		d := delta[k]
		if d == nil {
			d = &usageRow{}
			delta[k] = d
		}
		u := t.usage[k]
		if u == nil {
			u = &usageRow{}
		}
		day := utcDay(time.UnixMicro(sp.Start))
		if sp.Trace.IsZero() || sp.Duration < 0 || day.Before(keepFrom) || day.After(lastDay) || t.full[sp.Org] {
			d.rejected++
			continue
		}

		important := sp.Kept == analytics.KeptError || sp.Kept == analytics.KeptForced || sp.Error()
		switch {
		case important && lim.ErrorDay > 0 && u.errors+d.errors >= lim.ErrorDay,
			!important && lim.ServiceDay > 0 && u.spans+d.spans >= lim.ServiceDay,
			!important && lim.OrgDay > 0 && t.orgSpans[sp.Org]+orgDelta[sp.Org] >= lim.OrgDay:
			d.rejected++
			continue
		}
		d.spans++
		orgDelta[sp.Org]++
		if important {
			d.errors++
		}
		d.bytes += spanBytes(sp)
		byDay[day] = append(byDay[day], sp)
	}

	conn, err := s.db.Conn(ctx)
	if err != nil {
		return res, err
	}
	defer func() { _ = conn.Close() }()
	skip := false
	var newDays []time.Time
	err = conn.Raw(func(dc any) error {
		c := dc.(driver.Conn)
		ex := dc.(driver.ExecerContext)
		qr := dc.(driver.QueryerContext)
		if _, err := ex.ExecContext(ctx, "BEGIN TRANSACTION", nil); err != nil {
			return err
		}
		committed := false
		defer func() {
			if !committed {
				_, _ = ex.ExecContext(context.WithoutCancel(ctx), "ROLLBACK", nil)
			}
		}()
		if source != "" {
			cur, err := tracesCursorOf(ctx, qr, source)
			if err != nil {
				return err
			}
			if position <= cur {
				skip = true
				return nil
			}
		}
		days := slices.SortedFunc(func(yield func(time.Time) bool) {
			for d := range byDay {
				if !yield(d) {
					return
				}
			}
		}, func(a, b time.Time) int { return a.Compare(b) })
		for _, day := range days {
			if !s.hasDay(day) {
				if _, err := ex.ExecContext(ctx, fmt.Sprintf(dayTableSchema, dayTable(day)), nil); err != nil {
					return err
				}
				newDays = append(newDays, day)
			}
			if err := appendSpans(c, dayTable(day), byDay[day]); err != nil {
				return err
			}
		}
		for k, d := range delta {
			u := t.usage[k]
			if u == nil {
				u = &usageRow{}
			}
			if _, err := ex.ExecContext(ctx, "INSERT OR REPLACE INTO usage VALUES ($1, $2, $3, $4, $5, $6, $7)", []driver.NamedValue{
				{Ordinal: 1, Value: today}, {Ordinal: 2, Value: uint32(k.org)}, {Ordinal: 3, Value: uint32(k.service)},
				{Ordinal: 4, Value: uint64(u.spans + d.spans)}, {Ordinal: 5, Value: uint64(u.errors + d.errors)},
				{Ordinal: 6, Value: uint64(u.bytes + d.bytes)}, {Ordinal: 7, Value: uint64(u.rejected + d.rejected)},
			}); err != nil {
				return err
			}
		}
		if source != "" {
			if _, err := ex.ExecContext(ctx, "INSERT OR REPLACE INTO cursors VALUES ($1, $2)",
				[]driver.NamedValue{{Ordinal: 1, Value: source}, {Ordinal: 2, Value: position}}); err != nil {
				return err
			}
		}
		if _, err := ex.ExecContext(ctx, "COMMIT", nil); err != nil {
			return err
		}
		committed = true
		return nil
	})
	if err != nil {
		return analytics.SpanWriteResult{}, fmt.Errorf("write spans: %w", err)
	}
	if skip {
		return res, nil
	}
	res.Rejected = invalid
	for k, d := range delta {
		u := t.usage[k]
		if u == nil {
			u = &usageRow{}
			t.usage[k] = u
		}
		u.spans += d.spans
		u.errors += d.errors
		u.bytes += d.bytes
		t.unchecked += d.bytes
		u.rejected += d.rejected
		res.Written += int(d.spans)
		res.Rejected += int(d.rejected)
	}
	for org, n := range orgDelta {
		t.orgSpans[org] += n
	}
	if len(newDays) > 0 {
		t.daysMu.Lock()
		for _, d := range newDays {
			t.days[d] = true
		}
		t.daysMu.Unlock()
	}
	t.writes++
	if lim.MaxBytes > 0 && (t.writes >= sizeCheckEvery || len(newDays) > 0 || t.unchecked >= lim.MaxBytes/sizeCheckShare) {
		t.writes, t.unchecked = 0, 0
		s.checkSize(ctx, lim.MaxBytes, today)
	}
	return res, nil
}

func tracesCursorOf(ctx context.Context, qr driver.QueryerContext, source string) (uint64, error) {
	rows, err := qr.QueryContext(ctx, "SELECT position FROM cursors WHERE source = $1", []driver.NamedValue{{Ordinal: 1, Value: source}})
	if err != nil {
		return 0, err
	}
	defer func() { _ = rows.Close() }()
	dest := make([]driver.Value, 1)
	if err := rows.Next(dest); errors.Is(err, io.EOF) {
		return 0, nil
	} else if err != nil {
		return 0, err
	}
	v, _ := dest[0].(uint64)
	return v, nil
}

// SpansCursor returns how far source's spans have been written.
func (s *Traces) SpansCursor(ctx context.Context, source string) (uint64, error) {
	s.gate.RLock()
	defer s.gate.RUnlock()
	var pos uint64
	err := s.db.QueryRowContext(ctx, "SELECT position FROM cursors WHERE source = $1", source).Scan(&pos)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return pos, err
}

func appendSpans(c driver.Conn, table string, spans []*analytics.Span) error {
	a, err := duckdb.NewAppenderFromConn(c, "", table)
	if err != nil {
		return err
	}
	for _, sp := range spans {
		hi, lo := sp.Trace.Halves()
		err := a.AppendRow(sp.Start, sp.Duration, uint32(sp.Org), uint32(sp.Project), uint32(sp.Env), uint32(sp.Service), uint32(sp.Release),
			int64(hi), int64(lo), int64(sp.ID), int64(sp.Parent), sp.Name, uint8(sp.Kind), uint8(sp.Status), sp.Entry,
			sp.Method, sp.Route, uint16(min(max(sp.HTTPStatus, 0), 999)), sp.ErrorFP, uint8(sp.Kept), string(sp.Attrs), string(sp.Events), sp.Host, sp.HostPath)
		if err != nil {
			_ = a.Close()
			return err
		}
	}
	return a.Close()
}

func (s *Traces) hasDay(day time.Time) bool {
	s.daysMu.RLock()
	defer s.daysMu.RUnlock()
	return s.days[day]
}

func (s *Traces) daysIn(from, to int64) []time.Time {
	s.daysMu.RLock()
	defer s.daysMu.RUnlock()
	first, last := utcDay(time.UnixMicro(from)), utcDay(time.UnixMicro(to-1))
	var days []time.Time
	for d := range s.days {
		if !d.Before(first) && !d.After(last) {
			days = append(days, d)
		}
	}
	slices.SortFunc(days, func(a, b time.Time) int { return a.Compare(b) })
	return days
}

func (s *Traces) allDays() []time.Time {
	s.daysMu.RLock()
	defer s.daysMu.RUnlock()
	days := make([]time.Time, 0, len(s.days))
	for d := range s.days {
		days = append(days, d)
	}
	slices.SortFunc(days, func(a, b time.Time) int { return a.Compare(b) })
	return days
}

func spansOf(days []time.Time, cols string) string {
	var b strings.Builder
	b.WriteString("(")
	for i, d := range days {
		if i > 0 {
			b.WriteString(" UNION ALL ")
		}
		b.WriteString("SELECT " + cols + " FROM " + dayTable(d))
	}
	b.WriteString(")")
	return b.String()
}

const traceSlack = time.Hour

// Traces lists the entry spans that match q, or with q.Host the calls to
// it, in two queries however many rows. The first finds the page by start
// and duration alone, reading only the columns its filters need: every
// column it selects is carried through the sort (DuckDB's late
// materialization doesn't reach through the UNION ALL of day tables), and
// five columns took twice as long. The
// second reads the page's columns with the same filters within the box of
// starts and durations the page spans, which holds the page and nothing
// else but ties: for the newest a few minutes of starts, which zone maps
// narrow to a row group or two, for the slowest a band of durations,
// which a comparison of one column narrows to the page. At 10M spans over
// a week, looking the page up by its IDs instead took 250 ms.
func (s *Traces) Traces(ctx context.Context, q analytics.TracesQuery) (analytics.TracesResult, error) {
	res := analytics.TracesResult{Traces: []analytics.TraceSummary{}, Host: q.Host}
	limit := q.Limit
	if limit == 0 {
		limit = analytics.DefaultTraces
	}
	order := ""
	switch q.Sort {
	case analytics.SortNewest, "":
		order = "start_us DESC"
	case analytics.SortSlowest:

		order = "dur_us DESC"
	default:
		return res, &QueryError{fmt.Sprintf("unknown order %q; use newest or slowest", q.Sort)}
	}

	where, which, route := "entry", "entry", "route"
	if q.Host != "" {
		where, which, route = fmt.Sprintf("kind = %d", analytics.SpanClient), "kind", "host_path"
	}
	where += " AND org_id = $1 AND service_id IN (" + intList(q.Services) + ") AND start_us >= $2 AND start_us < $3"
	cols := []string{"start_us", "dur_us", which, "org_id", "service_id"}
	args := []any{uint32(q.Org), q.From, q.To}
	add := func(cond, col string, v any) {
		args = append(args, v)
		where += fmt.Sprintf(" AND "+cond, len(args))
		if col != "" {
			cols = append(cols, col)
		}
	}
	switch q.Status {
	case analytics.TraceAny:
	case analytics.TraceError:
		where += " AND (status = 2 OR http_status >= 500)"
		cols = append(cols, "status", "http_status")
	case analytics.Trace5xx:
		where += " AND http_status >= 500"
		cols = append(cols, "http_status")
	default:
		return res, &QueryError{fmt.Sprintf("unknown status %q; use error or 5xx", q.Status)}
	}
	switch {
	case len(q.Services) == 0:
		return res, &QueryError{"a trace list needs at least one service"}
	case q.Org <= 0:
		return res, &QueryError{"a trace list needs its org"}
	case q.To <= q.From:
		return res, &QueryError{"a trace list needs a range that ends after it starts"}
	case limit < 0 || limit > analytics.MaxTraces:
		return res, &QueryError{fmt.Sprintf("a trace list shows at most %d traces", analytics.MaxTraces)}
	}
	if q.Release > 0 {
		add("release_id = $%d", "release_id", uint32(q.Release))
	}
	if q.SinceRelease > 0 {
		add("release_id >= $%d", "release_id", uint32(q.SinceRelease))
	}
	if q.Method != "" {
		add("method = $%d", "method", q.Method)
	}
	if q.Route != "" {
		add(route+" = $%d", route, q.Route)
	}
	switch {
	case q.Host != "":
		add("host = $%d", "host", q.Host)
	case q.Refused:
		return res, &QueryError{"refused calls need the host they went to"}
	}
	if q.Refused {
		where += " AND http_status IN (403, 429)"
		cols = append(cols, "http_status")
	}
	if q.MinDuration > 0 {
		add("dur_us >= $%d", "", q.MinDuration)
	}

	args = append(args, 2*limit+1)
	s.gate.RLock()
	defer s.gate.RUnlock()
	days := s.daysIn(q.From, q.To)
	if len(days) == 0 {
		return res, nil
	}

	rows, err := s.db.QueryContext(ctx, fmt.Sprintf("SELECT start_us, dur_us FROM %s WHERE %s ORDER BY %s LIMIT $%d",
		spansOf(days, columnList(cols)), where, order, len(args)), args...)
	if err != nil {
		return res, err
	}
	var page []pageKey
	for rows.Next() {
		var k pageKey
		if err := rows.Scan(&k.start, &k.dur); err != nil {
			_ = rows.Close()
			return res, err
		}
		page = append(page, k)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return res, err
	}
	if len(page) > 2*limit {
		page, res.More = page[:2*limit], true
	}
	if len(page) == 0 {
		return res, nil
	}

	first, last, shortest, longest := page[0].start, page[0].start, page[0].dur, page[0].dur
	at := make(map[pageKey][]int, len(page))
	for i, k := range page {
		first, last, shortest, longest = min(first, k.start), max(last, k.start), min(shortest, k.dur), max(longest, k.dur)
		at[k] = append(at[k], i)
	}
	args = append(args[:len(args)-1], first, last, shortest, longest)
	n := len(args)
	rows, err = s.db.QueryContext(ctx, fmt.Sprintf(`SELECT start_us, dur_us, trace_hi, trace_lo, span_id, service_id, release_id, name, kind, method, %s, http_status, status, kept, error_fp, parent_id
    FROM %s WHERE %s AND start_us >= $%d AND start_us <= $%d AND dur_us >= $%d AND dur_us <= $%d`,
		route, spansOf(s.daysIn(first, last+1), columnList(append(cols, "trace_hi", "trace_lo", "span_id", "parent_id", "release_id", "name", "kind", "method", route, "http_status", "status", "kept", "error_fp"))), where, n-3, n-2, n-1, n),
		args...)
	if err != nil {
		return res, err
	}
	entries := make([]*analytics.TraceSummary, len(page))
	calls := make([]*analytics.Call, len(page))
	for rows.Next() {
		var k pageKey
		var hi, lo, span, parent int64
		var t analytics.Call
		var kind, st, kept uint8
		var code uint16
		if err := rows.Scan(&k.start, &k.dur, &hi, &lo, &span, &t.Service, &t.Release, &t.Name, &kind, &t.Method, &t.Route, &code, &st, &kept, &t.ErrorFP, &parent); err != nil {
			_ = rows.Close()
			return res, err
		}
		slots := at[k]
		if len(slots) == 0 {
			continue
		}
		i := slots[0]
		at[k] = slots[1:]
		t.Trace, t.Span, t.Start, t.Duration = analytics.TraceIDOf(uint64(hi), uint64(lo)), analytics.SpanID(span), k.start, k.dur
		t.Kind, t.Status, t.Kept, t.HTTPStatus = analytics.SpanKind(kind), analytics.SpanStatus(st), analytics.Kept(kept), int(code)
		t.Parent = analytics.SpanID(parent)
		entries[i], calls[i] = &t.TraceSummary, &t
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return res, err
	}
	if q.Host != "" {
		res.Traces = analytics.Calls(res.Traces, calls)
	} else {
		res.Traces = analytics.OnePerTrace(res.Traces, entries)
	}
	if len(res.Traces) > limit {
		res.Traces, res.More = res.Traces[:limit], true
	}
	return res, nil
}

type pageKey struct{ start, dur int64 }

func columnList(cols []string) string {
	seen := make(map[string]bool, len(cols))
	var b strings.Builder
	for _, c := range cols {
		if seen[c] {
			continue
		}
		if len(seen) > 0 {
			b.WriteString(", ")
		}
		seen[c] = true
		b.WriteString(c)
	}
	return b.String()
}

func intList(ids []int64) string {
	var b strings.Builder
	for i, id := range ids {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(strconv.FormatInt(id, 10))
	}
	return b.String()
}

// Trace reads one trace's spans of q.Org, by start time and span ID, a
// page of q.Limit after q.After.
func (s *Traces) Trace(ctx context.Context, q analytics.TraceQuery) (analytics.TraceDetail, error) {
	res := analytics.TraceDetail{Spans: []analytics.Span{}}
	if q.Org <= 0 || q.Trace.IsZero() {
		return res, &QueryError{"a trace needs its org and ID"}
	}
	s.gate.RLock()
	defer s.gate.RUnlock()
	from, to := int64(0), int64(1<<62)
	days := s.allDays()
	if q.At > 0 {
		slack := traceSlack.Microseconds()
		from, to = q.At-slack, q.At+slack
		days = s.daysIn(from, to)
	}
	if len(days) == 0 {
		return res, nil
	}
	hi, lo := q.Trace.Halves()
	limit := q.Limit
	if limit <= 0 || limit > analytics.MaxTraceSpans {
		limit = analytics.MaxTraceSpans
	}

	afterStart, afterSpan := int64(-1<<62), int64(-1<<63)
	if q.After != nil {
		afterStart, afterSpan = q.After.Start, int64(q.After.Span)
	}
	rows, err := s.db.QueryContext(ctx, "SELECT "+spanColumns+" FROM "+spansOf(days, spanColumns)+
		" WHERE trace_hi = $1 AND trace_lo = $2 AND org_id = $3 AND start_us >= $4 AND start_us < $5"+
		" AND (start_us > $6 OR (start_us = $6 AND span_id > $7)) ORDER BY start_us, span_id LIMIT $8",
		int64(hi), int64(lo), uint32(q.Org), from, to, afterStart, afterSpan, limit+1)
	if err != nil {
		return res, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var sp analytics.Span
		var thi, tlo, id, parent int64
		var kind, st, kept uint8
		var code uint16
		var attrs, events string
		if err := rows.Scan(&sp.Org, &sp.Project, &sp.Env, &sp.Service, &sp.Release, &thi, &tlo, &id, &parent,
			&sp.Start, &sp.Duration, &sp.Name, &kind, &st, &sp.Entry, &sp.Method, &sp.Route, &code, &sp.ErrorFP, &kept, &attrs, &events); err != nil {
			return res, err
		}
		sp.Trace, sp.ID, sp.Parent = analytics.TraceIDOf(uint64(thi), uint64(tlo)), analytics.SpanID(id), analytics.SpanID(parent)
		sp.Kind, sp.Status, sp.Kept, sp.HTTPStatus = analytics.SpanKind(kind), analytics.SpanStatus(st), analytics.Kept(kept), int(code)
		if attrs != "" {
			sp.Attrs = []byte(attrs)
		}
		if events != "" {
			sp.Events = []byte(events)
		}
		res.Spans = append(res.Spans, sp)
	}
	if err := rows.Err(); err != nil {
		return res, err
	}
	if len(res.Spans) > limit {
		res.Spans, res.Truncated = res.Spans[:limit], true
	}
	return res, nil
}

// ErrorTrace finds the newest span of q's fingerprint among its services
// in its range: one scan of the range's day tables on columns the filter
// reads.
func (s *Traces) ErrorTrace(ctx context.Context, q analytics.ErrorTraceQuery) (analytics.ErrorTrace, error) {
	var res analytics.ErrorTrace
	switch {
	case q.Org <= 0 || q.Fingerprint == "" || len(q.Services) == 0:
		return res, &QueryError{"an error's trace needs its org, services and fingerprint"}
	case q.To <= q.From:
		return res, &QueryError{"an error's trace needs a range that ends after it starts"}
	}
	s.gate.RLock()
	defer s.gate.RUnlock()
	days := s.daysIn(q.From, q.To)
	if len(days) == 0 {
		return res, nil
	}
	cols := "start_us, trace_hi, trace_lo, org_id, service_id, error_fp"
	var hi, lo int64
	err := s.db.QueryRowContext(ctx, "SELECT start_us, trace_hi, trace_lo FROM "+spansOf(days, cols)+
		" WHERE error_fp = $1 AND org_id = $2 AND service_id IN ("+intList(q.Services)+") AND start_us >= $3 AND start_us < $4 ORDER BY start_us DESC LIMIT 1",
		q.Fingerprint, uint32(q.Org), q.From, q.To).Scan(&res.Start, &hi, &lo)
	if errors.Is(err, sql.ErrNoRows) {
		return analytics.ErrorTrace{}, nil
	}
	if err != nil {
		return res, err
	}
	res.Trace = analytics.TraceIDOf(uint64(hi), uint64(lo))
	return res, nil
}

// PruneTraces drops the day tables before q.Before's day, and usage rows
// as old, rolling metric points up into hours first; spans and points for
// those days are rejected from then on. Metrics' hours and series go at
// q.HoursBefore.
func (s *Traces) PruneTraces(ctx context.Context, q analytics.TracePrune) (analytics.TracePruneResult, error) {
	res := analytics.TracePruneResult{Days: []string{}}
	before := utcDay(time.UnixMilli(q.Before))
	s.gate.RLock()
	defer s.gate.RUnlock()
	t := s
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, d := range s.allDays() {
		if !d.Before(before) {
			break
		}
		if err := s.dropDay(ctx, d); err != nil {
			return res, err
		}
		res.Days = append(res.Days, d.Format(time.DateOnly))
	}
	if _, err := s.db.ExecContext(ctx, "DELETE FROM usage WHERE day < $1", before); err != nil {
		return res, err
	}
	var hoursBefore time.Time
	if q.HoursBefore > 0 {
		hoursBefore = utcDay(time.UnixMilli(q.HoursBefore))
	}
	mdays, err := s.pruneMetrics(ctx, before, hoursBefore)
	for _, d := range mdays {
		if !slices.Contains(res.Days, d) {
			res.Days = append(res.Days, d)
		}
	}
	if err != nil {
		return res, err
	}
	slices.Sort(res.Days)
	t.keepFrom = later(t.keepFrom, before)
	return res, nil
}

func (s *Traces) dropDay(ctx context.Context, day time.Time) error {
	if _, err := s.db.ExecContext(ctx, "DROP TABLE IF EXISTS "+dayTable(day)); err != nil {
		return fmt.Errorf("drop the spans of %s: %w", day.Format(time.DateOnly), err)
	}
	s.daysMu.Lock()
	delete(s.days, day)
	s.daysMu.Unlock()
	return nil
}

func (s *Traces) checkSize(ctx context.Context, maxBytes int64, today time.Time) {
	err := s.enforceTraceSize(context.WithoutCancel(ctx), maxBytes, today)
	if err == nil {
		s.failed = 0
		return
	}
	if errors.Is(err, errNotMeasured) {
		s.writes = sizeCheckEvery
	}
	logSizeCheck(s.failed, err)
	s.failed++
}

func (s *Traces) enforceTraceSize(ctx context.Context, maxBytes int64, today time.Time) error {
	s.full = nil
	for first := true; ; first = false {
		if _, err := s.db.ExecContext(ctx, "CHECKPOINT"); err != nil {
			if first {
				return fmt.Errorf("%w: %w", errNotMeasured, err)
			}
			return err
		}
		used, err := s.tracesUsed(ctx)
		if err != nil || used <= maxBytes {
			return err
		}
		days := s.allDays()
		orgs, total, err := s.orgUsage(ctx, slices.MinFunc(append(days, today), time.Time.Compare))
		if err != nil {
			return err
		}
		if len(orgs) > 1 && orgs[0].bytes > total/2 {
			if orgs[0].oldest.Before(today) {
				if err := s.dropOrgDay(ctx, orgs[0].org, orgs[0].oldest); err != nil {
					return err
				}
				continue
			}
		} else if days = append(days, s.metricDays()...); len(days) > 0 {
			if oldest := slices.MinFunc(days, time.Time.Compare); oldest.Before(today) {
				if err := s.dropDay(ctx, oldest); err != nil {
					return err
				}
				if err := s.dropMetricDay(ctx, oldest); err != nil {
					return err
				}
				s.keepFrom = later(s.keepFrom, oldest.Add(24*time.Hour))
				continue
			}
		}

		s.full = map[int64]bool{}
		for _, o := range orgs {
			if float64(used)*float64(o.bytes)/float64(total) >= float64(maxBytes)/float64(len(orgs)) {
				s.full[o.org] = true
			}
		}
		return nil
	}
}

type orgUse struct {
	org, bytes int64
	oldest     time.Time
}

func (s *Traces) orgUsage(ctx context.Context, since time.Time) ([]orgUse, int64, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT org_id, sum(bytes)::BIGINT AS held, min(day)::TIMESTAMP
FROM usage WHERE day >= $1 AND bytes > 0 GROUP BY org_id ORDER BY held DESC, org_id`, since)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	var orgs []orgUse
	var total int64
	for rows.Next() {
		var org uint32
		var o orgUse
		if err := rows.Scan(&org, &o.bytes, &o.oldest); err != nil {
			return nil, 0, err
		}
		o.org, o.oldest = int64(org), utcDay(o.oldest)
		orgs = append(orgs, o)
		total += o.bytes
	}
	return orgs, total, rows.Err()
}

func (s *Traces) dropOrgDay(ctx context.Context, org int64, day time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if s.hasDay(day) {
		table, rest := dayTable(day), "rest_"+dayTable(day)
		for _, q := range []string{
			fmt.Sprintf(dayTableSchema, rest),
			fmt.Sprintf("INSERT INTO %s SELECT * FROM %s WHERE org_id <> %d", rest, table, uint32(org)),
			"DROP TABLE " + table,
			fmt.Sprintf("ALTER TABLE %s RENAME TO %s", rest, table),
		} {
			if _, err := tx.ExecContext(ctx, q); err != nil {
				return fmt.Errorf("drop an org's spans of %s: %w", day.Format(time.DateOnly), err)
			}
		}
	}
	if _, err := tx.ExecContext(ctx, "UPDATE usage SET bytes = 0 WHERE day = $1 AND org_id = $2", day, uint32(org)); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Traces) tracesUsed(ctx context.Context) (int64, error) {
	var used int64
	err := s.db.QueryRowContext(ctx, "SELECT used_blocks * block_size FROM pragma_database_size() WHERE database_name = current_database()").Scan(&used)
	return used, err
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}
