package libsql

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/data"
)

const frameMaxBytes = 1 << 20

// Query runs one read statement with the reader's read-only token and
// sends its result. A query (SELECT, WITH, VALUES) is wrapped in a LIMIT
// one past the row cap, so the server stops there; the server sends the
// whole result in one answer, which is then cut into frames of at most
// apitypes.DataFrameRows rows and the byte cap. The request ends at the
// statement timeout; the server has no statement timeout of its own.
// Masked callers only get here while nothing is marked (the panel keeps
// them off the console otherwise, data.MasksItself).
func (e *Engine) Query(ctx context.Context, t data.Target, c data.Call, req apitypes.DataQueryRequest, send func(apitypes.DataQueryFrame) error) (data.QueryStats, error) {
	start := time.Now()
	stats := data.QueryStats{Outcome: apitypes.OutcomeOK}
	if c.Masked && len(c.Sensitive) > 0 {
		return stats, fmt.Errorf("%w: SQL isn't available while sensitive columns are masked for you", data.ErrInvalid)
	}
	if len(req.SQL) > apitypes.DataSQLMaxBytes {
		return stats, fmt.Errorf("%w: SQL is longer than %d bytes", data.ErrInvalid, apitypes.DataSQLMaxBytes)
	}
	body, wrap, err := readStatement(req.SQL)
	if err != nil {
		return stats, err
	}
	limit := req.Limit
	if limit <= 0 {
		limit = apitypes.DataQueryLimit
	}
	limit = min(limit, apitypes.DataQueryMaxLimit)
	timeout := time.Duration(req.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = apitypes.DataQueryTimeout
	}
	timeout = min(timeout, apitypes.DataQueryMaxTimeout)
	sql := body
	if wrap {
		sql = "SELECT * FROM (\n" + body + "\n) LIMIT " + strconv.Itoa(limit+1)
	}

	qctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	out, err := e.run(qctx, t, data.RoleReader, sql)
	stats.Duration = time.Since(start)
	if err != nil {
		if errors.Is(err, data.ErrNotSetUp) || errors.Is(err, data.ErrUnreachable) && qctx.Err() == nil {
			return stats, err
		}
		stats.Outcome = outcomeOf(ctx, err)
		_ = send(errorFrame(err))
		return stats, nil
	}
	if err := out[0].err(); err != nil {
		stats.Outcome = apitypes.OutcomeError
		_ = send(errorFrame(err))
		return stats, nil
	}
	r := out[0].result()
	cols := resultColumns(r)
	if err := send(apitypes.DataQueryFrame{Type: apitypes.FrameHeader, Columns: cols}); err != nil {
		stats.Outcome = apitypes.OutcomeCanceled
		return stats, nil
	}
	truncated := false
	var buf []byte
	frame := make([]apitypes.DataRow, 0, apitypes.DataFrameRows)
	frameBytes, total := 0, 0
	flush := func() bool {
		if len(frame) == 0 {
			return true
		}
		err := send(apitypes.DataQueryFrame{Type: apitypes.FrameRows, Rows: frame})
		frame, buf, frameBytes = frame[:0:0], nil, 0
		return err == nil
	}
	for i, row := range r.Rows {
		if int64(i) == int64(limit) {
			truncated = true
			break
		}
		begin := len(buf)
		buf = append(buf, '[')
		for j, v := range row {
			if j > 0 {
				buf = append(buf, ',')
			}
			buf = appendCell(buf, v, false)
		}
		buf = append(buf, ']')
		size := len(buf) - begin
		if total+size > apitypes.DataQueryMaxBytes {
			truncated = true
			break
		}
		total += size
		frameBytes += size
		frame = append(frame, buf[begin:len(buf):len(buf)])
		stats.Rows++
		if len(frame) == apitypes.DataFrameRows || frameBytes >= frameMaxBytes {
			if !flush() {
				stats.Outcome = apitypes.OutcomeCanceled
				return stats, nil
			}
		}
	}
	if !flush() {
		stats.Outcome = apitypes.OutcomeCanceled
		return stats, nil
	}
	if err := send(apitypes.DataQueryFrame{
		Type: apitypes.FrameEnd, RowCount: stats.Rows, Truncated: truncated,
		Command: commandTag(body, stats.Rows), DurationMS: stats.Duration.Milliseconds(),
	}); err != nil {
		stats.Outcome = apitypes.OutcomeCanceled
	}
	return stats, nil
}

// resultColumns types each column by its declared type, else by its
// first value's storage class (integer, float, text, blob).
func resultColumns(r *result) []apitypes.DataResultColumn {
	cols := make([]apitypes.DataResultColumn, len(r.Cols))
	for i, c := range r.Cols {
		cols[i].Name = c.Name
		if c.DeclType != nil && *c.DeclType != "" {
			cols[i].TypeName = strings.ToLower(*c.DeclType)
			continue
		}
		for _, row := range r.Rows {
			if i < len(row) && row[i].Type != "null" {
				cols[i].TypeName = row[i].Type
				break
			}
		}
	}
	return cols
}

func commandTag(sql string, rows int64) string {
	word := ""
	_ = scanSQL(sql, func(kind tokenKind, text string, _ int) {
		if word == "" && kind == tokWord {
			word = strings.ToUpper(text)
		}
	})
	return word + " " + strconv.FormatInt(rows, 10)
}

func outcomeOf(parent context.Context, err error) apitypes.DataOutcome {
	switch {
	case parent.Err() != nil:
		return apitypes.OutcomeCanceled
	case errors.Is(err, context.DeadlineExceeded):
		return apitypes.OutcomeTimeout
	}
	return apitypes.OutcomeError
}

func errorFrame(err error) apitypes.DataQueryFrame {
	qe := &apitypes.DataQueryError{Message: err.Error()}
	if se, ok := errors.AsType[*serverError](err); ok {
		qe = &apitypes.DataQueryError{Message: se.Message, Detail: se.Code}
		if se.Code == "RESPONSE_TOO_LARGE" {
			qe.Hint = "the result is larger than the server sends at once; select fewer columns or rows"
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		qe = &apitypes.DataQueryError{Message: "the statement timeout ended the query", Hint: "raise the timeout or narrow the query"}
	}
	if d, ok := errors.AsType[*errDenied](err); ok {
		qe = &apitypes.DataQueryError{Message: d.msg, Hint: "only reads run here; changes go through a changeset"}
	}
	return apitypes.DataQueryFrame{Type: apitypes.FrameError, Error: qe}
}
