//go:build integration

package clickhouse

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/data"
)

// image is the template's server line.
const image = "clickhouse/clickhouse-server:26.8-alpine"

var (
	addr  string
	owner = data.Credentials{User: "default", Password: "owner-pw"}
)

func TestMain(m *testing.M) {
	name := fmt.Sprintf("dock-chtest-%d", time.Now().UnixNano())
	out, err := exec.Command("docker", "run", "-d", "--rm", "--name", name, "-p", "127.0.0.1::8123",
		"-e", "CLICKHOUSE_USER=default", "-e", "CLICKHOUSE_PASSWORD="+owner.Password, "-e", "CLICKHOUSE_DB=app",
		"-e", "CLICKHOUSE_DEFAULT_ACCESS_MANAGEMENT=1", image).CombinedOutput()
	if err != nil {
		fmt.Fprintf(os.Stderr, "docker run: %v: %s\n", err, out)
		os.Exit(1)
	}
	port, err := exec.Command("docker", "port", name, "8123/tcp").Output()
	if err == nil {
		addr = strings.TrimSpace(strings.SplitN(string(port), "\n", 2)[0])
		for deadline := time.Now().Add(2 * time.Minute); time.Now().Before(deadline); time.Sleep(300 * time.Millisecond) {
			e := New()
			_, err = e.Check(context.Background(), target(0), owner)
			e.Close()
			if err == nil {
				break
			}
		}
	}
	code := 1
	if err == nil {
		code = m.Run()
	} else {
		fmt.Fprintln(os.Stderr, "not ready:", err)
	}
	_ = exec.Command("docker", "rm", "-fv", name).Run()
	os.Exit(code)
}

func target(id int64) data.Target {
	return data.Target{ServiceID: id, Database: "app", Dial: func(ctx context.Context) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", addr)
	}}
}

