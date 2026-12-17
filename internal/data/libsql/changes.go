package libsql

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/data"
)

const commitFailed = -1

// cleanupTimeout bounds the rollback a commit sends when it stops early.
const cleanupTimeout = 5 * time.Second

type changePlan struct {
	op  apitypes.DataChangeOp
	sql string

	checkSQL  string
	checkCols []string
}

// Render validates changes against the schema and returns the transaction
// a commit would run.
func (e *Engine) Render(ctx context.Context, t data.Target, changes []apitypes.DataChange) (string, error) {
	cat, err := e.catalog(ctx, t)
	if err != nil {
		return "", err
	}
	plans, err := planChanges(cat, changes)
	if err != nil {
		return "", err
	}
	return renderTx(plans), nil
}

// Commit applies changes with the writer's token in one transaction,
// which runs over one stream a statement at a time, so nothing is sent
// after a statement fails: BEGIN, each change, then COMMIT, or ROLLBACK
// on any conflict. Updates and deletes match the primary key and the Old
// values of stored columns (null-safe and binary, whatever the column's
// collation; generated ones follow from them and are ignored); one
// that matches no row is a conflict (missing, or changed with the row's
// current values, read at once), and an insert that writes no row or a
// failing statement is a "failed" conflict that ends the run.
func (e *Engine) Commit(ctx context.Context, t data.Target, c data.Call, changes []apitypes.DataChange) (data.CommitResult, error) {
	start := time.Now()
	var res data.CommitResult
	ctx, cancel := context.WithTimeout(ctx, data.WriteStatementTimeout)
	defer cancel()
	token, err := credentials(t, data.RoleWriter)
	if err != nil {
		return res, err
	}
	cat, err := e.catalog(ctx, t)
	if err != nil {
		return res, err
	}
	plans, err := planChanges(cat, changes)
	if err != nil {
		return res, err
	}
	res.SQL = renderTx(plans)
	baton, open := "", false
	step := func(reqs ...request) ([]outcome, error) {
		out, next, err := e.pipeline(ctx, t, token, baton, reqs)
		if d, ok := errors.AsType[*errDenied](err); ok && d.status == http.StatusUnauthorized {
			return nil, fmt.Errorf("%w: the server refused the writer's token: %s", data.ErrNotSetUp, d.msg)
		}
		if err == nil {
			baton = next
		}
		return out, err
	}
	defer func() {
		if open {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
			defer cancel()
			_, _, _ = e.pipeline(cleanup, t, token, baton, []request{execute("ROLLBACK"), closeStream})
		}
	}()
	out, err := step(execute("BEGIN"))
	if err != nil {
		return res, err
	}
	open = true
	if err := out[0].err(); err != nil {
		return res, fmt.Errorf("%w: begin: %w", data.ErrUnreachable, err)
	}
	affected := make([]int64, 0, len(plans))
	for i, p := range plans {
		if out, err = step(execute(p.sql)); err != nil {
			return res, err
		}
		if err := out[0].err(); err != nil {
			res.Conflicts = append(res.Conflicts, apitypes.DataConflict{Change: i, Reason: apitypes.ConflictFailed, Message: err.Error()})
			break
		}
		n := out[0].result().Affected
		affected = append(affected, n)
		switch {
		case n > 0:
		case p.op == apitypes.DataChangeInsert:
			res.Conflicts = append(res.Conflicts, apitypes.DataConflict{Change: i, Reason: apitypes.ConflictFailed, Message: "the insert wrote no row: a constraint with ON CONFLICT IGNORE skipped it"})
		default:
			if out, err = step(execute(p.checkSQL)); err != nil {
				return res, err
			}
			if err := out[0].err(); err != nil {
				return res, dbError(err)
			}
			res.Conflicts = append(res.Conflicts, diagnose(i, p, out[0].result()))
		}
		if len(res.Conflicts) > 0 && res.Conflicts[len(res.Conflicts)-1].Reason == apitypes.ConflictFailed {
			break
		}
	}
	if len(res.Conflicts) > 0 {
		if _, err := step(execute("ROLLBACK"), closeStream); err != nil {
			return res, err
		}
		open = false
		res.Duration = time.Since(start)
		return res, nil
	}
	got, err := step(execute("COMMIT"), closeStream)
	if err != nil {
		return res, err
	}
	open = false
	if err := got[0].err(); err != nil {
		res.Conflicts = []apitypes.DataConflict{{Change: commitFailed, Reason: apitypes.ConflictFailed, Message: err.Error()}}
		res.Duration = time.Since(start)
		return res, nil
	}
	res.RowsAffected = affected
	res.Duration = time.Since(start)
	return res, nil
}

func diagnose(i int, p changePlan, r *result) apitypes.DataConflict {
	if len(r.Rows) == 0 {
		return apitypes.DataConflict{Change: i, Reason: apitypes.ConflictMissing, Message: "the row no longer exists"}
	}
	current := make(map[string]*string, len(p.checkCols))
	for j, col := range p.checkCols {
		if j < len(r.Rows[0]) {
			current[col] = r.Rows[0][j].text()
		}
	}
	return apitypes.DataConflict{Change: i, Reason: apitypes.ConflictChanged, Current: current, Message: "the row changed since it was read"}
}

func renderTx(plans []changePlan) string {
	var b strings.Builder
	b.WriteString("BEGIN;\n")
	for _, p := range plans {
		b.WriteString(p.sql)
		b.WriteString(";\n")
	}
	b.WriteString("COMMIT;\n")
	return b.String()
}

