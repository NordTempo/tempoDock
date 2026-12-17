// Package clickhouse is the ClickHouse engine of the database panel: a
// data.Engine and data.Tables over ClickHouse's HTTP interface, read
// only.
//
// A database is a schema and its tables are tables ("database.table").
// ClickHouse changes rows with mutations that rewrite parts, not in
// transactions, so the panel never edits: tables have no key the panel
// writes by, pages go by offset in the sorting key's order, and Render
// and Commit refuse.
//
// Dock's users are SQL users (the template turns on access management):
// dock_reader with SELECT on every user database, and dock_reader_masked
// with SELECT on every column but the sensitive ones, per table, and on
// no view; both with readonly = 2, so they can set a query's limits but
// never write. SyncGrants keeps the grants in line with the schema. The
// writer and monitor aren't created: nothing commits and there is no
// Health.
//
// Every call is one HTTP request with the user's login in headers and
// the limits as settings; results stream as JSONCompactEachRow lines,
// read as they arrive. HTTP connections are kept per service and closed
// data.IdleTimeout after their last use.
package clickhouse

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/data"
)

const (
	connectTimeout = 10 * time.Second
	maxLine        = 16 << 20
	maxGrantSQL    = 16 << 20
	minVersion     = 230800
)

// userSettings are Dock's users' settings: readonly = 2 lets a query set
// its limits but never write, and the constraints keep a console query
// from lifting the row cap and timeout the panel sets (a SETTINGS clause
// may lower them, never raise or clear them). Without a value set,
// neither limit applies, so the engine's own reads aren't cut short.
var userSettings = fmt.Sprintf(" SETTINGS readonly = 2, max_execution_time MIN 1 MAX %d, max_result_rows MIN 1 MAX %d, result_overflow_mode = 'break' CONST",
	int(apitypes.DataQueryMaxTimeout.Seconds()), apitypes.DataQueryMaxLimit+1)

// systemDBs are ClickHouse's own databases, never shown or granted.
var systemDBs = []string{"system", "information_schema", "INFORMATION_SCHEMA"}

// Engine is the ClickHouse data.Engine. Create it with New; it is safe
// for concurrent use.
type Engine struct {
	slots chan struct{}

	mu      sync.Mutex
	clients map[int64]*http.Client
	schemas map[int64]*catalog
	// forgets counts each service's Forget calls: a schema read that
	// started before one isn't cached.
	forgets map[int64]uint64
	closed  bool
}

var (
	_ data.Engine = (*Engine)(nil)
	_ data.Tables = (*Engine)(nil)
)

// New returns an engine. It opens nothing until the first call.
func New() *Engine {
	return &Engine{slots: make(chan struct{}, data.MaxConns), clients: map[int64]*http.Client{}, schemas: map[int64]*catalog{}, forgets: map[int64]uint64{}}
}

// Kind is ClickHouse.
func (e *Engine) Kind() apitypes.DataEngine { return apitypes.EngineClickHouse }

// dialKey carries a request's data.Target.Dial to the transport, so new
// connections always reach the container the caller resolved, never one
// a cached client was made for.
type dialKey struct{}

func (e *Engine) client(t data.Target) (*http.Client, error) {
	if t.Dial == nil {
		return nil, fmt.Errorf("%w: no way to reach the database", data.ErrUnreachable)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil, fmt.Errorf("%w: the engine is closed", data.ErrUnreachable)
	}
	if c := e.clients[t.ServiceID]; c != nil {
		return c, nil
	}
	c := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			dial, ok := ctx.Value(dialKey{}).(func(context.Context) (net.Conn, error))
			if !ok {
				return nil, fmt.Errorf("%w: no way to reach the database", data.ErrUnreachable)
			}
			ctx, cancel := context.WithTimeout(ctx, connectTimeout)
			defer cancel()
			return dial(ctx)
		},
		MaxConnsPerHost:     data.MaxConnsPerKey * 2,
		MaxIdleConnsPerHost: data.MaxConnsPerKey * 2,
		IdleConnTimeout:     data.IdleTimeout,
		DisableCompression:  true,
	}}
	e.clients[t.ServiceID] = c
	return c, nil
}

