// Package libsql is the libSQL engine of the database panel: a
// data.Engine and data.Tables for libSQL's server (sqld), which serves
// one SQLite database over HTTP.
//
// Every call is a pipeline request (POST /v2/pipeline, the HTTP form of
// libSQL's Hrana protocol) with a bearer token. The server has no users:
// a token is all or read-only, signed with the server's Ed25519 key. Dock
// keeps that key (the template's LIBSQL_SIGNING_KEY) and signs two tokens
// with it at setup (data.SignsLogins): a read-only one for reads and the
// console, which the server itself refuses to write with, and a
// read-write one for commits. Tokens can't deny a column, so the engine
// masks sensitive columns itself (data.MasksItself).
//
// One database means one schema, "main". Tables page by their primary
// key, else by rowid, and views by offset; tables with a primary key are
// editable. Commits run in one transaction that spans two requests of one
// stream (its baton). HTTP connections are kept per service and closed
// data.IdleTimeout after their last use.
package libsql

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/data"
)

const (
	connectTimeout = 10 * time.Second
	maxBody        = 32 << 20
	schemaName     = "main"
)

// Engine is the libSQL data.Engine. Create it with New; it is safe for
// concurrent use.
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
	_ data.Engine      = (*Engine)(nil)
	_ data.Tables      = (*Engine)(nil)
	_ data.MasksItself = (*Engine)(nil)
	_ data.SignsLogins = (*Engine)(nil)
)

// New returns an engine. It opens nothing until the first call.
func New() *Engine {
	return &Engine{slots: make(chan struct{}, data.MaxConns), clients: map[int64]*http.Client{}, schemas: map[int64]*catalog{}, forgets: map[int64]uint64{}}
}

// Kind is libSQL.
func (e *Engine) Kind() apitypes.DataEngine { return apitypes.EngineLibSQL }

// MasksItself: a token can't deny a column.
func (e *Engine) MasksItself() {}

// SigningKey derives a server's signing key from secret, as the template
// stores it in LIBSQL_SIGNING_KEY: an Ed25519 seed, URL-safe base64.
func SigningKey(secret string) string {
	seed := sha256.Sum256([]byte("dock libsql\x00" + secret))
	return base64.RawURLEncoding.EncodeToString(seed[:])
}

// PublicKey is the public half of signingKey as the server reads it
// (SQLD_AUTH_JWT_KEY).
func PublicKey(signingKey string) (string, error) {
	key, err := parseKey(signingKey)
	if err != nil {
		return "", err
	}
	pub, _ := key.Public().(ed25519.PublicKey)
	return base64.RawURLEncoding.EncodeToString(pub), nil
}

// Token signs a token with signingKey: read-write, or read-only when
// readOnly. It has no expiry, like a password.
func Token(signingKey string, readOnly bool) (string, error) {
	key, err := parseKey(signingKey)
	if err != nil {
		return "", err
	}
	access := `{"a":"rw"}`
	if readOnly {
		access = `{"a":"ro"}`
	}
	enc := base64.RawURLEncoding
	signed := enc.EncodeToString([]byte(`{"alg":"EdDSA","typ":"JWT"}`)) + "." + enc.EncodeToString([]byte(access))
	return signed + "." + enc.EncodeToString(ed25519.Sign(key, []byte(signed))), nil
}

