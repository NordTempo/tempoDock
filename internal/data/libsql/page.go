package libsql

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"slices"
	"strconv"
	"strings"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/data"
)

const (
	maxReferenceFKs = 50
	maxOffset       = 10_000
)

type orderCol struct {
	name     string
	nullable bool
	at       int
}

type pagePlan struct {
	sql      string
	countSQL string
	columns  []apitypes.DataResultColumn
	// src is, per output column, the selected column it shows; -1 masks.
	src   []int
	order []orderCol
	limit int
	full  bool
	// offset is the page's offset when it goes by offset, else -1.
	offset int64
	check  string
}

type cursor struct {
	C string   `json:"c"`
	K []*typed `json:"k,omitempty"`
	O int64    `json:"o,omitempty"`
}

var errBadCursor = fmt.Errorf("%w: the cursor doesn't belong to this table, order and filter; start from the first page", data.ErrInvalid)

// Page reads one page with the reader's token: keyset on the primary key
// or the rowid, else (views) by offset up to maxOffset. Masked calls see
// their sensitive columns as masked cells and can't filter or sort by
// them.
func (e *Engine) Page(ctx context.Context, t data.Target, c data.Call, req apitypes.DataPageRequest) (apitypes.DataPage, error) {
	cat, err := e.catalog(ctx, t)
	if err != nil {
		return apitypes.DataPage{}, err
	}
	tm, err := cat.table(req.Table)
	if err != nil {
		return apitypes.DataPage{}, err
	}
	masked := masks(c, tm)
	if err := checkMaskedUse(req, masked); err != nil {
		return apitypes.DataPage{}, err
	}
	if c.Masked && len(c.Sensitive) > 0 && tm.Kind == apitypes.TableKindView {
		return apitypes.DataPage{}, fmt.Errorf("%w: %s is a view, and views can read sensitive columns, which your access shows masked; read its tables instead", data.ErrInvalid, tm.Name)
	}
	plan, err := planPage(tm, req, masked)
	if err != nil {
		return apitypes.DataPage{}, err
	}
	sqls := []string{plan.sql}
	if req.Count {
		sqls = append(sqls, plan.countSQL)
	}
	out, err := e.run(ctx, t, data.RoleReader, sqls...)
	if err != nil {
		return apitypes.DataPage{}, err
	}
	if err := out[0].err(); err != nil {
		return apitypes.DataPage{}, dbError(err)
	}
	page := pageOf(plan, out[0].result())
	page.EstimatedRows = tm.EstimatedRows
	if req.Count && out[1].err() == nil {
		if r := out[1].result(); len(r.Rows) == 1 && len(r.Rows[0]) == 1 {
			n := num(r.Rows[0][0])
			page.ExactRows = &n
		}
	}
	return page, nil
}

func checkMaskedUse(req apitypes.DataPageRequest, masked map[string]bool) error {
	if col := strings.TrimPrefix(req.Order, "-"); masked[col] {
		return fmt.Errorf("%w: can't sort by sensitive column %s", data.ErrInvalid, col)
	}
	for _, f := range req.Filters {
		if masked[f.Column] {
			return fmt.Errorf("%w: can't filter by sensitive column %s", data.ErrInvalid, f.Column)
		}
	}
	return nil
}