func credentials(t data.Target, role data.Role) (data.Credentials, error) {
	cred := t.Reader
	if role == data.RoleReaderMasked {
		cred = t.ReaderMasked
	}
	if cred.User == "" {
		return cred, fmt.Errorf("%w: no credentials for %s", data.ErrNotSetUp, role)
	}
	return cred, nil
}

// serverError is an error ClickHouse reported: "Code: 60. DB::Exception:
// ...".
type serverError struct {
	Code    int
	Message string
}

func (e *serverError) Error() string { return e.Message }

const (
	codeUnknownTable     = 60
	codeUnknownDatabase  = 81
	codeTimeout          = 159
	codeAuthFailed       = 516
	codeAccessDenied     = 497
	codeQueryCanceled    = 394
	codeTooManyQueries   = 202
	codeUnknownUser      = 192
	codeWrongPassword    = 193
	codeRequiredPassword = 194
	codeSyntaxError      = 62
)

func parseError(code string, body []byte) *serverError {
	msg := strings.TrimSpace(string(body))
	n, _ := strconv.Atoi(code)
	if n == 0 {
		if rest, ok := strings.CutPrefix(msg, "Code: "); ok {
			n, _ = strconv.Atoi(rest[:strings.IndexFunc(rest+".", func(r rune) bool { return r < '0' || r > '9' })])
		}
	}
	if _, after, ok := strings.Cut(msg, "DB::Exception: "); ok {
		msg = after
	}
	if i := strings.IndexAny(msg, "\n"); i > 0 {
		msg = strings.TrimSpace(msg[:i])
	}
	if i := strings.Index(msg, " (version "); i > 0 {
		msg = msg[:i]
	}
	return &serverError{Code: n, Message: msg}
}

// rows is a streaming result: Next reads one row's raw cells.
type rows struct {
	body  io.ReadCloser
	r     *bufio.Reader
	names []string
	types []string
	err   error
}

// Next returns the next row's cells, nil at the end or on an error (Err):
// an __exception__ block, or a "Code: ..." line from older servers.
func (r *rows) Next() []json.RawMessage {
	if r.err != nil {
		return nil
	}
	line, err := r.line()
	if err != nil {
		if !errors.Is(err, io.EOF) {
			r.err = err
		}
		return nil
	}
	if len(line) == 0 {
		// An error after rows starts with an empty line.
		if line, err = r.line(); err != nil || string(line) != "__exception__" {
			r.err = fmt.Errorf("%w: the server ended the result unexpectedly", data.ErrUnreachable)
			return nil
		}
	}
	if string(line) == "__exception__" {
		r.err = r.exception()
		return nil
	}
	if bytes.HasPrefix(line, []byte("Code: ")) {
		r.err = parseError("", line)
		return nil
	}
	var cells []json.RawMessage
	if err := json.Unmarshal(line, &cells); err != nil {
		r.err = fmt.Errorf("%w: the server sent an unreadable row: %w", data.ErrUnreachable, err)
		return nil
	}
	return cells
}

func (r *rows) line() ([]byte, error) {
	var buf []byte
	for {
		part, more, err := r.r.ReadLine()
		if err != nil {
			return nil, err
		}
		buf = append(buf, part...)
		if len(buf) > maxLine {
			return nil, fmt.Errorf("%w: a row is larger than %d bytes", data.ErrInvalid, maxLine)
		}
		if !more {
			return buf, nil
		}
	}
}

// exception reads an error the server wrote after rows: the tag, the
// message, then the tag and __exception__ again.
func (r *rows) exception() error {
	if _, err := r.line(); err != nil {
		return fmt.Errorf("%w: the query failed", data.ErrUnreachable)
	}
	msg, _ := r.line()
	return parseError("", msg)
}

func (r *rows) Err() error { return r.err }

func (r *rows) Close() { _ = r.body.Close() }

