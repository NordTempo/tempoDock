//go:build integration

package libsql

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
const image = "ghcr.io/tursodatabase/libsql-server:v0.24.33"

var (
	addr  string
	key   = SigningKey("test")
	owner = data.Credentials{Password: key}
)

func TestMain(m *testing.M) {
	name := fmt.Sprintf("dock-libsqltest-%d", time.Now().UnixNano())
	public, _ := PublicKey(key)
	out, err := exec.Command("docker", "run", "-d", "--rm", "--name", name, "-p", "127.0.0.1::8080", "-e", "SQLD_AUTH_JWT_KEY="+public,
		"--entrypoint", "/bin/sqld", image, "--db-path", "/tmp/iku.db", "--http-listen-addr", "0.0.0.0:8080", "--no-welcome").CombinedOutput()
	if err != nil {
		fmt.Fprintf(os.Stderr, "docker run: %v: %s\n", err, out)
		os.Exit(1)
	}
	port, err := exec.Command("docker", "port", name, "8080/tcp").Output()
	if err == nil {
		addr = strings.TrimSpace(strings.SplitN(string(port), "\n", 2)[0])
		for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
			if _, err = New().Check(context.Background(), target(0), owner); err == nil {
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
	return data.Target{ServiceID: id, Database: "main", Dial: func(ctx context.Context) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", addr)
	}}
}

// setUp signs the tokens as the panel does and runs sql as the writer.
func setUp(t *testing.T, e *Engine, id int64, sql ...string) data.Target {
	t.Helper()
	tg := target(id)
	reader, writer, err := e.Logins(owner)
	if err != nil {
		t.Fatal(err)
	}
	tg.Reader, tg.Writer = data.Credentials{User: "dock_reader", Password: reader}, data.Credentials{User: "dock_writer", Password: writer}
	if _, err := e.Setup(t.Context(), tg, owner, tg.Reader, tg.Writer); err != nil {
		t.Fatal(err)
	}
	out, err := e.run(t.Context(), tg, data.RoleWriter, sql...)
	if err != nil {
		t.Fatal(err)
	}
	for i, o := range out {
		if err := o.err(); err != nil {
			t.Fatalf("%s: %v", sql[i], err)
		}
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
	tg := setUp(t, e, 1, "SELECT 1")
	info, err := e.Status(ctx, tg)
	if err != nil || !strings.HasPrefix(info.Version, "libSQL 0.24") {
		t.Fatalf("status %+v, %v", info, err)
	}
	if _, err := e.Check(ctx, tg, data.Credentials{Password: SigningKey("other")}); !errors.Is(err, data.ErrLoginFailed) {
		t.Errorf("another key: %v", err)
	}
	if _, err := e.Check(ctx, tg, data.Credentials{}); !errors.Is(err, data.ErrLoginFailed) || !strings.Contains(err.Error(), "LIBSQL_SIGNING_KEY") {
		t.Errorf("no key: %v", err)
	}
	other, _ := Token(SigningKey("other"), true)
	tg.Reader.Password = other
	if _, err := e.Status(ctx, tg); !errors.Is(err, data.ErrNotSetUp) {
		t.Errorf("a token of another key: %v", err)
	}
}

func TestIntegrationBrowse(t *testing.T) {
	e := New()
	defer e.Close()
	ctx := t.Context()
	tg := setUp(t, e, 2,
		"DROP VIEW IF EXISTS open_orders", "DROP TABLE IF EXISTS items", "DROP TABLE IF EXISTS orders", "DROP TABLE IF EXISTS events",
		"CREATE TABLE orders(id INTEGER PRIMARY KEY, email TEXT NOT NULL, status TEXT, total REAL, doc BLOB, twice INTEGER GENERATED ALWAYS AS (id * 2))",
		"CREATE INDEX orders_status ON orders(status)",
		"CREATE TABLE items(order_id INTEGER REFERENCES orders, sku TEXT, qty, PRIMARY KEY (order_id, sku)) WITHOUT ROWID",
		"CREATE TABLE events(at TEXT, what TEXT)",
		"CREATE VIEW open_orders AS SELECT id, email FROM orders WHERE status = 'open'",
		"INSERT INTO orders(id, email, status, total, doc) VALUES (1, 'ada@example.com', 'open', 249.5, x'00ff'), (2, 'Bob@example.com', NULL, 10, NULL), (3, 'cy@example.com', 'open', NULL, NULL)",
		"INSERT INTO items VALUES (1, 'a', 2), (1, 'b', 'many'), (3, 'a', 1)",
		"INSERT INTO events VALUES ('t1', 'x'), ('t2', 'y'), ('t3', 'z')")

	s, err := e.Schema(ctx, tg, data.Call{}, []apitypes.DataColumnRef{{Schema: "main", Table: "orders", Column: "email"}})
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]apitypes.DataTable{}
	for _, tb := range s.Tables {
		byName[tb.Name] = tb
	}
	orders, items, events, view := byName["orders"], byName["items"], byName["events"], byName["open_orders"]
	if !orders.Editable || len(orders.PrimaryKey) != 1 || orders.Columns[1].Name != "email" || !orders.Columns[1].Sensitive || orders.Columns[1].Nullable || !orders.Columns[5].Generated {
		t.Errorf("orders %+v", orders)
	}
	if len(orders.Indexes) != 1 || !strings.Contains(orders.Indexes[0].Definition, "CREATE INDEX orders_status") {
		t.Errorf("orders' indexes %+v", orders.Indexes)
	}
	if !items.Editable || strings.Join(items.PrimaryKey, ",") != "order_id,sku" || len(items.ForeignKeys) != 1 || items.ForeignKeys[0].RefColumns[0] != "id" {
		t.Errorf("items %+v", items)
	}
	if events.Editable || view.Editable || view.Kind != apitypes.TableKindView {
		t.Errorf("events %+v, view %+v", events, view)
	}

	page, err := e.Page(ctx, tg, data.Call{}, apitypes.DataPageRequest{Table: "main.orders", Order: "-total", Limit: 2, Count: true})
	if err != nil {
		t.Fatal(err)
	}
	got := cells(t, page.Rows)
	if len(got) != 2 || got[0][0] != "1" || got[0][3] != 249.5 || got[0][4] != `\x00ff` || got[1][0] != "2" || page.Next == "" || page.ExactRows == nil || *page.ExactRows != 3 {
		t.Fatalf("first page %v next %q", got, page.Next)
	}
	page, err = e.Page(ctx, tg, data.Call{}, apitypes.DataPageRequest{Table: "main.orders", Order: "-total", Limit: 2, After: page.Next})
	if err != nil {
		t.Fatal(err)
	}
	if got := cells(t, page.Rows); len(got) != 1 || got[0][0] != "3" || got[0][3] != nil || page.Next != "" {
		t.Errorf("second page %v next %q", got, page.Next)
	}

	filtered := func(f ...apitypes.DataFilter) int {
		t.Helper()
		p, err := e.Page(ctx, tg, data.Call{}, apitypes.DataPageRequest{Table: "main.orders", Filters: f})
		if err != nil {
			t.Fatal(err)
		}
		return len(p.Rows)
	}
	if n := filtered(apitypes.DataFilter{Column: "id", Op: apitypes.FilterEq, Value: "2"}); n != 1 {
		t.Errorf("id = 2: %d rows", n)
	}
	if n := filtered(apitypes.DataFilter{Column: "email", Op: apitypes.FilterLike, Value: "b%"}); n != 0 {
		t.Errorf("like is case sensitive: %d rows", n)
	}
	if n := filtered(apitypes.DataFilter{Column: "email", Op: apitypes.FilterILike, Value: "b%"}); n != 1 {
		t.Errorf("ilike: %d rows", n)
	}
	if n := filtered(apitypes.DataFilter{Column: "status", Op: apitypes.FilterIsNull}); n != 1 {
		t.Errorf("is null: %d rows", n)
	}

	masked := data.Call{Masked: true, Sensitive: []apitypes.DataColumnRef{{Schema: "main", Table: "orders", Column: "email"}}}
	page, err = e.Page(ctx, tg, masked, apitypes.DataPageRequest{Table: "main.orders", Limit: 1})
	if err != nil || !strings.Contains(string(page.Rows[0]), data.MaskedCell) || strings.Contains(string(page.Rows[0]), "ada") {
		t.Errorf("masked page %s, %v", page.Rows, err)
	}
	if _, err := e.Page(ctx, tg, masked, apitypes.DataPageRequest{Table: "main.orders", Order: "email"}); !errors.Is(err, data.ErrInvalid) {
		t.Errorf("sort by a masked column: %v", err)
	}
	if _, err := e.Page(ctx, tg, masked, apitypes.DataPageRequest{Table: "main.open_orders"}); !errors.Is(err, data.ErrInvalid) {
		t.Errorf("a view while masked: %v", err)
	}

	// Rowid tables page by rowid, views by offset; mixed types in an
	// untyped column come back as they are.
	page, err = e.Page(ctx, tg, data.Call{}, apitypes.DataPageRequest{Table: "main.events", Limit: 2})
	if err != nil || len(page.Rows) != 2 || page.Next == "" {
		t.Fatalf("events %v, %v", page, err)
	}
	if page, err = e.Page(ctx, tg, data.Call{}, apitypes.DataPageRequest{Table: "main.events", Limit: 2, After: page.Next}); err != nil || len(page.Rows) != 1 || !strings.Contains(string(page.Rows[0]), "t3") {
		t.Errorf("events' second page %s, %v", page.Rows, err)
	}
	if page, err = e.Page(ctx, tg, data.Call{}, apitypes.DataPageRequest{Table: "main.open_orders", Limit: 1}); err != nil || len(page.Rows) != 1 || page.Next == "" {
		t.Errorf("view %v, %v", page, err)
	}
	page, err = e.Page(ctx, tg, data.Call{}, apitypes.DataPageRequest{Table: "main.items"})
	if got := cells(t, page.Rows); err != nil || len(got) != 3 || got[0][2] != "2" || got[1][2] != "many" {
		t.Errorf("items %v, %v", got, err)
	}

	refs, err := e.References(ctx, tg, data.Call{}, apitypes.DataReferencesRequest{Table: "main.orders", Key: map[string]string{"id": "1"}})
	if err != nil || len(refs) != 1 || refs[0].Table != "items" || len(refs[0].Page.Rows) != 2 {
		t.Errorf("references %+v, %v", refs, err)
	}

	// A nullable key pages by rowid; an untyped key is read-only; a
	// column named ROWID isn't the rowid.
	tg = setUp(t, e, 6, "DROP TABLE IF EXISTS pairs", "DROP TABLE IF EXISTS loose", "DROP TABLE IF EXISTS named",
		"CREATE TABLE pairs(a INT, b TEXT, PRIMARY KEY (a, b))", "INSERT INTO pairs VALUES (1, NULL), (1, 'x'), (2, NULL)",
		"CREATE TABLE loose(k PRIMARY KEY, v TEXT)", "CREATE TABLE named(ROWID TEXT, v TEXT)", "INSERT INTO named VALUES ('a', '1'), ('a', '2')")
	var rows int
	for after := ""; ; {
		page, err := e.Page(ctx, tg, data.Call{}, apitypes.DataPageRequest{Table: "main.pairs", Limit: 1, After: after})
		if err != nil {
			t.Fatal(err)
		}
		if rows += len(page.Rows); page.Next == "" {
			break
		}
		after = page.Next
	}
	if rows != 3 {
		t.Errorf("pairs paged %d rows", rows)
	}
	page, err = e.Page(ctx, tg, data.Call{}, apitypes.DataPageRequest{Table: "main.named", Limit: 1})
	if err != nil || page.Next == "" {
		t.Fatal(page, err)
	}
	if page, err = e.Page(ctx, tg, data.Call{}, apitypes.DataPageRequest{Table: "main.named", Limit: 1, After: page.Next}); err != nil || len(page.Rows) != 1 || !strings.Contains(string(page.Rows[0]), `"2"`) {
		t.Errorf("named's second page %s, %v", page.Rows, err)
	}
	if s, err = e.Schema(ctx, tg, data.Call{}, nil); err != nil {
		t.Fatal(err)
	}
	for _, tb := range s.Tables {
		if tb.Name == "loose" && tb.Editable || tb.Name == "pairs" && !tb.Editable {
			t.Errorf("%s editable: %v", tb.Name, tb.Editable)
		}
	}

	// INTEGER PRIMARY KEY DESC isn't the rowid and can hold NULL; a BLOB
	// key is read-only; WITHOUT ROWID in a default isn't the table option.
	tg = setUp(t, e, 7, "DROP TABLE IF EXISTS descend", "DROP TABLE IF EXISTS blobref", "DROP TABLE IF EXISTS blobkey", "DROP TABLE IF EXISTS quoted",
		"CREATE TABLE descend(k INTEGER PRIMARY KEY DESC, v TEXT)", "INSERT INTO descend VALUES (NULL, 'a'), (NULL, 'b')",
		"CREATE TABLE blobkey(k BLOB PRIMARY KEY, v TEXT)", "CREATE TABLE blobref(k REFERENCES blobkey)", "CREATE TABLE quoted(v TEXT DEFAULT 'WITHOUT ROWID')")
	cat, err := e.catalog(ctx, tg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.References(ctx, tg, data.Call{}, apitypes.DataReferencesRequest{Table: "main.blobkey", Key: map[string]string{"k": "42"}}); !errors.Is(err, data.ErrInvalid) {
		t.Errorf("references by a BLOB key: %v", err)
	}
	if cat.byName["descend"].rowid == "" || cat.byName["quoted"].rowid == "" || cat.byName["blobkey"].Editable {
		t.Errorf("descend pages by %v, quoted by %v, blobkey editable %v", cat.byName["descend"].key, cat.byName["quoted"].key, cat.byName["blobkey"].Editable)
	}
	page, err = e.Page(ctx, tg, data.Call{}, apitypes.DataPageRequest{Table: "main.descend", Limit: 1})
	if err != nil || page.Next == "" {
		t.Fatal(page, err)
	}
	if page, err = e.Page(ctx, tg, data.Call{}, apitypes.DataPageRequest{Table: "main.descend", Limit: 1, After: page.Next}); err != nil || len(page.Rows) != 1 {
		t.Errorf("descend's second page %s, %v", page.Rows, err)
	}
}

func TestIntegrationQuery(t *testing.T) {
	e := New()
	defer e.Close()
	ctx := t.Context()
	tg := setUp(t, e, 3, "DROP TABLE IF EXISTS nums", "CREATE TABLE nums(n INTEGER PRIMARY KEY, label TEXT)",
		"WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM c WHERE x < 50) INSERT INTO nums SELECT x, 'n' || x FROM c")
	query := func(sql string, limit int) ([]apitypes.DataQueryFrame, data.QueryStats) {
		t.Helper()
		var frames []apitypes.DataQueryFrame
		stats, err := e.Query(ctx, tg, data.Call{}, apitypes.DataQueryRequest{SQL: sql, Limit: limit}, func(f apitypes.DataQueryFrame) error {
			frames = append(frames, f)
			return nil
		})
		if err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return frames, stats
	}
	frames, stats := query("SELECT n, label, n / 2.0 AS half FROM nums ORDER BY n -- the numbers\n;", 10)
	last := frames[len(frames)-1]
	if frames[0].Type != apitypes.FrameHeader || frames[0].Columns[0].TypeName != "integer" || frames[0].Columns[2].TypeName != "float" ||
		last.Type != apitypes.FrameEnd || !last.Truncated || last.RowCount != 10 || stats.Rows != 10 || last.Command != "SELECT 10" {
		t.Errorf("frames %+v", frames)
	}
	if got := cells(t, frames[1].Rows); got[0][0] != "1" || got[0][1] != "n1" || got[0][2] != 0.5 {
		t.Errorf("rows %v", got)
	}
	frames, _ = query("PRAGMA table_info(nums)", 0)
	if frames[len(frames)-1].Type != apitypes.FrameEnd || frames[len(frames)-1].RowCount != 2 {
		t.Errorf("pragma %+v", frames)
	}
	frames, stats = query("SELECT * FROM missing", 0)
	if len(frames) != 1 || frames[0].Type != apitypes.FrameError || !strings.Contains(frames[0].Error.Message, "no such table") || stats.Outcome != apitypes.OutcomeError {
		t.Errorf("error %+v", frames)
	}
	if _, err := e.Query(ctx, tg, data.Call{}, apitypes.DataQueryRequest{SQL: "DELETE FROM nums"}, func(apitypes.DataQueryFrame) error { return nil }); !errors.Is(err, data.ErrInvalid) {
		t.Errorf("a write: %v", err)
	}
	// The read-only token is the limit, whatever the statement says.
	out, err := e.run(ctx, tg, data.RoleReader, "WITH x AS (SELECT 1) DELETE FROM nums")
	if _, denied := errors.AsType[*errDenied](err); !denied && (err != nil || out[0].err() == nil) {
		t.Errorf("the reader wrote: %v", err)
	}
}

func TestIntegrationCommit(t *testing.T) {
	e := New()
	defer e.Close()
	ctx := t.Context()
	tg := setUp(t, e, 4, "DROP TABLE IF EXISTS notes", "CREATE TABLE notes(id INTEGER PRIMARY KEY, body TEXT, n, data BLOB)",
		"INSERT INTO notes VALUES (1, 'one', 5, NULL), (2, 'two', 'x', x'01')")
	str := func(s string) *string { return &s }
	changes := []apitypes.DataChange{
		{Op: apitypes.DataChangeUpdate, Table: "main.notes", Key: map[string]string{"id": "1"}, Old: map[string]*string{"body": str("one"), "n": str("5")}, New: map[string]*string{"body": str("it's one"), "n": str("6")}},
		{Op: apitypes.DataChangeInsert, Table: "main.notes", New: map[string]*string{"body": nil, "data": str(`\xcafe`)}},
		{Op: apitypes.DataChangeDelete, Table: "main.notes", Key: map[string]string{"id": "2"}, Old: map[string]*string{"data": str(`\x01`)}},
	}
	sql, err := e.Render(ctx, tg, changes)
	if err != nil || !strings.Contains(sql, `UPDATE "main"."notes" SET "body" = 'it''s one', "n" = 6 WHERE "id" = 1 AND "body" IS 'one' COLLATE BINARY AND "n" IS 5 COLLATE BINARY`) {
		t.Fatalf("render %s, %v", sql, err)
	}
	res, err := e.Commit(ctx, tg, data.Call{}, changes)
	if err != nil || len(res.Conflicts) > 0 || len(res.RowsAffected) != 3 {
		t.Fatalf("commit %+v, %v", res, err)
	}
	page, err := e.Page(ctx, tg, data.Call{}, apitypes.DataPageRequest{Table: "main.notes"})
	if got := cells(t, page.Rows); err != nil || len(got) != 2 || got[0][1] != "it's one" || got[0][2] != "6" || got[1][3] != `\xcafe` {
		t.Fatalf("after commit %v, %v", got, err)
	}

	stale := []apitypes.DataChange{
		{Op: apitypes.DataChangeInsert, Table: "main.notes", New: map[string]*string{"body": str("kept out")}},
		{Op: apitypes.DataChangeUpdate, Table: "main.notes", Key: map[string]string{"id": "1"}, Old: map[string]*string{"body": str("one")}, New: map[string]*string{"body": str("lost")}},
		{Op: apitypes.DataChangeDelete, Table: "main.notes", Key: map[string]string{"id": "9"}},
	}
	res, err = e.Commit(ctx, tg, data.Call{}, stale)
	if err != nil || len(res.Conflicts) != 2 || res.Conflicts[0].Reason != apitypes.ConflictChanged || *res.Conflicts[0].Current["body"] != "it's one" || res.Conflicts[1].Reason != apitypes.ConflictMissing {
		t.Fatalf("conflicts %+v, %v", res, err)
	}
	if page, _ := e.Page(ctx, tg, data.Call{}, apitypes.DataPageRequest{Table: "main.notes"}); len(page.Rows) != 2 {
		t.Errorf("a conflict kept %d rows", len(page.Rows))
	}
	res, err = e.Commit(ctx, tg, data.Call{}, []apitypes.DataChange{{Op: apitypes.DataChangeInsert, Table: "main.notes", New: map[string]*string{"id": str("1")}}})
	if err != nil || len(res.Conflicts) != 1 || res.Conflicts[0].Reason != apitypes.ConflictFailed {
		t.Errorf("a failing insert %+v, %v", res, err)
	}

	// A statement that ends the transaction stops the run, an insert a
	// constraint skips is a failure, and old values match exactly.
	tg = setUp(t, e, 5, "DROP TABLE IF EXISTS tags", "CREATE TABLE tags(id INTEGER PRIMARY KEY, name TEXT COLLATE NOCASE UNIQUE ON CONFLICT ROLLBACK, code TEXT UNIQUE ON CONFLICT IGNORE)",
		"INSERT INTO tags VALUES (1, 'alice', 'a')")
	for _, run := range [][]apitypes.DataChange{
		{{Op: apitypes.DataChangeInsert, Table: "main.tags", New: map[string]*string{"name": str("Alice")}}, {Op: apitypes.DataChangeInsert, Table: "main.tags", New: map[string]*string{"name": str("after")}}},
		{{Op: apitypes.DataChangeInsert, Table: "main.tags", New: map[string]*string{"name": str("bob"), "code": str("a")}}},
		{{Op: apitypes.DataChangeUpdate, Table: "main.tags", Key: map[string]string{"id": "1"}, Old: map[string]*string{"name": str("Alice")}, New: map[string]*string{"name": str("carol")}}},
	} {
		res, err := e.Commit(ctx, tg, data.Call{}, run)
		if err != nil || len(res.Conflicts) != 1 {
			t.Errorf("%+v: %+v, %v", run, res, err)
		}
	}
	if page, _ := e.Page(ctx, tg, data.Call{}, apitypes.DataPageRequest{Table: "main.tags"}); len(page.Rows) != 1 || !strings.Contains(string(page.Rows[0]), `"alice"`) {
		t.Errorf("tags after conflicts: %s", page.Rows)
	}

	// Old values of generated columns aren't matched or read back.
	tg = setUp(t, e, 8, "DROP TABLE IF EXISTS people", "CREATE TABLE people(id INTEGER PRIMARY KEY, email TEXT, v TEXT, g TEXT GENERATED ALWAYS AS (email))",
		"INSERT INTO people(id, email, v) VALUES (1, 'ada@example.com', 'a')")
	update := func(old string) apitypes.DataChange {
		return apitypes.DataChange{Op: apitypes.DataChangeUpdate, Table: "main.people", Key: map[string]string{"id": "1"}, Old: map[string]*string{"v": str(old), "g": str("a guess")}, New: map[string]*string{"v": str("b")}}
	}
	if res, err := e.Commit(ctx, tg, data.Call{}, []apitypes.DataChange{update("a")}); err != nil || len(res.Conflicts) > 0 {
		t.Errorf("update with a generated old value: %+v, %v", res, err)
	}
	res, err = e.Commit(ctx, tg, data.Call{}, []apitypes.DataChange{update("a")})
	if err != nil || len(res.Conflicts) != 1 || res.Conflicts[0].Current["v"] == nil || res.Conflicts[0].Current["g"] != nil {
		t.Errorf("stale update: %+v, %v", res, err)
	}
}