func parseKey(signingKey string) (ed25519.PrivateKey, error) {
	if signingKey == "" {
		return nil, fmt.Errorf("%w: Dock doesn't have this server's signing key (LIBSQL_SIGNING_KEY), which libSQL services made before the Data panel read libSQL lack; create a new libsql service and import this one's newest backup into it", data.ErrLoginFailed)
	}
	seed, err := base64.RawURLEncoding.DecodeString(signingKey)
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("%w: LIBSQL_SIGNING_KEY isn't a signing key Dock made", data.ErrLoginFailed)
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

// Logins signs the reader's read-only token and the writer's read-write
// one with the owner's key (owner.Password, LIBSQL_SIGNING_KEY).
func (e *Engine) Logins(owner data.Credentials) (reader, writer string, err error) {
	if reader, err = Token(owner.Password, true); err != nil {
		return "", "", err
	}
	writer, err = Token(owner.Password, false)
	return reader, writer, err
}

// dialKey carries a request's data.Target.Dial to the transport, so new
// connections always reach the container the caller resolved, never one
// a cached client was made for.
type dialKey struct{}

func withDial(ctx context.Context, t data.Target) context.Context {
	return context.WithValue(ctx, dialKey{}, t.Dial)
}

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

func credentials(t data.Target, role data.Role) (string, error) {
	var cred data.Credentials
	switch role {
	case data.RoleReader, data.RoleReaderMasked, data.RoleMonitor:
		cred = t.Reader
	case data.RoleWriter:
		cred = t.Writer
	}
	if cred.Password == "" {
		return "", fmt.Errorf("%w: no token for %s", data.ErrNotSetUp, role)
	}
	return cred.Password, nil
}

type stmt struct {
	SQL      string `json:"sql"`
	WantRows bool   `json:"want_rows"`
}

type request struct {
	Type string `json:"type"`
	Stmt *stmt  `json:"stmt,omitempty"`
}

func execute(sql string) request {
	return request{Type: "execute", Stmt: &stmt{SQL: sql, WantRows: true}}
}

var closeStream = request{Type: "close"}

type column struct {
	Name     string  `json:"name"`
	DeclType *string `json:"decltype"`
}

type result struct {
	Cols     []column  `json:"cols"`
	Rows     [][]value `json:"rows"`
	Affected int64     `json:"affected_row_count"`
}

// serverError is an error the server reported for one statement.
type serverError struct {
	Message string `json:"message"`
	Code    string `json:"code"`
}

func (e *serverError) Error() string { return e.Message }

type outcome struct {
	Type     string `json:"type"`
	Response *struct {
		Result *result `json:"result"`
	} `json:"response"`
	Error *serverError `json:"error"`
}

// err is the statement's error, nil when it ran.
func (o outcome) err() error {
	if o.Type == "ok" {
		return nil
	}
	if o.Error != nil {
		return o.Error
	}
	return &serverError{Message: "the server sent no result"}
}

func (o outcome) result() *result {
	if o.Response == nil || o.Response.Result == nil {
		return &result{}
	}
	return o.Response.Result
}

type pipelineReply struct {
	Baton   *string   `json:"baton"`
	Results []outcome `json:"results"`
}

// errDenied is a token the server refused: unknown (401) or not allowed
// to write (403).
type errDenied struct {
	status int
	msg    string
}

func (e *errDenied) Error() string { return e.msg }

// pipeline sends reqs on the stream baton names ("" for a new one) with
// token and returns one outcome per request and the stream's next baton.
func (e *Engine) pipeline(ctx context.Context, t data.Target, token, baton string, reqs []request) ([]outcome, string, error) {
	c, err := e.client(t)
	if err != nil {
		return nil, "", err
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, data.CallTimeout)
		defer cancel()
	}
	body := struct {
		Baton    *string   `json:"baton"`
		Requests []request `json:"requests"`
	}{Requests: reqs}
	if baton != "" {
		body.Baton = &baton
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, "", err
	}
	select {
	case e.slots <- struct{}{}:
	case <-ctx.Done():
		return nil, "", ctx.Err()
	}
	defer func() { <-e.slots }()
	req, err := http.NewRequestWithContext(withDial(ctx, t), http.MethodPost, "http://libsql/v2/pipeline", bytes.NewReader(payload))
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
		return nil, "", fmt.Errorf("%w: %w", data.ErrUnreachable, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		text := strings.TrimSpace(string(msg))
		var obj struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(msg, &obj) == nil && obj.Error != "" {
			text = obj.Error
		}
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return nil, "", &errDenied{status: resp.StatusCode, msg: text}
		}
		return nil, "", fmt.Errorf("%w: the server answered %s: %s", data.ErrUnreachable, resp.Status, text)
	}
	dec := json.NewDecoder(io.LimitReader(resp.Body, maxBody))
	dec.UseNumber()
	var reply pipelineReply
	if err := dec.Decode(&reply); err != nil {
		if ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
		return nil, "", fmt.Errorf("%w: read the server's answer: %w", data.ErrUnreachable, err)
	}
	if len(reply.Results) != len(reqs) {
		return nil, "", fmt.Errorf("%w: the server answered %d of %d requests", data.ErrUnreachable, len(reply.Results), len(reqs))
	}
	next := ""
	if reply.Baton != nil {
		next = *reply.Baton
	}
	return reply.Results, next, nil
}

