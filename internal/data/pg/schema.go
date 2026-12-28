package pg

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/data"
	"github.com/NordTempo/tempoDock/internal/sorted"
)

const relationsSQL = `
SELECT coalesce(json_agg(r ORDER BY r.schema, r.name), '[]')::text FROM (
  SELECT n.nspname AS schema, c.relname AS name,
    CASE c.relkind WHEN 'r' THEN 'table' WHEN 'p' THEN 'partitioned_table' WHEN 'v' THEN 'view'
      WHEN 'm' THEN 'materialized_view' ELSE 'foreign_table' END AS kind,
    CASE WHEN c.relkind IN ('r', 'm') THEN c.reltuples::int8 ELSE -1 END AS estimated_rows,
    coalesce(pg_total_relation_size(c.oid), 0) AS size_bytes,
    coalesce((SELECT d.description FROM pg_description d
      WHERE d.objoid = c.oid AND d.classoid = 'pg_class'::regclass AND d.objsubid = 0), '') AS comment,
    (SELECT coalesce(json_agg(json_build_object(
        'name', a.attname,
        'type', format_type(a.atttypid, a.atttypmod),
        'type_name', coalesce(bt.typname, t.typname),
        'nullable', NOT a.attnotnull,
        'default', CASE WHEN a.attgenerated = '' THEN pg_get_expr(ad.adbin, ad.adrelid) END,
        'generated', a.attgenerated <> '' OR a.attidentity = 'a',
        'comment', (SELECT d.description FROM pg_description d
          WHERE d.objoid = c.oid AND d.classoid = 'pg_class'::regclass AND d.objsubid = a.attnum)) ORDER BY a.attnum), '[]')
      FROM pg_attribute a
      JOIN pg_type t ON t.oid = a.atttypid
      LEFT JOIN pg_type bt ON t.typtype = 'd' AND bt.oid = t.typbasetype
      LEFT JOIN pg_attrdef ad ON ad.adrelid = a.attrelid AND ad.adnum = a.attnum
      WHERE a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped) AS columns,
    (SELECT coalesce(json_agg(a.attname ORDER BY k.ord), '[]')
      FROM pg_constraint p
      CROSS JOIN unnest(p.conkey) WITH ORDINALITY k(num, ord)
      JOIN pg_attribute a ON a.attrelid = p.conrelid AND a.attnum = k.num
      WHERE p.conrelid = c.oid AND p.contype = 'p') AS primary_key,
    (SELECT coalesce(json_agg(a.attname), '[]') FROM pg_attribute a
      WHERE a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped AND a.attgenerated <> '') AS computed,
    (SELECT coalesce(json_agg(json_build_object(
        'name', f.conname,
        'columns', (SELECT json_agg(a.attname ORDER BY k.ord) FROM unnest(f.conkey) WITH ORDINALITY k(num, ord)
          JOIN pg_attribute a ON a.attrelid = f.conrelid AND a.attnum = k.num),
        'ref_schema', rn.nspname,
        'ref_table', rc.relname,
        'ref_columns', (SELECT json_agg(a.attname ORDER BY k.ord) FROM unnest(f.confkey) WITH ORDINALITY k(num, ord)
          JOIN pg_attribute a ON a.attrelid = f.confrelid AND a.attnum = k.num)) ORDER BY f.conname), '[]')
      FROM pg_constraint f
      JOIN pg_class rc ON rc.oid = f.confrelid
      JOIN pg_namespace rn ON rn.oid = rc.relnamespace
      WHERE f.conrelid = c.oid AND f.contype = 'f' AND f.conparentid = 0) AS foreign_keys,
    (SELECT coalesce(json_agg(json_build_object(
        'name', ic.relname,
        'unique', i.indisunique,
        'primary', i.indisprimary,
        'definition', pg_get_indexdef(i.indexrelid),
        'cols', CASE WHEN i.indexprs IS NULL AND i.indpred IS NULL THEN
          (SELECT json_agg(a.attname ORDER BY k.ord) FROM unnest(i.indkey) WITH ORDINALITY k(num, ord)
            JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = k.num
            WHERE k.ord <= i.indnkeyatts) END) ORDER BY ic.relname), '[]')
      FROM pg_index i JOIN pg_class ic ON ic.oid = i.indexrelid
      WHERE i.indrelid = c.oid) AS idx,
    (SELECT coalesce(json_agg(json_build_object(
        'name', x.conname,
        'kind', CASE x.contype WHEN 'c' THEN 'check' WHEN 'u' THEN 'unique' ELSE 'exclusion' END,
        'definition', pg_get_constraintdef(x.oid)) ORDER BY x.conname), '[]')
      FROM pg_constraint x
      WHERE x.conrelid = c.oid AND x.contype IN ('c', 'u', 'x')) AS constraints
  FROM pg_class c
  JOIN pg_namespace n ON n.oid = c.relnamespace
  WHERE c.relkind IN ('r', 'p', 'v', 'm', 'f') AND NOT c.relispartition
    AND n.nspname NOT IN ('pg_catalog', 'information_schema')
    AND n.nspname !~ '^pg_(toast|temp_)'`