// query runs sql as cred with settings and returns its rows, after the
// names and types lines. The caller closes them; closing early cancels the
// query on the server.
func (e *Engine) query(ctx context.Context, t data.Target, cred data.Credentials, sql string, settings url.Values) (*rows, error) {
	c, err := e.client(t)
	if err != nil {
		return nil, err
	}
	params := url.Values{
		"default_format": {"JSONCompactEachRowWithNamesAndTypes"},
		"output_format_json_quote_64bit_integers":      {"1"},
		"output_format_json_quote_decimals":            {"1"},
		"output_format_json_quote_denormals":           {"1"},
		"output_format_decimal_trailing_zeros":         {"1"},
		"cancel_http_readonly_queries_on_client_close": {"1"},
		"session_timezone":                             {"UTC"},
		"log_comment":                                  {data.AppName},
	}
	maps.Copy(params, settings)
	select {
	case e.slots <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	release := func() { <-e.slots }
	req, err := http.NewRequestWithContext(context.WithValue(ctx, dialKey{}, t.Dial), http.MethodPost, "http://clickhouse/?"+params.Encode(), strings.NewReader(sql))
	if err != nil {
		release()
		return nil, err
	}
	req.Header.Set("X-ClickHouse-User", cred.User)
	req.Header.Set("X-ClickHouse-Key", cred.Password)
	resp, err := c.Do(req)
	if err != nil {
		release()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w: %w", data.ErrUnreachable, err)
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		_ = resp.Body.Close()
		release()
		return nil, parseError(resp.Header.Get("X-ClickHouse-Exception-Code"), body)
	}
	r := &rows{body: &releaser{ReadCloser: resp.Body, release: release}, r: bufio.NewReaderSize(resp.Body, 64<<10)}
	for _, dst := range []*[]string{&r.names, &r.types} {
		line, err := r.line()
		if errors.Is(err, io.EOF) {
			return r, nil
		}
		if err != nil || json.Unmarshal(line, dst) != nil {
			r.Close()
			if bytes.HasPrefix(line, []byte("__exception__")) {
				return nil, r.exception()
			}
			return nil, fmt.Errorf("%w: the server didn't send the result's columns", data.ErrUnreachable)
		}
	}
	return r, nil
}

type releaser struct {
	io.ReadCloser
	once    sync.Once
	release func()
}

func (r *releaser) Close() error {
	err := r.ReadCloser.Close()
	r.once.Do(r.release)
	return err
}

// cells runs sql with settings and reads every row, for small results:
// the engine's own queries and pages.
func (e *Engine) cells(ctx context.Context, t data.Target, cred data.Credentials, sql string, settings url.Values) ([][]json.RawMessage, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, data.CallTimeout)
		defer cancel()
	}
	r, err := e.query(ctx, t, cred, sql, settings)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	var out [][]json.RawMessage
	for row := r.Next(); row != nil; row = r.Next() {
		out = append(out, row)
	}
	return out, r.Err()
}

// all is cells as text (NULL as "").
func (e *Engine) all(ctx context.Context, t data.Target, cred data.Credentials, sql string) ([][]string, error) {
	rows, err := e.cells(ctx, t, cred, sql, nil)
	out := make([][]string, len(rows))
	for i, row := range rows {
		out[i] = make([]string, len(row))
		for j, c := range row {
			out[i][j] = text(c)
		}
	}
	return out, err
}

// exec runs a statement that returns nothing.
func (e *Engine) exec(ctx context.Context, t data.Target, cred data.Credentials, sql string) error {
	_, err := e.all(ctx, t, cred, sql)
	return err
}

// text is a cell as plain text: a string's value, other JSON as written,
// NULL as "".
func text(c json.RawMessage) string {
	if len(c) > 0 && c[0] == '"' {
		var s string
		if json.Unmarshal(c, &s) == nil {
			return s
		}
	}
	if string(c) == "null" {
		return ""
	}
	return string(c)
}

