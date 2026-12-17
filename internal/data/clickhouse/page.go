package clickhouse

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"strconv"
	"strings"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/data"
)

// maxOffset is how far pages go: ClickHouse tables have no unique key to
// page by, so pages go by offset, which reads every row before it.
const maxOffset = 10_000

type pagePlan struct {
	sql      string
	countSQL string
	columns  []apitypes.DataResultColumn
	// src is, per output column, the selected column it shows; -1 masks.
	src    []int
	limit  int
	full   bool
	offset int64
	check  string
}

type cursor struct {
	C string `json:"c"`
	O int64  `json:"o"`
}

var errBadCursor = fmt.Errorf("%w: the cursor doesn't belong to this table, order and filter; start from the first page", data.ErrInvalid)

// Page reads one page as the reader, by offset (up to maxOffset) in the
// requested order, then the table's sorting key, then every column the
// page shows that can be sorted, so pages don't overlap where the order
// ties. Masked calls see their sensitive columns as masked cells, can't
// filter or sort by them, get no sorting key that may hold one, and can't
// read views or materialized views.
func (e *Engine) Page(ctx context.Context, t data.Target, c data.Call, req apitypes.DataPageRequest) (apitypes.DataPage, error) {
	if req.Where != "" {
		return apitypes.DataPage{}, fmt.Errorf("%w: where is for MongoDB; use filters", data.ErrInvalid)
	}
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
	if c.Masked && len(c.Sensitive) > 0 && tm.Kind != apitypes.TableKindTable {
		return apitypes.DataPage{}, fmt.Errorf("%w: %s is a view, and views can read sensitive columns, which your access shows masked; read its tables instead", data.ErrInvalid, tm.Name)
	}
	plan, err := planPage(tm, req, masked)
	if err != nil {
		return apitypes.DataPage{}, err
	}
	cred, err := credentials(t, data.RoleReader)
	if err != nil {
		return apitypes.DataPage{}, err
	}
	rows, err := e.cells(ctx, t, cred, plan.sql, nil)
	if err != nil {
		return apitypes.DataPage{}, dbError(err)
	}
	page := pageOf(plan, rows)
	page.EstimatedRows = tm.EstimatedRows
	if req.Count {
		if n, err := e.all(ctx, t, cred, plan.countSQL); err == nil && len(n) == 1 && len(n[0]) == 1 {
			if v, err := strconv.ParseInt(n[0][0], 10, 64); err == nil {
				page.ExactRows = &v
			}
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
	plan := &pagePlan{limit: limit, full: req.Full, check: requestCheck(tm, req)}
	selects := make([]string, 0, len(tm.Columns))
	plan.columns = make([]apitypes.DataResultColumn, len(tm.Columns))
	plan.src = make([]int, len(tm.Columns))
	for i, col := range tm.Columns {
		plan.columns[i] = apitypes.DataResultColumn{Name: col.Name, TypeName: col.TypeName}
		if masked[col.Name] {
			plan.src[i] = -1
			continue
		}
		plan.src[i] = len(selects)
		selects = append(selects, quoteIdent(col.Name))
	}

	var order []string
	if sort, desc := strings.CutPrefix(req.Order, "-"); sort != "" {
		if _, ok := tm.col[sort]; !ok {
			return nil, fmt.Errorf("%w: no column %s to sort by", data.ErrInvalid, sort)
		}
		o := quoteIdent(sort)
		if desc {
			o += " DESC"
		}
		order = append(order, o)
	}
	if tm.sortingKey != "" && len(masked) == 0 {
		order = append(order, tm.sortingKey)
	}
	for i, col := range tm.Columns {
		if plan.src[i] >= 0 && sortable(col.Type) {
			order = append(order, quoteIdent(col.Name))
		}
	}

	where, err := compileFilters(tm, req.Filters)
	if err != nil {
		return nil, err
	}
	if req.After != "" {
		cur, err := decodeCursor(req.After, plan.check)
		if err != nil {
			return nil, err
		}
		if cur.O < 0 || cur.O > maxOffset {
			return nil, errBadCursor
		}
		plan.offset = cur.O
	}

	table := quoteTable(tm.Schema, tm.Name)
	plan.countSQL = "SELECT count() FROM " + table + whereClause(where)
	var b strings.Builder
	b.WriteString("SELECT ")
	if len(selects) == 0 {
		b.WriteString("NULL")
	}
	b.WriteString(strings.Join(selects, ", "))
	b.WriteString(" FROM ")
	b.WriteString(table)
	b.WriteString(whereClause(where))
	if len(order) > 0 {
		b.WriteString(" ORDER BY ")
		b.WriteString(strings.Join(order, ", "))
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

// sortable reports whether ORDER BY takes a column of type t: not maps,
// JSON or aggregate states.
func sortable(t string) bool {
	for _, word := range []string{"Map(", "JSON", "Object(", "Dynamic", "Variant(", "AggregateFunction("} {
		if strings.Contains(t, word) {
			return false
		}
	}
	return true
}

func whereClause(conds []string) string {
	if len(conds) == 0 {
		return ""
	}
	return " WHERE " + strings.Join(conds, " AND ")
}

var compareOps = map[apitypes.DataFilterOp]string{
	apitypes.FilterEq: " = ", apitypes.FilterNe: " != ", apitypes.FilterLt: " < ",
	apitypes.FilterLte: " <= ", apitypes.FilterGt: " > ", apitypes.FilterGte: " >= ",
}

// compileFilters renders filters as conditions. A value is cast to the
// column's type, so it is written as ClickHouse reads that type's text
// ('2026-12-17 10:00:00', [1,2]); like and ilike match the column's text.
func compileFilters(tm *tableMeta, filters []apitypes.DataFilter) ([]string, error) {
	out := make([]string, 0, len(filters))
	for _, f := range filters {
		j, ok := tm.col[f.Column]
		if !ok {
			return nil, fmt.Errorf("%w: no column %s to filter by", data.ErrInvalid, f.Column)
		}
		col := tm.Columns[j]
		expr := quoteIdent(col.Name)
		typ, err := quoteString(col.Type)
		if err != nil {
			return nil, err
		}
		lit := func(v string) (string, error) {
			s, err := quoteString(v)
			return "CAST(" + s + ", " + typ + ")", err
		}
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
			op := " LIKE "
			if f.Op == apitypes.FilterILike {
				op = " ILIKE "
			}
			cond = "toString(" + expr + ")" + op + p
		case apitypes.FilterIn:
			if len(f.Values) == 0 || len(f.Values) > apitypes.DataPageMaxLimit || f.Value != "" {
				return nil, fmt.Errorf("%w: in takes 1 to %d values", data.ErrInvalid, apitypes.DataPageMaxLimit)
			}
			vals := make([]string, len(f.Values))
			for i, v := range f.Values {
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

func requestCheck(tm *tableMeta, req apitypes.DataPageRequest) string {
	h := fnv.New64a()
	h.Write([]byte(tm.Schema + "." + tm.Name))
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

func pageOf(plan *pagePlan, rows [][]json.RawMessage) apitypes.DataPage {
	page := apitypes.DataPage{Columns: plan.columns, Rows: make([]apitypes.DataRow, 0, min(len(rows), plan.limit))}
	var buf []byte
	for i, row := range rows {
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
	if len(rows) > plan.limit && plan.offset+int64(plan.limit) <= maxOffset {
		page.Next = encodeCursor(cursor{C: plan.check, O: plan.offset + int64(plan.limit)})
	}
	return page
}