const catalogSQL = relationsSQL + `) r`

const namedSQL = `
    SELECT nc.oid FROM unnest($1::text[], $2::text[]) w(schema, name)
    JOIN pg_namespace nn ON nn.nspname = w.schema::name
    JOIN pg_class nc ON nc.relname = w.name::name AND nc.relnamespace = nn.oid`

const someTablesSQL = relationsSQL + ` AND c.oid IN (` + namedSQL + `)) r`

const referencingSQL = relationsSQL + ` AND c.oid IN (` + namedSQL + `
    UNION
    SELECT f.conrelid FROM pg_constraint f
    WHERE f.contype = 'f' AND f.conparentid = 0 AND f.confrelid IN (` + namedSQL + `))) r`

type rawTable struct {
	apitypes.DataTable
	Idx []rawIndex `json:"idx"`
	// Computed are the columns made from others; DataColumn.Generated is
	// true for identity columns too.
	Computed []string `json:"computed"`
}

type rawIndex struct {
	apitypes.DataIndex
	Cols []string `json:"cols"`
}

type colRef struct{ schema, table, column string }

type catalog struct {
	readAt time.Time
	tables []apitypes.DataTable

	byName map[string]*tableMeta

	incoming map[string][]incomingFK
}

type scope struct {
	names string

	referencing bool

	whole bool
}

var whole = scope{whole: true}

type tableMeta struct {
	*apitypes.DataTable

	col map[string]int

	key []string

	sysKey []string
}

type incomingFK struct {
	from *tableMeta
	fk   apitypes.DataForeignKey
}

func tableKey(schema, name string) string { return schema + "\x00" + name }

func (cat *catalog) table(name string) (*tableMeta, error) {
	for i := range len(name) {
		if name[i] == '.' {
			if tm, ok := cat.byName[tableKey(name[:i], name[i+1:])]; ok {
				return tm, nil
			}
		}
	}
	return nil, fmt.Errorf("%w: %s", data.ErrNoTable, name)
}

// Schema returns the cached introspection (reading it again after
// SchemaTTL) with sensitive columns marked. A fresh cached one needs no
// connection.
func (e *Engine) Schema(ctx context.Context, t data.Target, c data.Call, sensitive []apitypes.DataColumnRef) (apitypes.DataSchema, error) {
	marks := markSet(sensitive)
	cat, _ := e.cached(t.ServiceID, whole)
	if cat != nil {
		return markSensitive(cat, marks), nil
	}
	err := e.read(ctx, t, data.RoleReader, c, apitypes.DataQueryTimeout, func(cn *conn) error {
		var err error
		cat, err = e.catalog(ctx, t, cn)
		return err
	})
	if err != nil {
		return apitypes.DataSchema{}, err
	}
	return markSensitive(cat, marks), nil
}

func markSensitive(cat *catalog, marks map[colRef]bool) apitypes.DataSchema {
	out := apitypes.DataSchema{ReadAt: cat.readAt, Tables: slices.Clone(cat.tables)}
	if len(marks) == 0 {
		return out
	}
	for i := range out.Tables {
		tb := &out.Tables[i]
		var cols []apitypes.DataColumn
		for j, col := range tb.Columns {
			if marks[colRef{tb.Schema, tb.Name, col.Name}] {
				if cols == nil {
					cols = slices.Clone(tb.Columns)
				}
				cols[j].Sensitive = true
			}
		}
		if cols != nil {
			tb.Columns = cols
		}
	}
	return out
}

func (e *Engine) cached(serviceID int64, s scope) (cat *catalog, forgets int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, k := range []scope{whole, s} {
		if cat := e.schemas[serviceID][k]; cat != nil && time.Since(cat.readAt) < e.schemaTTL {
			return cat, e.forgets
		}
	}
	return nil, e.forgets
}

func (e *Engine) catalog(ctx context.Context, t data.Target, cn *conn) (*catalog, error) {
	cat, forgets := e.cached(t.ServiceID, whole)
	if cat != nil {
		return cat, nil
	}
	cat, err := readCatalog(ctx, cn.Conn, catalogSQL, pgx.QueryExecModeExec)
	if err != nil {
		return nil, err
	}
	if err := e.countUnanalysed(ctx, cn, cat); err != nil {
		return nil, err
	}
	e.keep(t.ServiceID, whole, cat, forgets)
	return cat, nil
}

// maxKept is how many tables the kept scopes of one service hold together,
// at about 3 KB each. A whole catalog is kept whatever its size.
const maxKept = 2000