func loginError(ctx context.Context, err, loginErr error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if se, ok := errors.AsType[*serverError](err); ok {
		switch se.Code {
		case codeAuthFailed, codeUnknownUser, codeWrongPassword, codeRequiredPassword:
			return fmt.Errorf("%w: %s", loginErr, se.Message)
		case codeTooManyQueries:
			return fmt.Errorf("%w: %s", data.ErrFull, se.Message)
		}
		return fmt.Errorf("%w: %s", data.ErrUnreachable, se.Message)
	}
	if errors.Is(err, data.ErrNotSetUp) || errors.Is(err, data.ErrUnreachable) {
		return err
	}
	return fmt.Errorf("%w: %w", data.ErrUnreachable, err)
}

func dbError(err error) error {
	se, ok := errors.AsType[*serverError](err)
	if !ok {
		return err
	}
	switch se.Code {
	case codeAccessDenied:
		return fmt.Errorf("%w: %s", data.ErrNoPrivilege, se.Message)
	case codeUnknownTable, codeUnknownDatabase:
		return fmt.Errorf("%w: %s", data.ErrNoTable, se.Message)
	case codeAuthFailed, codeUnknownUser, codeWrongPassword, codeRequiredPassword:
		return fmt.Errorf("%w: %s", data.ErrNotSetUp, se.Message)
	case codeTimeout, codeQueryCanceled, codeTooManyQueries:
		return err
	}
	return fmt.Errorf("%w: %s", data.ErrInvalid, se.Message)
}

func serverInfo(version string) data.ServerInfo {
	num := 0
	for i, part := range strings.SplitN(version, ".", 4)[:min(3, len(strings.SplitN(version, ".", 4)))] {
		n, _ := strconv.Atoi(part)
		num += n * []int{10000, 100, 1}[i]
	}
	return data.ServerInfo{Version: "ClickHouse " + version, VersionNum: num}
}

func (e *Engine) version(ctx context.Context, t data.Target, cred data.Credentials, loginErr error) (data.ServerInfo, error) {
	out, err := e.all(ctx, t, cred, "SELECT version()")
	if err != nil {
		return data.ServerInfo{}, loginError(ctx, err, loginErr)
	}
	if len(out) != 1 || len(out[0]) != 1 {
		return data.ServerInfo{}, fmt.Errorf("%w: the server didn't say its version", data.ErrUnreachable)
	}
	info := serverInfo(out[0][0])
	if info.VersionNum < minVersion {
		return info, fmt.Errorf("%w: %s is older than 23.8; the data panel needs ClickHouse 23.8 or later", data.ErrUnsupported, info.Version)
	}
	return info, nil
}

// Check logs in as the owner, checks the version and that the owner may
// create users and grant (CREATE USER with grant option, which access
// management gives), and changes nothing.
func (e *Engine) Check(ctx context.Context, t data.Target, owner data.Credentials) (data.ServerInfo, error) {
	info, err := e.version(ctx, t, owner, data.ErrLoginFailed)
	if err != nil {
		return info, err
	}
	out, err := e.all(ctx, t, owner, `SELECT count() FROM system.grants WHERE user_name = currentUser() AND access_type IN ('CREATE USER', 'ACCESS MANAGEMENT', 'ALL') AND grant_option`)
	if se, ok := errors.AsType[*serverError](err); ok && se.Code == codeAccessDenied {
		out, err = nil, nil
	}
	if err != nil {
		return info, fmt.Errorf("%w: %w", data.ErrUnreachable, err)
	}
	if len(out) != 1 || out[0][0] == "0" {
		return info, fmt.Errorf("%w: %s may not create users with grants; turn on its access management (CLICKHOUSE_DEFAULT_ACCESS_MANAGEMENT=1)", data.ErrCannotSetUp, owner.User)
	}
	return info, nil
}

// Status logs in as the reader.
func (e *Engine) Status(ctx context.Context, t data.Target) (data.ServerInfo, error) {
	cred, err := credentials(t, data.RoleReader)
	if err != nil {
		return data.ServerInfo{}, err
	}
	return e.version(ctx, t, cred, data.ErrNotSetUp)
}