// setUp runs sql as the owner, then sets up both readers and syncs their
// grants with sensitive marked.
func setUp(t *testing.T, e *Engine, id int64, sensitive []apitypes.DataColumnRef, sql ...string) data.Target {
	t.Helper()
	tg := target(id)
	for _, s := range sql {
		if err := e.exec(t.Context(), tg, owner, s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	tg.Reader = data.Credentials{User: string(data.RoleReader), Password: "reader-pw"}
	tg.ReaderMasked = data.Credentials{User: string(data.RoleReaderMasked), Password: "masked-pw"}
	if _, err := e.Setup(t.Context(), tg, owner, tg.Reader, data.Credentials{}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.SyncGrants(t.Context(), tg, owner, sensitive); err != nil {
		t.Fatal(err)
	}
	return tg
}

func cells(t *testing.T, rows []apitypes.DataRow) [][]any {
	t.Helper()
	out := make([][]any, len(rows))
	for i, r := range rows {
		if err := json.Unmarshal(r, &out[i]); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func TestIntegrationLogin(t *testing.T) {
	e := New()
	defer e.Close()
	ctx := t.Context()
	tg := setUp(t, e, 1, nil)
	info, err := e.Status(ctx, tg)
	if err != nil || !strings.HasPrefix(info.Version, "ClickHouse 26.8") || info.VersionNum < 260800 {
		t.Fatalf("status %+v, %v", info, err)
	}
	if _, err := e.Check(ctx, tg, data.Credentials{User: "default", Password: "wrong"}); !errors.Is(err, data.ErrLoginFailed) {
		t.Errorf("a wrong password: %v", err)
	}
	if _, err := e.Check(ctx, tg, tg.Reader); !errors.Is(err, data.ErrCannotSetUp) {
		t.Errorf("an owner without access management: %v", err)
	}
	tg.Reader.Password = "old"
	if _, err := e.Status(ctx, tg); !errors.Is(err, data.ErrNotSetUp) {
		t.Errorf("an old password: %v", err)
	}
}

var sensitive = []apitypes.DataColumnRef{{Schema: "app", Table: "events", Column: "email"}}

func browseTarget(t *testing.T, e *Engine) data.Target {
	return setUp(t, e, 2, sensitive,
		"DROP VIEW IF EXISTS app.recent", "DROP TABLE IF EXISTS app.emails", "DROP TABLE IF EXISTS app.events", "DROP DATABASE IF EXISTS other",
		"CREATE TABLE app.events (id UInt64, at DateTime, email String, path LowCardinality(String), n Nullable(Int32), tags Array(String), price Decimal(10, 2), double_n Int64 MATERIALIZED id * 2, INDEX path_idx path TYPE bloom_filter GRANULARITY 1) ENGINE = MergeTree ORDER BY (at, id) COMMENT 'page views'",
		"INSERT INTO app.events (id, at, email, path, n, tags, price) SELECT number, toDateTime('2026-12-17 10:00:00') + number, concat('u', toString(number), '@example.com'), concat('/p', toString(number % 3)), if(number % 2 = 0, NULL, toInt32(number)), ['a', 'b'], 1.5 FROM numbers(30)",
		"CREATE VIEW app.recent AS SELECT id, email FROM app.events WHERE id > 25",
		"DROP TABLE IF EXISTS app.emails",
		"CREATE MATERIALIZED VIEW app.emails ENGINE = MergeTree ORDER BY e POPULATE AS SELECT email AS e FROM app.events",
		"CREATE DATABASE other",
		"CREATE TABLE other.kv (k String, v String) ENGINE = MergeTree ORDER BY k",
		"INSERT INTO other.kv VALUES ('a', 'b')")
}

func TestIntegrationBrowse(t *testing.T) {
	e := New()
	defer e.Close()
	ctx := t.Context()
	tg := browseTarget(t, e)

	s, err := e.Schema(ctx, tg, data.Call{}, sensitive)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]apitypes.DataTable{}
	for _, tb := range s.Tables {
		byName[tb.Schema+"."+tb.Name] = tb
	}
	ev, kv, recent := byName["app.events"], byName["other.kv"], byName["app.recent"]
	if ev.Kind != apitypes.TableKindTable || ev.EstimatedRows != 30 || ev.Editable || len(ev.PrimaryKey) != 0 || ev.Comment != "page views" {
		t.Errorf("events: %+v", ev)
	}
	if kv.Name != "kv" || recent.Kind != apitypes.TableKindView || byName["app.emails"].Kind != apitypes.TableKindMatView || len(byName) != 4 {
		t.Errorf("tables: %v", byName)
	}
	cols := map[string]apitypes.DataColumn{}
	for _, c := range ev.Columns {
		cols[c.Name] = c
	}
	if c := cols["path"]; c.TypeName != "String" || c.Type != "LowCardinality(String)" {
		t.Errorf("path: %+v", c)
	}
	if !cols["n"].Nullable || !cols["double_n"].Generated || !cols["email"].Sensitive || cols["id"].Sensitive {
		t.Errorf("columns: %+v", cols)
	}
	var defs []string
	for _, ix := range ev.Indexes {
		defs = append(defs, ix.Definition)
	}
	if got := strings.Join(defs, "; "); got != "PRIMARY KEY (at, id); INDEX `path_idx` path TYPE bloom_filter GRANULARITY 1" {
		t.Errorf("indexes: %s", got)
	}

	page, err := e.Page(ctx, tg, data.Call{}, apitypes.DataPageRequest{Table: "app.events", Limit: 2, Count: true,
		Filters: []apitypes.DataFilter{{Column: "path", Op: apitypes.FilterEq, Value: "/p1"}}})
	if err != nil {
		t.Fatal(err)
	}
	rows := cells(t, page.Rows)
	if len(rows) != 2 || rows[0][0] != "1" || rows[0][1] != "2026-12-17 10:00:01" || rows[0][4] != 1.0 || rows[0][5] != `["a","b"]` || rows[0][6] != "1.50" || page.ExactRows == nil || *page.ExactRows != 10 || page.Next == "" {
		t.Fatalf("page: %v, %v, %q", rows, page.ExactRows, page.Next)
	}
	page, err = e.Page(ctx, tg, data.Call{}, apitypes.DataPageRequest{Table: "app.events", Limit: 2, After: page.Next,
		Filters: []apitypes.DataFilter{{Column: "path", Op: apitypes.FilterEq, Value: "/p1"}}})
	if rows := cells(t, page.Rows); err != nil || len(rows) != 2 || rows[0][0] != "7" {
		t.Fatalf("next page: %v, %v", rows, err)
	}
	for _, f := range []apitypes.DataFilter{
		{Column: "at", Op: apitypes.FilterGte, Value: "2026-12-17 10:00:28"},
		{Column: "id", Op: apitypes.FilterIn, Values: []string{"28", "29"}},
		{Column: "email", Op: apitypes.FilterLike, Value: "u2_@%"},
		{Column: "email", Op: apitypes.FilterILike, Value: "U2_@%"},
	} {
		page, err := e.Page(ctx, tg, data.Call{}, apitypes.DataPageRequest{Table: "app.events", Order: "-id", Limit: 2, Filters: []apitypes.DataFilter{f}})
		if rows := cells(t, page.Rows); err != nil || len(rows) != 2 || rows[0][0] != "29" || rows[1][0] != "28" {
			t.Errorf("%+v: %v, %v", f, rows, err)
		}
	}
	if _, err := e.Page(ctx, tg, data.Call{}, apitypes.DataPageRequest{Table: "app.events", Filters: []apitypes.DataFilter{{Column: "id", Op: apitypes.FilterEq, Value: "x"}}}); !errors.Is(err, data.ErrInvalid) {
		t.Errorf("a value of the wrong type: %v", err)
	}

	masked := data.Call{Masked: true, Sensitive: sensitive}
	page, err = e.Page(ctx, tg, masked, apitypes.DataPageRequest{Table: "app.events", Limit: 1})
	if err != nil || len(page.Rows) != 1 || strings.Count(string(page.Rows[0]), data.MaskedCell) != 2 {
		t.Errorf("masked page: %v, %v", page.Rows, err)
	}
	for _, view := range []string{"app.recent", "app.emails"} {
		if _, err := e.Page(ctx, tg, masked, apitypes.DataPageRequest{Table: view}); !errors.Is(err, data.ErrInvalid) {
			t.Errorf("masked %s: %v", view, err)
		}
	}
	// Grants sync again without a gap, and a missing default database
	// doesn't stop the panel.
	if _, err := e.SyncGrants(ctx, tg, owner, sensitive); err != nil {
		t.Fatal(err)
	}
	gone := tg
	gone.Database = "missing"
	e.Forget(gone.ServiceID)
	if _, err := e.Page(ctx, gone, data.Call{}, apitypes.DataPageRequest{Table: "other.kv"}); err != nil {
		t.Errorf("a missing default database: %v", err)
	}
	if _, err := e.Page(ctx, tg, masked, apitypes.DataPageRequest{Table: "app.events", Order: "email"}); !errors.Is(err, data.ErrInvalid) {
		t.Errorf("masked sort: %v", err)
	}

	if err := e.exec(ctx, tg, owner, "CREATE DATABASE IF NOT EXISTS later"); err != nil {
		t.Fatal(err)
	}
	if err := e.exec(ctx, tg, owner, "CREATE TABLE IF NOT EXISTS later.t (x UInt8) ENGINE = Memory"); err != nil {
		t.Fatal(err)
	}
	e.Forget(tg.ServiceID)
	if _, err := e.Page(ctx, tg, data.Call{}, apitypes.DataPageRequest{Table: "later.t"}); err != nil {
		t.Errorf("a database created after setup: %v", err)
	}
	if _, err := e.Commit(ctx, tg, data.Call{}, nil); !errors.Is(err, data.ErrInvalid) {
		t.Errorf("commit: %v", err)
	}
}

func query(t *testing.T, e *Engine, tg data.Target, c data.Call, req apitypes.DataQueryRequest) ([]apitypes.DataQueryFrame, error) {
	t.Helper()
	var frames []apitypes.DataQueryFrame
	_, err := e.Query(t.Context(), tg, c, req, func(f apitypes.DataQueryFrame) error {
		frames = append(frames, f)
		return nil
	})
	return frames, err
}

func last(frames []apitypes.DataQueryFrame) apitypes.DataQueryFrame {
	if len(frames) == 0 {
		return apitypes.DataQueryFrame{}
	}
	return frames[len(frames)-1]
}

func TestIntegrationQuery(t *testing.T) {
	e := New()
	defer e.Close()
	tg := browseTarget(t, e)

	frames, err := query(t, e, tg, data.Call{}, apitypes.DataQueryRequest{SQL: "SELECT id, email FROM events ORDER BY id LIMIT 3;"})
	if err != nil || len(frames) != 3 || frames[0].Columns[0].TypeName != "UInt64" || last(frames).RowCount != 3 || last(frames).Command != "SELECT 3" {
		t.Fatalf("select: %+v, %v", frames, err)
	}
	if rows := cells(t, frames[1].Rows); rows[2][1] != "u2@example.com" {
		t.Errorf("rows: %v", rows)
	}
	frames, _ = query(t, e, tg, data.Call{}, apitypes.DataQueryRequest{SQL: "SELECT number FROM numbers(100000000)", Limit: 5})
	if f := last(frames); f.Type != apitypes.FrameEnd || f.RowCount != 5 || !f.Truncated {
		t.Errorf("an endless query: %+v %+v", f, f.Error)
	}
	frames, _ = query(t, e, tg, data.Call{}, apitypes.DataQueryRequest{SQL: "SELECT sleep(2), sleep(2), sleep(2) FROM numbers(3) SETTINGS max_block_size = 1", TimeoutSeconds: 1})
	if f := last(frames); f.Type != apitypes.FrameError {
		t.Errorf("a timeout: %+v", f)
	}
	frames, _ = query(t, e, tg, data.Call{}, apitypes.DataQueryRequest{SQL: "SELECT throwIf(number = 3, 'boom') FROM numbers(5) SETTINGS max_block_size = 1"})
	if f := last(frames); f.Type != apitypes.FrameError || !strings.Contains(f.Error.Message, "boom") {
		t.Errorf("an error after rows: %+v %+v", f, f.Error)
	}
	frames, _ = query(t, e, tg, data.Call{}, apitypes.DataQueryRequest{SQL: "SELECT * FROM system.query_log"})
	if f := last(frames); f.Type != apitypes.FrameError {
		t.Errorf("the query log: %+v", f)
	}
	frames, _ = query(t, e, tg, data.Call{}, apitypes.DataQueryRequest{SQL: "SELECT * FROM url('http://example.com', CSV, 'a String')"})
	if f := last(frames); f.Type != apitypes.FrameError {
		t.Errorf("a table function: %+v", f)
	}
	for _, sql := range []string{"INSERT INTO events (id) VALUES (1)", "SELECT 1 FORMAT CSV", "SELECT 1 INTO OUTFILE 'x'", "SELECT 1; SELECT 2"} {
		frames, err := query(t, e, tg, data.Call{}, apitypes.DataQueryRequest{SQL: sql})
		if err == nil && last(frames).Type != apitypes.FrameError {
			t.Errorf("%s ran: %+v", sql, frames)
		}
	}
	frames, err = query(t, e, tg, data.Call{}, apitypes.DataQueryRequest{SQL: "WITH 1 AS x SELECT x SETTINGS readonly = 0"})
	if err == nil && last(frames).Type != apitypes.FrameError {
		t.Errorf("readonly 0 ran: %+v", frames)
	}

	masked := data.Call{Masked: true, Sensitive: sensitive}
	frames, _ = query(t, e, tg, masked, apitypes.DataQueryRequest{SQL: "SELECT * FROM events"})
	if f := last(frames); f.Type != apitypes.FrameError {
		t.Errorf("masked select *: %+v", f)
	}
	frames, _ = query(t, e, tg, masked, apitypes.DataQueryRequest{SQL: "SELECT id, path FROM events LIMIT 1"})
	if f := last(frames); f.Type != apitypes.FrameEnd || f.RowCount != 1 {
		t.Errorf("masked select of other columns: %+v", frames)
	}
	frames, _ = query(t, e, tg, masked, apitypes.DataQueryRequest{SQL: "SELECT double_n FROM events"})
	if f := last(frames); f.Type != apitypes.FrameError {
		t.Errorf("masked materialized column: %+v", f)
	}
	frames, _ = query(t, e, tg, data.Call{}, apitypes.DataQueryRequest{SQL: "SELECT number FROM numbers(100000000) SETTINGS max_result_rows = 0, max_execution_time = 0"})
	if f := last(frames); f.Type != apitypes.FrameError {
		t.Errorf("lifting the limits: %+v", f)
	}
	frames, _ = query(t, e, tg, masked, apitypes.DataQueryRequest{SQL: "SELECT e FROM emails"})
	if f := last(frames); f.Type != apitypes.FrameError {
		t.Errorf("masked materialized view: %+v", f)
	}
	frames, _ = query(t, e, tg, masked, apitypes.DataQueryRequest{SQL: "SELECT * FROM recent"})
	if f := last(frames); f.Type != apitypes.FrameError {
		t.Errorf("masked view: %+v", f)
	}
}
