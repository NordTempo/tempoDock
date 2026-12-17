package clickhouse

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/data"
)

type catalog struct {
	readAt time.Time
	tables []apitypes.DataTable

	byName map[string]*tableMeta
}

type tableMeta struct {
	*apitypes.DataTable

	col map[string]int
	// sortingKey is the table's ORDER BY expression, which pages append
	// to the requested order; empty when it has none.
	sortingKey string
}

func (cat *catalog) table(name string) (*tableMeta, error) {
	if tm := cat.byName[name]; tm != nil {
		return tm, nil
	}
	return nil, fmt.Errorf("%w: %s", data.ErrNoTable, name)
}

// Schema returns the cached introspection (reading it again after
// data.SchemaTTL) as the reader sees it, with sensitive columns marked.
func (e *Engine) Schema(ctx context.Context, t data.Target, _ data.Call, sensitive []apitypes.DataColumnRef) (apitypes.DataSchema, error) {
	cat, err := e.catalog(ctx, t)
	if err != nil {
		return apitypes.DataSchema{}, err
	}
	return markSensitive(cat, sensitive), nil
}

func (e *Engine) catalog(ctx context.Context, t data.Target) (*catalog, error) {
	e.mu.Lock()
	cat, gen := e.schemas[t.ServiceID], e.forgets[t.ServiceID]
	e.mu.Unlock()
	if cat != nil && time.Since(cat.readAt) < data.SchemaTTL {
		return cat, nil
	}
	cred, err := credentials(t, data.RoleReader)
	if err != nil {
		return nil, err
	}
	cat, err = e.readCatalog(ctx, t, cred)
	if err != nil {
		return nil, err
	}
	e.mu.Lock()
	if !e.closed && e.forgets[t.ServiceID] == gen {
		e.schemas[t.ServiceID] = cat
	}
	e.mu.Unlock()
	return cat, nil
}

const notSystem = ` NOT IN ('system', 'information_schema', 'INFORMATION_SCHEMA')`

var (
	tablesSQL  = `SELECT database, name, engine, total_rows, total_bytes, sorting_key, primary_key, comment FROM system.tables WHERE database` + notSystem + ` AND NOT is_temporary AND NOT startsWith(name, '.inner') ORDER BY database, name`
	columnsSQL = `SELECT database, table, name, type, default_kind, default_expression, comment FROM system.columns WHERE database` + notSystem + ` ORDER BY database, table, position`
	indexesSQL = `SELECT database, table, name, type_full, expr, granularity FROM system.data_skipping_indices WHERE database` + notSystem + ` ORDER BY database, table, name`
)

// readCatalog reads every user database's tables as cred sees them: the
// owner for grants, the reader for the panel.
func (e *Engine) readCatalog(ctx context.Context, t data.Target, cred data.Credentials) (*catalog, error) {
	var out [3][][]string
	for i, sql := range []string{tablesSQL, columnsSQL, indexesSQL} {
		rows, err := e.all(ctx, t, cred, sql)
		if err != nil {
			return nil, fmt.Errorf("read the schema: %w", loginError(ctx, err, data.ErrNotSetUp))
		}
		out[i] = rows
	}
	return buildCatalog(out[0], out[1], out[2]), nil
}