// run executes statements on a new stream, closed after them, as role.
func (e *Engine) run(ctx context.Context, t data.Target, role data.Role, sqls ...string) ([]outcome, error) {
	token, err := credentials(t, role)
	if err != nil {
		return nil, err
	}
	out, err := e.runToken(ctx, t, token, sqls...)
	if d, ok := errors.AsType[*errDenied](err); ok && d.status == http.StatusUnauthorized {
		return nil, fmt.Errorf("%w: the server refused %s's token: %s", data.ErrNotSetUp, role, d.msg)
	}
	return out, err
}

func (e *Engine) runToken(ctx context.Context, t data.Target, token string, sqls ...string) ([]outcome, error) {
	reqs := make([]request, 0, len(sqls)+1)
	for _, s := range sqls {
		reqs = append(reqs, execute(s))
	}
	out, _, err := e.pipeline(ctx, t, token, "", append(reqs, closeStream))
	if err != nil {
		return nil, err
	}
	return out[:len(sqls)], nil
}

// version reads the server's version (GET /version, no token needed):
// "sqld 0.24.33 (...)" is "libSQL 0.24.33".
func (e *Engine) version(ctx context.Context, t data.Target) (data.ServerInfo, error) {
	c, err := e.client(t)
	if err != nil {
		return data.ServerInfo{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(withDial(ctx, t), http.MethodGet, "http://libsql/version", nil)
	if err != nil {
		return data.ServerInfo{}, err
	}
	resp, err := c.Do(req)
	if err != nil {
		return data.ServerInfo{}, fmt.Errorf("%w: %w", data.ErrUnreachable, err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
	return serverInfo(string(b)), nil
}

func serverInfo(version string) data.ServerInfo {
	f := strings.Fields(version)
	if len(f) < 2 {
		return data.ServerInfo{Version: "libSQL"}
	}
	num := 0
	for i, part := range strings.SplitN(f[1], ".", 3) {
		n, _ := strconv.Atoi(part)
		num += n * []int{10000, 100, 1}[i]
	}
	return data.ServerInfo{Version: "libSQL " + f[1], VersionNum: num}
}

// Check signs a read-write token with the owner's key and logs in with
// it, changing nothing.
func (e *Engine) Check(ctx context.Context, t data.Target, owner data.Credentials) (data.ServerInfo, error) {
	token, err := Token(owner.Password, false)
	if err != nil {
		return data.ServerInfo{}, err
	}
	info, err := e.version(ctx, t)
	if err != nil {
		return info, err
	}
	out, err := e.runToken(ctx, t, token, "SELECT 1")
	if d, ok := errors.AsType[*errDenied](err); ok {
		return info, fmt.Errorf("%w: the server refused a token signed with LIBSQL_SIGNING_KEY (%s); it no longer matches SQLD_AUTH_JWT_KEY", data.ErrLoginFailed, d.msg)
	}
	if err != nil {
		return info, err
	}
	if err := out[0].err(); err != nil {
		return info, fmt.Errorf("%w: %w", data.ErrUnreachable, err)
	}
	return info, nil
}

// Status logs in with the reader's token.
func (e *Engine) Status(ctx context.Context, t data.Target) (data.ServerInfo, error) {
	out, err := e.run(ctx, t, data.RoleReader, "SELECT 1")
	if err != nil {
		return data.ServerInfo{}, err
	}
	if err := out[0].err(); err != nil {
		return data.ServerInfo{}, fmt.Errorf("%w: %w", data.ErrUnreachable, err)
	}
	return e.version(ctx, t)
}

// Setup checks the owner's key (the tokens are signed by Logins, which
// the panel calls first) and drops the service's cached connections and
// schema.
func (e *Engine) Setup(ctx context.Context, t data.Target, owner, _, _ data.Credentials) (data.ServerInfo, error) {
	info, err := e.Check(ctx, t, owner)
	if err != nil {
		return info, err
	}
	e.Forget(t.ServiceID)
	return info, nil
}

// SyncGrants has nothing to grant: the tokens cover the database, and
// masking is the engine's. It returns the hash of the schema, so the
// panel sees the grants as current.
func (e *Engine) SyncGrants(ctx context.Context, t data.Target, _ data.Credentials, sensitive []apitypes.DataColumnRef) (string, error) {
	s, err := e.Schema(ctx, t, data.Call{}, sensitive)
	if err != nil {
		return "", err
	}
	return data.GrantsHash(s.Tables), nil
}

// EnsureMonitor has nothing to create: libSQL has no monitor.
func (e *Engine) EnsureMonitor(context.Context, data.Target, data.Credentials) error { return nil }

// Insights: libSQL's server keeps no statistics the panel reads.
func (e *Engine) Insights(_ context.Context, _ data.Target, _ data.Call, req apitypes.DataInsightsRequest) (apitypes.DataInsights, error) {
	out := apitypes.DataInsights{Engine: apitypes.EngineLibSQL, ReadAt: time.Now(), Hints: []apitypes.DataHint{}, Unavailable: []apitypes.DataUnavailable{}}
	for _, v := range req.Views {
		out.Unavailable = append(out.Unavailable, apitypes.DataUnavailable{View: v, Reason: "libSQL's server keeps no statistics"})
	}
	return out, nil
}

// Pressure: libSQL's server doesn't report its connections.
func (e *Engine) Pressure(context.Context, data.Target) (apitypes.DataPressure, error) {
	return apitypes.DataPressure{}, fmt.Errorf("%w: libSQL's server doesn't report its connections", data.ErrUnsupported)
}

// EnableQueryStats: libSQL has none.
func (e *Engine) EnableQueryStats(context.Context, data.Target, data.Credentials) (apitypes.DataQueryStatsState, bool, error) {
	return apitypes.QueryStatsNotLoaded, false, nil
}

// ResetQueryStats: there are none.
func (e *Engine) ResetQueryStats(context.Context, data.Target, data.Credentials) error {
	return fmt.Errorf("%w: libSQL has no query stats", data.ErrInvalid)
}

// Cancel: libSQL's server has no sessions to cancel.
func (e *Engine) Cancel(context.Context, data.Target, data.Credentials, string, *time.Time, bool) (data.CancelResult, error) {
	return data.CancelResult{}, fmt.Errorf("%w: libSQL's server has no sessions to cancel", data.ErrInvalid)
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

// dbError maps a statement's error to the engine errors.
func dbError(err error) error {
	se, ok := errors.AsType[*serverError](err)
	if !ok {
		return err
	}
	switch {
	case strings.Contains(se.Message, "no such table"):
		return fmt.Errorf("%w: %s", data.ErrNoTable, se.Message)
	case se.Code == "SQL_PARSE_ERROR" || se.Code == "SQL_MANY_STATEMENTS" || strings.HasPrefix(se.Code, "SQLITE_"):
		return fmt.Errorf("%w: %s", data.ErrInvalid, se.Message)
	}
	return err
}