func planPage(tm *tableMeta, req apitypes.DataPageRequest, masked map[string]bool) (*pagePlan, error) {
	limit := req.Limit
	if limit == 0 {
		limit = apitypes.DataPageLimit
	}
	if limit < 0 || limit > apitypes.DataPageMaxLimit {
		return nil, fmt.Errorf("%w: limit must be 1 to %d", data.ErrInvalid, apitypes.DataPageMaxLimit)
	}
	if req.Full && limit != 1 {
		return nil, fmt.Errorf("%w: full values need limit 1", data.ErrInvalid)
	}
	plan := &pagePlan{limit: limit, full: req.Full, offset: -1}
	selects := make([]string, 0, len(tm.Columns)+2)
	plan.columns = make([]apitypes.DataResultColumn, len(tm.Columns))
	plan.src = make([]int, len(tm.Columns))
	at := map[string]int{}
	for i, col := range tm.Columns {
		plan.columns[i] = apitypes.DataResultColumn{Name: col.Name, TypeName: col.TypeName}
		if masked[col.Name] {
			plan.src[i] = -1
			continue
		}
		at[col.Name] = len(selects)
		plan.src[i] = len(selects)
		selects = append(selects, quoteIdent(col.Name))
	}

	sort, desc := strings.CutPrefix(req.Order, "-")
	var names []string
	if sort != "" {
		if _, ok := tm.col[sort]; !ok {
			return nil, fmt.Errorf("%w: no column %s to sort by", data.ErrInvalid, sort)
		}
		names = append(names, sort)
	}
	for _, k := range tm.key {
		if k != sort {
			names = append(names, k)
		}
	}
	for _, name := range names {
		oc := orderCol{name: name, nullable: name != tm.rowid && tm.Columns[tm.col[name]].Nullable}
		if j, ok := at[name]; ok {
			oc.at = j
		} else {
			oc.at = len(selects)
			at[name] = oc.at
			selects = append(selects, quoteIdent(name))
		}
		plan.order = append(plan.order, oc)
	}

	where, err := compileFilters(tm, req.Filters)
	if err != nil {
		return nil, err
	}
	plan.check = requestCheck(tm, req)
	table := quoteTable(tm.Name)
	plan.countSQL = "SELECT COUNT(*) FROM " + table + whereClause(where)

	keyset := len(tm.key) > 0
	if !keyset {
		plan.offset = 0
	}
	if req.After != "" {
		cur, err := decodeCursor(req.After, plan.check)
		if err != nil {
			return nil, err
		}
		if keyset {
			pred, err := keysetPredicate(plan.order, cur.K, desc)
			if err != nil {
				return nil, err
			}
			where = append(where, pred)
		} else {
			if cur.O < 0 || cur.O > maxOffset || len(cur.K) > 0 {
				return nil, errBadCursor
			}
			plan.offset = cur.O
		}
	}

	var b strings.Builder
	b.WriteString("SELECT ")
	if len(selects) == 0 {
		b.WriteString("NULL")
	}
	b.WriteString(strings.Join(selects, ", "))
	b.WriteString(" FROM ")
	b.WriteString(table)
	b.WriteString(whereClause(where))
	if len(plan.order) > 0 {
		b.WriteString(" ORDER BY ")
		for i, oc := range plan.order {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(quoteIdent(oc.name))
			if desc {
				b.WriteString(" DESC")
			}
		}
	}
	b.WriteString(" LIMIT ")
	b.WriteString(strconv.Itoa(limit + 1))
	if plan.offset > 0 {
		b.WriteString(" OFFSET ")
		b.WriteString(strconv.FormatInt(plan.offset, 10))
	}
	plan.sql = b.String()
	return plan, nil
}

func whereClause(conds []string) string {
	if len(conds) == 0 {
		return ""
	}
	return " WHERE " + strings.Join(conds, " AND ")
}

var compareOps = map[apitypes.DataFilterOp]string{
	apitypes.FilterEq: " = ", apitypes.FilterNe: " <> ", apitypes.FilterLt: " < ",
	apitypes.FilterLte: " <= ", apitypes.FilterGt: " > ", apitypes.FilterGte: " >= ",
}