func (e *Engine) keep(serviceID int64, s scope, cat *catalog, forgets int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed || e.forgets != forgets {
		return
	}
	kept := e.schemas[serviceID]
	maps.DeleteFunc(kept, func(_ scope, old *catalog) bool { return time.Since(old.readAt) >= e.schemaTTL })
	tables := len(cat.tables)
	for _, old := range kept {
		tables += len(old.tables)
	}
	if kept == nil || s == whole || tables > maxKept {
		kept = map[scope]*catalog{}
		e.schemas[serviceID] = kept
	}
	kept[s] = cat
}

// maxTableName is the longest "schema.name": two names of 63 bytes.
const maxTableName = 127

func (e *Engine) tables(ctx context.Context, t data.Target, cn *conn, referencing bool, names ...string) (*catalog, error) {
	names = slices.Compact(slices.Sorted(slices.Values(names)))
	s := scope{names: strings.Join(names, "\x00"), referencing: referencing}
	cat, forgets := e.cached(t.ServiceID, s)
	if cat != nil {
		return cat, nil
	}
	var schemas, tables []string
	for _, name := range names {
		if len(name) > maxTableName {
			return nil, fmt.Errorf("%w: a name of %d bytes", data.ErrNoTable, len(name))
		}
		for i := range len(name) {
			if name[i] == '.' {
				schemas, tables = append(schemas, name[:i]), append(tables, name[i+1:])
			}
		}
	}
	sql := someTablesSQL
	if referencing {
		sql = referencingSQL
	}
	cat, err := readCatalog(ctx, cn.Conn, sql, schemas, tables)
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && strings.HasPrefix(pgErr.Code, "22") {
		return nil, fmt.Errorf("%w: %s", data.ErrNoTable, pgErr.Message)
	}
	if err != nil {
		return nil, err
	}
	if len(names) != 1 {
		return cat, nil
	}
	if _, err := cat.table(names[0]); err == nil {
		e.keep(t.ServiceID, s, cat, forgets)
	}
	return cat, nil
}

func readCatalog(ctx context.Context, pg *pgx.Conn, sql string, args ...any) (*catalog, error) {
	var doc string
	if err := pg.QueryRow(ctx, sql, args...).Scan(&doc); err != nil {
		return nil, fmt.Errorf("read schema: %w", err)
	}
	return parseCatalog([]byte(doc), time.Now())
}

const (
	maxExactCounts    = 4
	exactCountTimeout = 200 * time.Millisecond
)

func (e *Engine) countUnanalysed(ctx context.Context, cn *conn, cat *catalog) error {
	var todo []*apitypes.DataTable
	for i := range cat.tables {
		tb := &cat.tables[i]
		if tb.EstimatedRows < 0 && (tb.Kind == apitypes.TableKindTable || tb.Kind == apitypes.TableKindMatView) {
			todo = append(todo, tb)
		}
	}
	sorted.StableBy(todo, func(a, b *apitypes.DataTable) int { return cmp.Compare(a.SizeBytes, b.SizeBytes) })
	if len(todo) > maxExactCounts {
		todo = todo[:maxExactCounts]
	}
	if len(todo) == 0 {
		return nil
	}
	timeout := "SET LOCAL statement_timeout = " + strconv.FormatInt(max(e.countTimeout.Milliseconds(), 1), 10)
	pipe := cn.Conn.PgConn().StartPipeline(ctx)
	defer func() {
		if ctx.Err() != nil {
			_ = cn.Conn.PgConn().Conn().SetDeadline(time.Now())
		}
		_ = pipe.Close()
	}()
	for _, tb := range todo {
		for _, sql := range []string{"SAVEPOINT dock_count", timeout, "SELECT count(*) FROM " + pgx.Identifier{tb.Schema, tb.Name}.Sanitize()} {
			pipe.SendQueryParams(sql, nil, nil, nil, nil)
		}
		pipe.SendPipelineSync()
		pipe.SendQueryParams("ROLLBACK TO SAVEPOINT dock_count", nil, nil, nil, nil)
		pipe.SendPipelineSync()
	}
	if err := pipe.Flush(); err != nil {
		return err
	}
	for _, tb := range todo {
		count, err := untilSync(pipe)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if n, perr := strconv.ParseInt(count, 10, 64); err == nil && perr == nil {
			tb.ExactRows = &n
		}
		if _, err := untilSync(pipe); err != nil {
			return dbError(err)
		}
	}
	return nil
}

func untilSync(pipe *pgconn.Pipeline) (value string, err error) {
	for {
		res, rerr := pipe.GetResults()
		switch r := res.(type) {
		case *pgconn.PipelineSync:
			return value, err
		case *pgconn.ResultReader:
			out := r.Read()
			if rerr = out.Err; len(out.Rows) > 0 {
				value = string(out.Rows[0][0])
			}
		}
		err = cmp.Or(err, rerr)
		if _, ok := errors.AsType[*pgconn.PgError](rerr); res == nil && !ok {
			return "", err
		}
	}
}