// Setup creates the reader and the masked reader, or replaces them with
// new passwords (the masked reader can select nothing until SyncGrants),
// grants the reader its privileges and drops the service's cached
// connections and schema. The writer isn't created.
func (e *Engine) Setup(ctx context.Context, t data.Target, owner, reader, _ data.Credentials) (data.ServerInfo, error) {
	info, err := e.Check(ctx, t, owner)
	if err != nil {
		return info, err
	}
	users := []data.Credentials{reader}
	if t.ReaderMasked.User != "" {
		users = append(users, t.ReaderMasked)
	}
	for _, u := range users {
		pw, err := quoteString(u.Password)
		if err != nil {
			return info, err
		}
		if err := e.exec(ctx, t, owner, "CREATE USER OR REPLACE "+quoteIdent(u.User)+" IDENTIFIED WITH sha256_password BY "+pw+userSettings); err != nil {
			return info, fmt.Errorf("create %s as %s: %w", u.User, owner.User, err)
		}
	}
	for _, s := range readerGrants() {
		if err := e.exec(ctx, t, owner, s); err != nil {
			return info, fmt.Errorf("grant %s its privileges as %s: %w", data.RoleReader, owner.User, err)
		}
	}
	e.Forget(t.ServiceID)
	return info, nil
}

// readerGrants give the reader SELECT on every database but ClickHouse's
// own, those created later too (a partial revoke), and on the system
// table of indexes, which the schema reads. Running them again changes
// nothing, so the reader never loses a grant while they run.
func readerGrants() []string {
	r := quoteIdent(string(data.RoleReader))
	stmts := []string{"GRANT SELECT ON *.* TO " + r}
	for _, db := range systemDBs {
		stmts = append(stmts, "REVOKE SELECT ON "+quoteIdent(db)+".* FROM "+r)
	}
	return append(stmts, "GRANT SELECT ON system.data_skipping_indices TO "+r)
}

// SyncGrants gives the reader its grants (readerGrants) and the masked
// reader SELECT on every column but the sensitive ones (and, in tables
// with any, the MATERIALIZED and ALIAS ones, which may be computed from
// them), per table, never on views or materialized views, as the owner.
// The masked reader's grants are replaced in one statement, so it never
// holds none or both.
func (e *Engine) SyncGrants(ctx context.Context, t data.Target, owner data.Credentials, sensitive []apitypes.DataColumnRef) (string, error) {
	cat, err := e.readCatalog(ctx, t, owner)
	if err != nil {
		return "", err
	}
	stmts := readerGrants()
	if t.ReaderMasked.User != "" {
		masked := quoteIdent(string(data.RoleReaderMasked))
		marks := map[[3]string]bool{}
		for _, s := range sensitive {
			marks[[3]string{s.Schema, s.Table, s.Column}] = true
		}
		var grants []string
		for _, tb := range cat.tables {
			if tb.Kind != apitypes.TableKindTable {
				continue
			}
			hidden := map[string]bool{}
			for _, c := range tb.Columns {
				if marks[[3]string{tb.Schema, tb.Name, c.Name}] {
					hidden[c.Name] = true
				}
			}
			var cols []string
			for _, c := range tb.Columns {
				if !hidden[c.Name] && (len(hidden) == 0 || !c.Generated) {
					cols = append(cols, quoteIdent(c.Name))
				}
			}
			if len(cols) > 0 {
				grants = append(grants, "SELECT("+strings.Join(cols, ", ")+") ON "+quoteTable(tb.Schema, tb.Name))
			}
		}
		if len(grants) == 0 {
			stmts = append(stmts, "REVOKE ALL ON *.* FROM "+masked)
		} else {
			stmts = append(stmts, "GRANT "+strings.Join(grants, ", ")+" TO "+masked+" WITH REPLACE OPTION")
		}
	}
	for _, s := range stmts {
		if _, err := e.cells(ctx, t, owner, s, url.Values{"max_query_size": {strconv.Itoa(maxGrantSQL)}}); err != nil {
			return "", fmt.Errorf("sync grants as %s: %w", owner.User, err)
		}
	}
	e.mu.Lock()
	delete(e.schemas, t.ServiceID)
	e.mu.Unlock()
	return data.GrantsHash(markSensitive(cat, sensitive).Tables), nil
}