func compileFilters(tm *tableMeta, filters []apitypes.DataFilter) ([]string, error) {
	out := make([]string, 0, len(filters))
	for _, f := range filters {
		j, ok := tm.col[f.Column]
		if !ok {
			return nil, fmt.Errorf("%w: no column %s to filter by", data.ErrInvalid, f.Column)
		}
		col := tm.Columns[j]
		expr := quoteIdent(col.Name)
		lit := func(v string) (string, error) { return literal(col.Type, v) }
		if f.Op != apitypes.FilterIn && len(f.Values) > 0 {
			return nil, fmt.Errorf("%w: only in takes values", data.ErrInvalid)
		}
		var cond string
		switch f.Op {
		case apitypes.FilterEq, apitypes.FilterNe, apitypes.FilterLt, apitypes.FilterLte, apitypes.FilterGt, apitypes.FilterGte:
			v, err := lit(f.Value)
			if err != nil {
				return nil, err
			}
			cond = expr + compareOps[f.Op] + v
		case apitypes.FilterLike, apitypes.FilterILike:
			p, err := quoteString(f.Value)
			if err != nil {
				return nil, err
			}
			// LIKE ignores ASCII case; GLOB, with LIKE's wildcards, keeps it.
			if f.Op == apitypes.FilterLike {
				cond = "CAST(" + expr + " AS TEXT) GLOB " + globOf(f.Value)
			} else {
				cond = "CAST(" + expr + " AS TEXT) LIKE " + p
			}
		case apitypes.FilterIn:
			if len(f.Values) == 0 || len(f.Values) > apitypes.DataPageMaxLimit || f.Value != "" {
				return nil, fmt.Errorf("%w: in takes 1 to %d values", data.ErrInvalid, apitypes.DataPageMaxLimit)
			}
			vals := make([]string, len(f.Values))
			for i, v := range f.Values {
				var err error
				if vals[i], err = lit(v); err != nil {
					return nil, err
				}
			}
			cond = expr + " IN (" + strings.Join(vals, ", ") + ")"
		case apitypes.FilterIsNull, apitypes.FilterNotNull:
			if f.Value != "" || len(f.Values) > 0 {
				return nil, fmt.Errorf("%w: %s takes no value", data.ErrInvalid, f.Op)
			}
			cond = expr + " IS NULL"
			if f.Op == apitypes.FilterNotNull {
				cond = expr + " IS NOT NULL"
			}
		default:
			return nil, fmt.Errorf("%w: unknown filter operator %q", data.ErrInvalid, f.Op)
		}
		out = append(out, cond)
	}
	return out, nil
}

// globOf turns a LIKE pattern (% and _, backslash escapes) into a GLOB
// literal, which is case sensitive.
func globOf(like string) string {
	var b strings.Builder
	b.WriteByte('\'')
	for i := 0; i < len(like); i++ {
		switch c := like[i]; c {
		case '%':
			b.WriteByte('*')
		case '_':
			b.WriteByte('?')
		case '\\':
			if i+1 < len(like) {
				i++
				writeGlobLiteral(&b, like[i])
			}
		default:
			writeGlobLiteral(&b, c)
		}
	}
	b.WriteByte('\'')
	return b.String()
}

func writeGlobLiteral(b *strings.Builder, c byte) {
	switch c {
	case '*', '?', '[':
		b.WriteByte('[')
		b.WriteByte(c)
		b.WriteByte(']')
	case '\'':
		b.WriteString("''")
	case 0:
	default:
		b.WriteByte(c)
	}
}

func keysetPredicate(cols []orderCol, vals []*typed, desc bool) (string, error) {
	if len(vals) != len(cols) || len(cols) == 0 {
		return "", errBadCursor
	}
	for _, v := range vals[1:] {
		if v == nil {
			return "", errBadCursor
		}
	}
	op := " > "
	if desc {
		op = " < "
	}
	row := func(cs []orderCol, vs []*typed) (string, error) {
		exprs := make([]string, len(cs))
		lits := make([]string, len(cs))
		for i := range cs {
			exprs[i] = quoteIdent(cs[i].name)
			l, err := vs[i].literal()
			if err != nil {
				return "", errBadCursor
			}
			lits[i] = l
		}
		return "(" + strings.Join(exprs, ", ") + ")" + op + "(" + strings.Join(lits, ", ") + ")", nil
	}
	first := cols[0]
	firstExpr := quoteIdent(first.name)
	switch {
	case vals[0] != nil && (!first.nullable || !desc):
		r, err := row(cols, vals)
		return "(" + r + ")", err
	case vals[0] != nil:
		r, err := row(cols, vals)
		return "(" + r + " OR " + firstExpr + " IS NULL)", err
	case !first.nullable || len(cols) == 1:
		return "", errBadCursor
	case desc:
		r, err := row(cols[1:], vals[1:])
		return "(" + firstExpr + " IS NULL AND " + r + ")", err
	default:
		r, err := row(cols[1:], vals[1:])
		return "((" + firstExpr + " IS NULL AND " + r + ") OR " + firstExpr + " IS NOT NULL)", err
	}
}

