package clickhouse

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/data"
)

const frameMaxBytes = 1 << 20

// Query runs one read statement as the reader (masked calls as the
// masked reader, which can't select sensitive columns), with the
// service's database as the current one, and streams its rows as they
// arrive. The server stops at the row cap and the statement timeout
// (max_result_rows, max_execution_time, which the users' constraints keep
// a query from raising); stopping early (the byte cap, a caller gone)
// closes the request, which cancels the query.
func (e *Engine) Query(ctx context.Context, t data.Target, c data.Call, req apitypes.DataQueryRequest, send func(apitypes.DataQueryFrame) error) (data.QueryStats, error) {
	start := time.Now()
	stats := data.QueryStats{Outcome: apitypes.OutcomeOK}
	if len(req.SQL) > apitypes.DataSQLMaxBytes {
		return stats, fmt.Errorf("%w: SQL is longer than %d bytes", data.ErrInvalid, apitypes.DataSQLMaxBytes)
	}
	sql, err := readStatement(req.SQL)
	if err != nil {
		return stats, err
	}
	role := data.RoleReader
	if c.Masked {
		role = data.RoleReaderMasked
	}
	cred, err := credentials(t, role)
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

	// The server's own timeout ends the query first, with its message;
	// the context is for a server that doesn't answer.
	qctx, cancel := context.WithTimeout(ctx, timeout+5*time.Second)
	defer cancel()
	settings := url.Values{
		"max_execution_time": {strconv.Itoa(int(timeout.Seconds()))},
		"max_result_rows":    {strconv.Itoa(limit + 1)},
	}
	if t.Database != "" {
		settings.Set("database", t.Database)
	}
	r, err := e.query(qctx, t, cred, sql, settings)
	if err != nil {
		stats.Duration = time.Since(start)
		if errors.Is(err, data.ErrNotSetUp) || errors.Is(err, data.ErrUnreachable) && qctx.Err() == nil {
			return stats, err
		}
		if se, ok := errors.AsType[*serverError](err); ok && isLoginCode(se.Code) {
			return stats, fmt.Errorf("%w: %s", data.ErrNotSetUp, se.Message)
		}
		stats.Outcome = outcomeOf(ctx, err)
		_ = send(errorFrame(err))
		return stats, nil
	}
	defer r.Close()
	cols := make([]apitypes.DataResultColumn, len(r.names))
	for i, name := range r.names {
		cols[i].Name = name
		if i < len(r.types) {
			cols[i].TypeName = baseType(r.types[i])
		}
	}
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
	for row := r.Next(); row != nil; row = r.Next() {
		if stats.Rows == int64(limit) {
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
	stats.Duration = time.Since(start)
	if !flush() {
		stats.Outcome = apitypes.OutcomeCanceled
		return stats, nil
	}
	if err := r.Err(); err != nil && !truncated {
		stats.Outcome = outcomeOf(ctx, err)
		_ = send(errorFrame(err))
		return stats, nil
	}
	if err := send(apitypes.DataQueryFrame{
		Type: apitypes.FrameEnd, RowCount: stats.Rows, Truncated: truncated,
		Command: commandTag(sql, stats.Rows), DurationMS: stats.Duration.Milliseconds(),
	}); err != nil {
		stats.Outcome = apitypes.OutcomeCanceled
	}
	return stats, nil
}

func isLoginCode(code int) bool {
	return code == codeAuthFailed || code == codeUnknownUser || code == codeWrongPassword || code == codeRequiredPassword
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
	if se, ok := errors.AsType[*serverError](err); ok && se.Code == codeTimeout {
		return apitypes.OutcomeTimeout
	}
	return apitypes.OutcomeError
}

func errorFrame(err error) apitypes.DataQueryFrame {
	qe := &apitypes.DataQueryError{Message: err.Error()}
	if se, ok := errors.AsType[*serverError](err); ok {
		qe = &apitypes.DataQueryError{Message: se.Message, Detail: "code " + strconv.Itoa(se.Code)}
		switch se.Code {
		case codeTimeout:
			qe.Hint = "raise the timeout or narrow the query"
		case codeAccessDenied:
			qe.Hint = "only reads run here; with sensitive columns masked for you, name the columns you read instead of *"
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		qe = &apitypes.DataQueryError{Message: "the statement timeout ended the query", Hint: "raise the timeout or narrow the query"}
	}
	return apitypes.DataQueryFrame{Type: apitypes.FrameError, Error: qe}
}
