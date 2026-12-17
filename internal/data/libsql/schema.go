package libsql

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

	incoming map[string][]incomingFK
}

type tableMeta struct {
	*apitypes.DataTable

	col map[string]int

	// key is what pages go by: the primary key, else the rowid (under a
	// name no column has), else nothing (views: by offset).
	key []string
	// rowid is the rowid's name when key is the rowid.
	rowid string
}

type incomingFK struct {
	from *tableMeta
	fk   apitypes.DataForeignKey
}

func (cat *catalog) table(name string) (*tableMeta, error) {
	bare, ok := strings.CutPrefix(name, schemaName+".")
	if tm := cat.byName[bare]; ok && tm != nil {
		return tm, nil
	}
	return nil, fmt.Errorf("%w: %s", data.ErrNoTable, name)
}

// declared is a column's declared type; the rowid's is INTEGER.
func (tm *tableMeta) declared(col string) string {
	if col == tm.rowid {
		return "INTEGER"
	}
	return tm.Columns[tm.col[col]].Type
}

// Schema returns the cached introspection (reading it again after
// data.SchemaTTL) with sensitive columns marked.
func (e *Engine) Schema(ctx context.Context, t data.Target, _ data.Call, sensitive []apitypes.DataColumnRef) (apitypes.DataSchema, error) {
	cat, err := e.catalog(ctx, t)
	if err != nil {
		return apitypes.DataSchema{}, err
	}
	return markSensitive(cat, sensitive), nil
}

func (e *Engine) catalog(ctx context.Context, t data.Target) (*catalog, error) {
	e.mu.Lock()
	cat := e.schemas[t.ServiceID]
	e.mu.Unlock()
	if cat != nil && time.Since(cat.readAt) < data.SchemaTTL {
		return cat, nil
	}
	cat, err := e.readCatalog(ctx, t)
	if err != nil {
		return nil, err
	}
	e.mu.Lock()
	if !e.closed {
		e.schemas[t.ServiceID] = cat
	}
	e.mu.Unlock()
	return cat, nil
}

const userTables = `m.type IN ('table', 'view') AND m.name NOT LIKE 'sqlite\_%' ESCAPE '\' AND m.name NOT LIKE '\_litestream\_%' ESCAPE '\' AND m.name NOT LIKE 'libsql\_%' ESCAPE '\'`

var catalogQueries = []string{
	`SELECT m.name, m.type, m.sql FROM sqlite_schema m WHERE ` + userTables + ` ORDER BY m.name`,
	`SELECT m.name, p.name, p.type, p."notnull", p.dflt_value, p.pk, p.hidden FROM sqlite_schema m, pragma_table_xinfo(m.name) p WHERE ` + userTables + ` ORDER BY m.name, p.cid`,
	`SELECT m.name, l.name, l."unique", l.origin, i.name, s.sql FROM sqlite_schema m, pragma_index_list(m.name) l, pragma_index_info(l.name) i LEFT JOIN sqlite_schema s ON s.type = 'index' AND s.name = l.name WHERE m.type = 'table' AND ` + userTables + ` ORDER BY m.name, l.name, i.seqno`,
	`SELECT m.name, f.id, f."table", f."from", f."to" FROM sqlite_schema m, pragma_foreign_key_list(m.name) f WHERE m.type = 'table' AND ` + userTables + ` ORDER BY m.name, f.id, f.seq`,
}

func (e *Engine) readCatalog(ctx context.Context, t data.Target) (*catalog, error) {
	out, err := e.run(ctx, t, data.RoleReader, catalogQueries...)
	if err != nil {
		return nil, err
	}
	for _, o := range out {
		if err := o.err(); err != nil {
			return nil, fmt.Errorf("read the schema: %w", dbError(err))
		}
	}
	return buildCatalog(out[0].result(), out[1].result(), out[2].result(), out[3].result()), nil
}

func str(v value) string {
	if s := v.text(); s != nil {
		return *s
	}
	return ""
}

func num(v value) int64 {
	n, _ := strconv.ParseInt(str(v), 10, 64)
	return n
}