// Render: the panel doesn't change ClickHouse rows.
func (e *Engine) Render(context.Context, data.Target, []apitypes.DataChange) (string, error) {
	return "", errReadOnly
}

// Commit: the panel doesn't change ClickHouse rows.
func (e *Engine) Commit(context.Context, data.Target, data.Call, []apitypes.DataChange) (data.CommitResult, error) {
	return data.CommitResult{}, errReadOnly
}

var errReadOnly = fmt.Errorf("%w: ClickHouse tables are read-only here: ClickHouse changes rows with mutations that rewrite parts, not in transactions; use clickhouse-client", data.ErrInvalid)

// References: ClickHouse has no foreign keys.
func (e *Engine) References(context.Context, data.Target, data.Call, apitypes.DataReferencesRequest) ([]apitypes.DataReferences, error) {
	return []apitypes.DataReferences{}, nil
}

// EnsureMonitor has nothing to create: there is no Health for ClickHouse.
func (e *Engine) EnsureMonitor(context.Context, data.Target, data.Credentials) error { return nil }

// Insights: the panel has no Health for ClickHouse.
func (e *Engine) Insights(_ context.Context, _ data.Target, _ data.Call, req apitypes.DataInsightsRequest) (apitypes.DataInsights, error) {
	out := apitypes.DataInsights{Engine: apitypes.EngineClickHouse, ReadAt: time.Now(), Hints: []apitypes.DataHint{}, Unavailable: []apitypes.DataUnavailable{}}
	for _, v := range req.Views {
		out.Unavailable = append(out.Unavailable, apitypes.DataUnavailable{View: v, Reason: "the panel has no Health for ClickHouse"})
	}
	return out, nil
}

// Pressure: not read for ClickHouse.
func (e *Engine) Pressure(context.Context, data.Target) (apitypes.DataPressure, error) {
	return apitypes.DataPressure{}, fmt.Errorf("%w: the panel doesn't read ClickHouse's connections", data.ErrUnsupported)
}

// EnableQueryStats: none in the panel.
func (e *Engine) EnableQueryStats(context.Context, data.Target, data.Credentials) (apitypes.DataQueryStatsState, bool, error) {
	return apitypes.QueryStatsNotLoaded, false, nil
}

// ResetQueryStats: none in the panel.
func (e *Engine) ResetQueryStats(context.Context, data.Target, data.Credentials) error {
	return fmt.Errorf("%w: the panel has no query stats for ClickHouse", data.ErrInvalid)
}

// Cancel: the panel has no sessions view for ClickHouse.
func (e *Engine) Cancel(context.Context, data.Target, data.Credentials, string, *time.Time, bool) (data.CancelResult, error) {
	return data.CancelResult{}, fmt.Errorf("%w: the panel has no sessions for ClickHouse", data.ErrInvalid)
}

// RereadSchema drops a cached schema older than data.SchemaReread.
func (e *Engine) RereadSchema(serviceID int64) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if cat := e.schemas[serviceID]; cat != nil && time.Since(cat.readAt) < data.SchemaReread {
		return false
	}
	delete(e.schemas, serviceID)
	return true
}

// Forget closes the service's idle connections and drops its schema.
func (e *Engine) Forget(id int64) {
	e.mu.Lock()
	c := e.clients[id]
	delete(e.clients, id)
	delete(e.schemas, id)
	e.forgets[id]++
	e.mu.Unlock()
	if c != nil {
		c.CloseIdleConnections()
	}
}

// Close closes every idle connection; later calls fail.
func (e *Engine) Close() {
	e.mu.Lock()
	clients := e.clients
	e.clients, e.closed = map[int64]*http.Client{}, true
	clear(e.schemas)
	e.mu.Unlock()
	for _, c := range clients {
		c.CloseIdleConnections()
	}
}