func planChanges(cat *catalog, changes []apitypes.DataChange) ([]changePlan, error) {
	if len(changes) == 0 || len(changes) > apitypes.DataChangesetMaxRows {
		return nil, fmt.Errorf("%w: a changeset has 1 to %d changes", data.ErrInvalid, apitypes.DataChangesetMaxRows)
	}
	plans := make([]changePlan, len(changes))
	for i, ch := range changes {
		p, err := planChange(cat, ch)
		if err != nil {
			return nil, fmt.Errorf("change %d: %w", i+1, err)
		}
		plans[i] = p
	}
	return plans, nil
}

func planChange(cat *catalog, ch apitypes.DataChange) (changePlan, error) {
	p := changePlan{op: ch.Op}
	tm, err := cat.table(ch.Table)
	if err != nil {
		return p, err
	}
	if !tm.Editable {
		return p, fmt.Errorf("%w: %s isn't editable (only tables with a primary key are)", data.ErrInvalid, tm.Name)
	}
	newCols, err := changeColumns(tm, ch.New, true)
	if err != nil {
		return p, err
	}
	oldCols, err := changeColumns(tm, ch.Old, false)
	if err != nil {
		return p, err
	}
	oldCols = slices.DeleteFunc(oldCols, func(col string) bool { return tm.Columns[tm.col[col]].Generated })
	val := func(col string, v *string) (string, error) {
		if v == nil {
			return "NULL", nil
		}
		return literal(tm.declared(col), *v)
	}
	table := quoteTable(tm.Name)
	var b strings.Builder
	switch ch.Op {
	case apitypes.DataChangeInsert:
		if len(ch.Key) > 0 || len(ch.Old) > 0 {
			return p, fmt.Errorf("%w: an insert has only new values", data.ErrInvalid)
		}
		if len(newCols) == 0 {
			b.WriteString("INSERT INTO " + table + " DEFAULT VALUES")
			break
		}
		vals := make([]string, len(newCols))
		for j, col := range newCols {
			if vals[j], err = val(col, ch.New[col]); err != nil {
				return p, fmt.Errorf("%s: %w", col, err)
			}
		}
		b.WriteString("INSERT INTO " + table + " (" + joinIdents(newCols) + ") VALUES (" + strings.Join(vals, ", ") + ")")
	case apitypes.DataChangeUpdate:
		if err := checkKey(tm, ch.Key); err != nil {
			return p, err
		}
		if len(newCols) == 0 {
			return p, fmt.Errorf("%w: an update needs new values", data.ErrInvalid)
		}
		for _, col := range newCols {
			if _, ok := ch.Old[col]; !ok {
				return p, fmt.Errorf("%w: old value of %s missing; send the values you saw for every column you change", data.ErrInvalid, col)
			}
		}
		sets := make([]string, len(newCols))
		for j, col := range newCols {
			v, err := val(col, ch.New[col])
			if err != nil {
				return p, fmt.Errorf("%s: %w", col, err)
			}
			sets[j] = quoteIdent(col) + " = " + v
		}
		match, err := matchClause(tm, ch.Key, ch.Old, oldCols, val)
		if err != nil {
			return p, err
		}
		b.WriteString("UPDATE " + table + " SET " + strings.Join(sets, ", ") + match)
	case apitypes.DataChangeDelete:
		if err := checkKey(tm, ch.Key); err != nil {
			return p, err
		}
		if len(ch.New) > 0 {
			return p, fmt.Errorf("%w: a delete has no new values", data.ErrInvalid)
		}
		match, err := matchClause(tm, ch.Key, ch.Old, oldCols, val)
		if err != nil {
			return p, err
		}
		b.WriteString("DELETE FROM " + table + match)
	default:
		return p, fmt.Errorf("%w: unknown change %q", data.ErrInvalid, ch.Op)
	}
	p.sql = b.String()
	if ch.Op != apitypes.DataChangeInsert {
		sel := "1"
		if len(oldCols) > 0 {
			sel = joinIdents(oldCols)
		}
		cond, err := keyCondition(tm, ch.Key)
		if err != nil {
			return p, err
		}
		p.checkSQL = "SELECT " + sel + " FROM " + table + " WHERE " + cond
		p.checkCols = oldCols
	}
	return p, nil
}

func matchClause(tm *tableMeta, key map[string]string, old map[string]*string, oldCols []string, val func(string, *string) (string, error)) (string, error) {
	cond, err := keyCondition(tm, key)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString(" WHERE " + cond)
	for _, col := range oldCols {
		v, err := val(col, old[col])
		if err != nil {
			return "", fmt.Errorf("old %s: %w", col, err)
		}
		if old[col] != nil {
			v += " COLLATE BINARY"
		}
		b.WriteString(" AND " + quoteIdent(col) + " IS " + v)
	}
	return b.String(), nil
}

func changeColumns(tm *tableMeta, values map[string]*string, writing bool) ([]string, error) {
	for name := range values {
		j, ok := tm.col[name]
		if !ok {
			return nil, fmt.Errorf("%w: %s has no column %s", data.ErrInvalid, tm.Name, name)
		}
		if writing && tm.Columns[j].Generated {
			return nil, fmt.Errorf("%w: %s is generated and can't be written", data.ErrInvalid, name)
		}
	}
	out := make([]string, 0, len(values))
	for _, col := range tm.Columns {
		if _, ok := values[col.Name]; ok {
			out = append(out, col.Name)
		}
	}
	return out, nil
}