func buildCatalog(tables, columns, indexes, fks *result) *catalog {
	cat := &catalog{readAt: time.Now(), byName: map[string]*tableMeta{}, incoming: map[string][]incomingFK{}}
	virtual := map[string]bool{}
	for _, r := range tables.Rows {
		if len(r) < 3 {
			continue
		}
		tb := apitypes.DataTable{Schema: schemaName, Name: str(r[0]), Kind: apitypes.TableKindTable, EstimatedRows: -1,
			Columns: []apitypes.DataColumn{}, PrimaryKey: []string{}, ForeignKeys: []apitypes.DataForeignKey{},
			Indexes: []apitypes.DataIndex{}, Constraints: []apitypes.DataConstraint{}}
		if str(r[1]) == "view" {
			tb.Kind = apitypes.TableKindView
		}
		virtual[tb.Name] = strings.HasPrefix(strings.ToUpper(strings.TrimSpace(str(r[2]))), "CREATE VIRTUAL")
		cat.tables = append(cat.tables, tb)
	}
	for i := range cat.tables {
		cat.byName[cat.tables[i].Name] = &tableMeta{DataTable: &cat.tables[i], col: map[string]int{}}
	}
	pk := map[string]map[int]string{}
	for _, r := range columns.Rows {
		tm := cat.byName[str(r[0])]
		if len(r) < 7 || tm == nil {
			continue
		}
		hidden := num(r[6])
		if hidden == 1 {
			continue
		}
		col := apitypes.DataColumn{Name: str(r[1]), Type: str(r[2]), TypeName: strings.ToLower(str(r[2])),
			Nullable: num(r[3]) == 0, Default: str(r[4]), Generated: hidden >= 2}
		if n := num(r[5]); n > 0 {
			if pk[tm.Name] == nil {
				pk[tm.Name] = map[int]string{}
			}
			pk[tm.Name][int(n)] = col.Name
		}
		tm.col[col.Name] = len(tm.Columns)
		tm.Columns = append(tm.Columns, col)
	}
	for _, tm := range cat.byName {
		for i := 1; i <= len(pk[tm.Name]); i++ {
			tm.PrimaryKey = append(tm.PrimaryKey, pk[tm.Name][i])
		}
	}
	var cols []string
	flush := func(tm *tableMeta) {
		if tm == nil || len(tm.Indexes) == 0 || len(cols) == 0 {
			return
		}
		ix := &tm.Indexes[len(tm.Indexes)-1]
		if ix.Definition == "" {
			kind := "UNIQUE"
			if ix.Primary {
				kind = "PRIMARY KEY"
			}
			ix.Definition = kind + " (" + joinIdents(cols) + ")"
		}
		cols = nil
	}
	var at *tableMeta
	for _, r := range indexes.Rows {
		tm := cat.byName[str(r[0])]
		if len(r) < 6 || tm == nil {
			continue
		}
		if name := str(r[1]); tm != at || tm.Indexes[len(tm.Indexes)-1].Name != name {
			flush(at)
			at = tm
			tm.Indexes = append(tm.Indexes, apitypes.DataIndex{Name: name, Unique: num(r[2]) == 1, Primary: str(r[3]) == "pk", Definition: str(r[5])})
		}
		cols = append(cols, str(r[4]))
	}
	flush(at)
	lastFK := map[string]int64{}
	for _, r := range fks.Rows {
		tm := cat.byName[str(r[0])]
		if len(r) < 5 || tm == nil {
			continue
		}
		id := num(r[1])
		if prev, ok := lastFK[tm.Name]; !ok || prev != id {
			tm.ForeignKeys = append(tm.ForeignKeys, apitypes.DataForeignKey{Name: tm.Name + "_fk" + strconv.FormatInt(id, 10), RefSchema: schemaName, RefTable: str(r[2])})
			lastFK[tm.Name] = id
		}
		fk := &tm.ForeignKeys[len(tm.ForeignKeys)-1]
		fk.Columns = append(fk.Columns, str(r[3]))
		fk.RefColumns = append(fk.RefColumns, str(r[4]))
	}
	for i := range cat.tables {
		tm := cat.byName[cat.tables[i].Name]
		switch {
		case len(tm.PrimaryKey) > 0:
			tm.key = tm.PrimaryKey
			tm.Editable = tm.Kind == apitypes.TableKindTable && !virtual[tm.Name]
		case tm.Kind == apitypes.TableKindTable:
			for _, name := range []string{"rowid", "_rowid_", "oid"} {
				if _, taken := tm.col[name]; !taken {
					tm.rowid, tm.key = name, []string{name}
					break
				}
			}
		}
		for j := range tm.ForeignKeys {
			fk := &tm.ForeignKeys[j]
			ref := cat.byName[fk.RefTable]
			if ref == nil {
				continue
			}
			for k, c := range fk.RefColumns {
				if c == "" && k < len(ref.PrimaryKey) {
					fk.RefColumns[k] = ref.PrimaryKey[k]
				}
			}
			cat.incoming[ref.Name] = append(cat.incoming[ref.Name], incomingFK{from: tm, fk: *fk})
		}
	}
	return cat
}

func markSensitive(cat *catalog, sensitive []apitypes.DataColumnRef) apitypes.DataSchema {
	marks := make(map[[2]string]bool, len(sensitive))
	for _, s := range sensitive {
		if s.Schema == schemaName {
			marks[[2]string{s.Table, s.Column}] = true
		}
	}
	tables := make([]apitypes.DataTable, len(cat.tables))
	for i, tb := range cat.tables {
		tables[i] = tb
		if len(marks) == 0 {
			continue
		}
		cols := make([]apitypes.DataColumn, len(tb.Columns))
		for j, col := range tb.Columns {
			col.Sensitive = marks[[2]string{tb.Name, col.Name}]
			cols[j] = col
		}
		tables[i].Columns = cols
	}
	return apitypes.DataSchema{Tables: tables, ReadAt: cat.readAt}
}

func masks(c data.Call, tm *tableMeta) map[string]bool {
	if !c.Masked {
		return nil
	}
	var out map[string]bool
	for _, s := range c.Sensitive {
		if s.Schema == schemaName && s.Table == tm.Name {
			if out == nil {
				out = map[string]bool{}
			}
			out[s.Column] = true
		}
	}
	return out
}