func buildCatalog(tables, columns, indexes [][]string) *catalog {
	cat := &catalog{readAt: time.Now(), byName: map[string]*tableMeta{}}
	sorting := map[string]string{}
	for _, r := range tables {
		if len(r) < 8 {
			continue
		}
		tb := apitypes.DataTable{Schema: r[0], Name: r[1], Kind: kindOf(r[2]), EstimatedRows: -1, Comment: r[7],
			Columns: []apitypes.DataColumn{}, PrimaryKey: []string{}, ForeignKeys: []apitypes.DataForeignKey{},
			Indexes: []apitypes.DataIndex{}, Constraints: []apitypes.DataConstraint{}}
		if n, err := strconv.ParseInt(r[3], 10, 64); err == nil {
			tb.EstimatedRows = n
		}
		tb.SizeBytes, _ = strconv.ParseInt(r[4], 10, 64)
		if r[6] != "" {
			tb.Indexes = append(tb.Indexes, apitypes.DataIndex{Name: "primary key", Primary: true, Definition: "PRIMARY KEY (" + r[6] + ")"})
		}
		if r[5] != "" && r[5] != r[6] {
			tb.Indexes = append(tb.Indexes, apitypes.DataIndex{Name: "sorting key", Definition: "ORDER BY (" + r[5] + ")"})
		}
		sorting[r[0]+"."+r[1]] = r[5]
		cat.tables = append(cat.tables, tb)
	}
	for i := range cat.tables {
		tb := &cat.tables[i]
		cat.byName[tb.Schema+"."+tb.Name] = &tableMeta{DataTable: tb, col: map[string]int{}, sortingKey: sorting[tb.Schema+"."+tb.Name]}
	}
	for _, r := range columns {
		tm := cat.byName[r[0]+"."+r[1]]
		if len(r) < 7 || tm == nil {
			continue
		}
		col := apitypes.DataColumn{Name: r[2], Type: r[3], TypeName: baseType(r[3]), Nullable: strings.Contains(r[3], "Nullable("),
			Generated: r[4] == "MATERIALIZED" || r[4] == "ALIAS", Comment: r[6]}
		if r[4] != "" {
			col.Default = r[4] + " " + r[5]
		}
		tm.col[col.Name] = len(tm.Columns)
		tm.Columns = append(tm.Columns, col)
	}
	for _, r := range indexes {
		tm := cat.byName[r[0]+"."+r[1]]
		if len(r) < 6 || tm == nil {
			continue
		}
		tm.Indexes = append(tm.Indexes, apitypes.DataIndex{Name: r[2], Definition: "INDEX " + quoteIdent(r[2]) + " " + r[4] + " TYPE " + r[3] + " GRANULARITY " + r[5]})
	}
	return cat
}

func kindOf(engine string) apitypes.DataTableKind {
	switch engine {
	case "View", "LiveView", "WindowView":
		return apitypes.TableKindView
	case "MaterializedView":
		return apitypes.TableKindMatView
	}
	return apitypes.TableKindTable
}

// baseType is a type without its wrappers and parameters:
// "LowCardinality(Nullable(String))" is "String", "DateTime64(3, 'UTC')"
// is "DateTime64".
func baseType(t string) string {
	for {
		inner, ok := strings.CutPrefix(t, "Nullable(")
		if !ok {
			inner, ok = strings.CutPrefix(t, "LowCardinality(")
		}
		if !ok {
			break
		}
		t = strings.TrimSuffix(inner, ")")
	}
	if i := strings.IndexByte(t, '('); i > 0 {
		t = t[:i]
	}
	return t
}

func markSensitive(cat *catalog, sensitive []apitypes.DataColumnRef) apitypes.DataSchema {
	marks := make(map[[3]string]bool, len(sensitive))
	for _, s := range sensitive {
		marks[[3]string{s.Schema, s.Table, s.Column}] = true
	}
	tables := make([]apitypes.DataTable, len(cat.tables))
	for i, tb := range cat.tables {
		tables[i] = tb
		if len(marks) == 0 {
			continue
		}
		cols := make([]apitypes.DataColumn, len(tb.Columns))
		for j, col := range tb.Columns {
			col.Sensitive = marks[[3]string{tb.Schema, tb.Name, col.Name}]
			cols[j] = col
		}
		tables[i].Columns = cols
	}
	return apitypes.DataSchema{Tables: tables, ReadAt: cat.readAt}
}

// masks is the columns a call sees masked in tm: its sensitive ones and,
// when there are any, every MATERIALIZED and ALIAS column, which may be
// computed from them.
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
			if col.Generated {
				out[col.Name] = true
			}
		}
	}
	return out
}