func parseCatalog(doc []byte, readAt time.Time) (*catalog, error) {
	var raw []rawTable
	if err := json.Unmarshal(doc, &raw); err != nil {
		return nil, fmt.Errorf("read schema: %w", err)
	}
	cat := &catalog{
		readAt:   readAt,
		tables:   make([]apitypes.DataTable, len(raw)),
		byName:   make(map[string]*tableMeta, len(raw)),
		incoming: map[string][]incomingFK{},
	}
	metas := make([]*tableMeta, len(raw))
	for i, r := range raw {
		tb := r.DataTable
		tb.Columns = nonNil(tb.Columns)
		tb.PrimaryKey = nonNil(tb.PrimaryKey)
		tb.ForeignKeys = nonNil(tb.ForeignKeys)
		tb.Constraints = nonNil(tb.Constraints)
		tb.Indexes = make([]apitypes.DataIndex, len(r.Idx))
		for j, ix := range r.Idx {
			tb.Indexes[j] = ix.DataIndex
		}
		tb.Editable = (tb.Kind == apitypes.TableKindTable || tb.Kind == apitypes.TableKindPartitioned) && len(tb.PrimaryKey) > 0
		cat.tables[i] = tb

		tm := &tableMeta{DataTable: &cat.tables[i], col: make(map[string]int, len(tb.Columns))}
		for j := range tb.Columns {
			col := &tb.Columns[j]
			tm.col[col.Name] = j
			col.Identity = col.Generated && !slices.Contains(r.Computed, col.Name)
		}
		tm.key = pageKey(tm, r.Idx)
		if len(tm.key) == 0 {
			switch tb.Kind {
			case apitypes.TableKindTable, apitypes.TableKindMatView:
				tm.sysKey = []string{"ctid"}
			case apitypes.TableKindPartitioned:
				tm.sysKey = []string{"tableoid", "ctid"}
			default:
			}
		}
		metas[i] = tm
		cat.byName[tableKey(tb.Schema, tb.Name)] = tm
	}
	for _, tm := range metas {
		for _, fk := range tm.ForeignKeys {
			k := tableKey(fk.RefSchema, fk.RefTable)
			cat.incoming[k] = append(cat.incoming[k], incomingFK{from: tm, fk: fk})
		}
	}
	return cat, nil
}

func pageKey(tm *tableMeta, idx []rawIndex) []string {
	if len(tm.PrimaryKey) > 0 {
		return tm.PrimaryKey
	}
	var best []string
	for _, ix := range idx {
		if !ix.Unique || len(ix.Cols) == 0 || best != nil && len(ix.Cols) >= len(best) {
			continue
		}
		ok := true
		for _, c := range ix.Cols {
			if j, found := tm.col[c]; !found || tm.Columns[j].Nullable {
				ok = false
				break
			}
		}
		if ok {
			best = ix.Cols
		}
	}
	return best
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func markSet(sensitive []apitypes.DataColumnRef) map[colRef]bool {
	marks := make(map[colRef]bool, len(sensitive))
	for _, s := range sensitive {
		marks[colRef{s.Schema, s.Table, s.Column}] = true
	}
	return marks
}

// hiddenColumns is what the masked reader gets no grant for: the marked
// columns and, in their tables, the computed ones, as masks has them.
func hiddenColumns(cat *catalog, marks map[colRef]bool) map[colRef]bool {
	hidden := maps.Clone(marks)
	for m := range marks {
		if tm := cat.byName[tableKey(m.schema, m.table)]; tm != nil {
			for _, col := range tm.Columns {
				if col.Computed() {
					hidden[colRef{m.schema, m.table, col.Name}] = true
				}
			}
		}
	}
	return hidden
}

// masks is the columns a call sees masked in tm: its sensitive ones and,
// when there are any, every computed column, which may be made from them.
func masks(c data.Call, tm *tableMeta) map[string]bool {
	if !c.Masked {
		return nil
	}
	var out map[string]bool
	for _, s := range c.Sensitive {
		if s.Schema == tm.Schema && s.Table == tm.Name {
			if out == nil {
				out = map[string]bool{}
			}
			out[s.Column] = true
		}
	}
	if out != nil {
		for _, col := range tm.Columns {
			if col.Computed() {
				out[col.Name] = true
			}
		}
	}
	return out
}

func noEquality(typeName string) bool {
	switch strings.TrimPrefix(typeName, "_") {
	case "json", "xml", "point", "line", "lseg", "box", "path", "polygon", "circle":
		return true
	}
	return false
}