func requestCheck(tm *tableMeta, req apitypes.DataPageRequest) string {
	h := fnv.New64a()
	h.Write([]byte(tm.Name))
	h.Write([]byte{0})
	h.Write([]byte(req.Order))
	h.Write([]byte{0})
	f, _ := json.Marshal(req.Filters)
	h.Write(f)
	return hex.EncodeToString(h.Sum(nil))
}

func encodeCursor(c cursor) string {
	b, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeCursor(s, check string) (cursor, error) {
	var c cursor
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil || json.Unmarshal(b, &c) != nil || c.C != check {
		return c, errBadCursor
	}
	return c, nil
}

func pageOf(plan *pagePlan, r *result) apitypes.DataPage {
	page := apitypes.DataPage{Columns: plan.columns, Rows: make([]apitypes.DataRow, 0, min(len(r.Rows), plan.limit))}
	var buf []byte
	for i, row := range r.Rows {
		if i == plan.limit {
			break
		}
		start := len(buf)
		buf = append(buf, '[')
		for j, src := range plan.src {
			if j > 0 {
				buf = append(buf, ',')
			}
			switch {
			case src < 0:
				buf = append(buf, data.MaskedCell...)
			case src < len(row):
				buf = appendCell(buf, row[src], plan.full)
			default:
				buf = append(buf, "null"...)
			}
		}
		buf = append(buf, ']')
		page.Rows = append(page.Rows, buf[start:len(buf):len(buf)])
	}
	if len(r.Rows) <= plan.limit {
		return page
	}
	if plan.offset >= 0 {
		if plan.offset+int64(plan.limit) <= maxOffset {
			page.Next = encodeCursor(cursor{C: plan.check, O: plan.offset + int64(plan.limit)})
		}
		return page
	}
	lastRow := r.Rows[plan.limit-1]
	last := make([]*typed, len(plan.order))
	for i, oc := range plan.order {
		if oc.at < len(lastRow) {
			last[i] = typedOf(lastRow[oc.at])
		}
	}
	page.Next = encodeCursor(cursor{C: plan.check, K: last})
	return page
}

// References reads, per foreign key referencing the row (at most
// maxReferenceFKs), the first rows that reference it. Masked calls can't
// name the row by a sensitive key, and foreign keys over a sensitive
// column are left out.
func (e *Engine) References(ctx context.Context, t data.Target, c data.Call, req apitypes.DataReferencesRequest) ([]apitypes.DataReferences, error) {
	limit := req.Limit
	if limit == 0 {
		limit = apitypes.DataReferencesLimit
	}
	if limit < 0 || limit > apitypes.DataReferencesMaxLimit {
		return nil, fmt.Errorf("%w: limit must be 1 to %d", data.ErrInvalid, apitypes.DataReferencesMaxLimit)
	}
	cat, err := e.catalog(ctx, t)
	if err != nil {
		return nil, err
	}
	tm, err := cat.table(req.Table)
	if err != nil {
		return nil, err
	}
	if err := checkKey(tm, req.Key); err != nil {
		return nil, err
	}
	if tm.untypedKey() && len(cat.incoming[tm.Name]) > 0 {
		return nil, fmt.Errorf("%w: %s's key has BLOB affinity, so a key value can name two rows; references aren't listed for it", data.ErrInvalid, tm.Name)
	}
	masked := masks(c, tm)
	for _, k := range tm.PrimaryKey {
		if masked[k] {
			return nil, fmt.Errorf("%w: can't look up references by sensitive column %s", data.ErrInvalid, k)
		}
	}
	var fks []incomingFK
	for _, in := range cat.incoming[tm.Name] {
		if len(fks) == maxReferenceFKs {
			break
		}
		if !usesMasked(in, masked, masks(c, in.from)) {
			fks = append(fks, in)
		}
	}
	values, err := e.referencedValues(ctx, t, tm, req.Key, fks)
	if err != nil {
		return nil, err
	}
	type planned struct {
		in      incomingFK
		filters []apitypes.DataFilter
		plan    *pagePlan
	}
	var plans []planned
	var sqls []string
fk:
	for _, in := range fks {
		filters := make([]apitypes.DataFilter, len(in.fk.Columns))
		for i, col := range in.fk.Columns {
			v := values[in.fk.RefColumns[i]]
			if v == nil {
				continue fk
			}
			filters[i] = apitypes.DataFilter{Column: col, Op: apitypes.FilterEq, Value: *v}
		}
		preq := apitypes.DataPageRequest{Table: schemaName + "." + in.from.Name, Filters: filters, Limit: limit}
		plan, err := planPage(in.from, preq, masks(c, in.from))
		if err != nil {
			return nil, err
		}
		plans = append(plans, planned{in, filters, plan})
		sqls = append(sqls, plan.sql)
	}
	out := make([]apitypes.DataReferences, 0, len(plans))
	if len(plans) == 0 {
		return out, nil
	}
	res, err := e.run(ctx, t, data.RoleReader, sqls...)
	if err != nil {
		return nil, err
	}
	for i, p := range plans {
		if err := res[i].err(); err != nil {
			return nil, dbError(err)
		}
		page := pageOf(p.plan, res[i].result())
		page.EstimatedRows = p.in.from.EstimatedRows
		out = append(out, apitypes.DataReferences{
			Constraint: p.in.fk.Name, Schema: schemaName, Table: p.in.from.Name,
			Columns: p.in.fk.Columns, Filters: p.filters, Page: page,
		})
	}
	return out, nil
}

func usesMasked(in incomingFK, refMasked, fromMasked map[string]bool) bool {
	for _, col := range in.fk.RefColumns {
		if refMasked[col] {
			return true
		}
	}
	for _, col := range append(slices.Clone(in.fk.Columns), in.from.key...) {
		if fromMasked[col] {
			return true
		}
	}
	return false
}

func checkKey(tm *tableMeta, key map[string]string) error {
	if len(tm.PrimaryKey) == 0 {
		return fmt.Errorf("%w: %s has no primary key", data.ErrInvalid, tm.Name)
	}
	if len(key) != len(tm.PrimaryKey) {
		return fmt.Errorf("%w: the key must be the primary key (%s)", data.ErrInvalid, strings.Join(tm.PrimaryKey, ", "))
	}
	for _, k := range tm.PrimaryKey {
		if _, ok := key[k]; !ok {
			return fmt.Errorf("%w: the key must be the primary key (%s)", data.ErrInvalid, strings.Join(tm.PrimaryKey, ", "))
		}
	}
	return nil
}

func keyCondition(tm *tableMeta, key map[string]string) (string, error) {
	conds := make([]string, len(tm.PrimaryKey))
	for i, k := range tm.PrimaryKey {
		l, err := literal(tm.declared(k), key[k])
		if err != nil {
			return "", err
		}
		conds[i] = quoteIdent(k) + " = " + l
	}
	return strings.Join(conds, " AND "), nil
}

func (e *Engine) referencedValues(ctx context.Context, t data.Target, tm *tableMeta, key map[string]string, fks []incomingFK) (map[string]*string, error) {
	values := make(map[string]*string, len(key))
	for k, v := range key {
		values[k] = &v
	}
	var need []string
	for _, in := range fks {
		for _, rc := range in.fk.RefColumns {
			if _, ok := values[rc]; !ok && !slices.Contains(need, rc) {
				need = append(need, rc)
			}
		}
	}
	if len(need) == 0 {
		return values, nil
	}
	cond, err := keyCondition(tm, key)
	if err != nil {
		return nil, err
	}
	out, err := e.run(ctx, t, data.RoleReader, "SELECT "+joinIdents(need)+" FROM "+quoteTable(tm.Name)+" WHERE "+cond)
	if err != nil {
		return nil, err
	}
	if err := out[0].err(); err != nil {
		return nil, dbError(err)
	}
	r := out[0].result()
	if len(r.Rows) == 0 {
		return nil, fmt.Errorf("%w: no row with that key", data.ErrInvalid)
	}
	for i, n := range need {
		if i < len(r.Rows[0]) {
			values[n] = r.Rows[0][i].text()
		}
	}
	return values, nil
}
