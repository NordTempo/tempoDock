//go:build integration

package pg

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/data"
)

// The integration tests share one postgres:17-alpine container, started by
// TestMain on a random loopback port and removed afterwards. Run with
// `go test -tags integration ./internal/data/pg`.

const (
	ownerPassword  = "owner-pw"
	readerPassword = "reader-pw"
	writerPassword = "writer-pw"
	// monitorPassword is the monitor's, which setup creates.
	monitorPassword = "monitor-pw"
)

var pgAddr, pgName string

func TestMain(m *testing.M) {
	name := "dock-pgtest-" + rand.Text()
	out, err := exec.Command("docker", "run", "-d", "--rm", "--name", name,
		"-e", "POSTGRES_PASSWORD="+ownerPassword, "-p", "127.0.0.1::5432", "postgres:17-alpine",
		"postgres", "-c", "shared_preload_libraries=pg_stat_statements").CombinedOutput()
	if err != nil {
		fmt.Fprintf(os.Stderr, "start postgres: %v: %s\n", err, out)
		os.Exit(1)
	}
	code := func() int {
		defer func() { _ = exec.Command("docker", "rm", "-fv", name).Run() }()
		out, err := exec.Command("docker", "port", name, "5432/tcp").Output()
		if err != nil {
			fmt.Fprintf(os.Stderr, "docker port: %v\n", err)
			return 1
		}
		pgAddr, pgName = strings.TrimSpace(strings.SplitN(string(out), "\n", 2)[0]), name
		if err := seed(); err != nil {
			fmt.Fprintf(os.Stderr, "seed: %v\n", err)
			return 1
		}
		return m.Run()
	}()
	os.Exit(code)
}

func dial(ctx context.Context) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, "tcp", pgAddr)
}

func target(id int64) data.Target {
	return data.Target{
		ServiceID: id,
		Dial:      dial,
		Database:  "postgres",
		Reader:    data.Credentials{User: string(data.RoleReader), Password: readerPassword},
		Writer:    data.Credentials{User: string(data.RoleWriter), Password: writerPassword},
		Monitor:   data.Credentials{User: string(data.RoleMonitor), Password: monitorPassword},
	}
}

var owner = data.Credentials{User: "postgres", Password: ownerPassword}

// connect opens one uncached connection as cred, with Dock's settings.
func connect(ctx context.Context, t data.Target, cred data.Credentials) (*pgx.Conn, error) {
	return New().connect(ctx, t, cred)
}

const seedSQL = `
CREATE TYPE mood AS ENUM ('happy', 'sad');
CREATE TABLE customers (id int PRIMARY KEY, name text NOT NULL, email text, password_hash text);
CREATE TABLE items (
  id int PRIMARY KEY,
  name text,
  qty int2 NOT NULL DEFAULT 0,
  big int8,
  price numeric(10,2),
  ratio float8,
  ok bool,
  uid uuid,
  doc jsonb,
  j json,
  at timestamptz,
  raw bytea,
  tags text[],
  nums int4[],
  m mood,
  total numeric GENERATED ALWAYS AS (price * qty) STORED,
  customer_id int REFERENCES customers (id),
  CHECK (qty >= 0)
);
COMMENT ON TABLE items IS 'things';
CREATE INDEX items_name ON items (name);
INSERT INTO customers SELECT g, 'c' || g, 'c' || g || '@x.io', 'hash' || g FROM generate_series(1, 5) g;
INSERT INTO items (id, name, qty, big, price, ratio, ok, uid, doc, j, at, raw, tags, nums, m, customer_id)
SELECT g,
  CASE WHEN g % 10 = 0 THEN NULL ELSE 'item ' || lpad(g::text, 3, '0') END,
  g % 7, g * 10000000000, g * 1.25, g / 4.0, g % 2 = 0,
  ('00000000-0000-0000-0000-' || lpad(g::text, 12, '0'))::uuid,
  jsonb_build_object('n', g, 'even', g % 2 = 0), json_build_object('n', g),
  timestamptz '2026-01-01 00:00:00+00' + g * interval '1 hour',
  decode(lpad(to_hex(g), 4, '0'), 'hex'),
  ARRAY['t' || g, 'all'], ARRAY[g, g + 1],
  CASE WHEN g % 2 = 0 THEN 'happy' ELSE 'sad' END::mood,
  1 + g % 5
FROM generate_series(1, 250) g;
UPDATE items SET ratio = 'NaN' WHERE id = 3;
CREATE TABLE nokey (a int, b text);
INSERT INTO nokey SELECT g, 'x' FROM generate_series(1, 30) g;
CREATE VIEW cheap AS SELECT id, name FROM items WHERE price < 10;
CREATE TABLE notes (id int PRIMARY KEY, body text);
INSERT INTO notes VALUES (1, repeat('é', 6000));
CREATE EXTENSION pg_stat_statements;
ANALYZE;
`

// seed waits for the server, loads the test data as the owner and sets up
// Dock's roles.
func seed() error {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	t := target(0)
	for {
		pg, err := connect(ctx, t, owner)
		if err == nil {
			err = simpleExec(ctx, pg, seedSQL)
			_ = pg.Close(ctx)
			if err != nil {
				return err
			}
			break
		}
		if ctx.Err() != nil {
			return err
		}
		time.Sleep(200 * time.Millisecond)
	}
	e := New()
	defer e.Close()
	_, err := e.Setup(ctx, t, owner, t.Reader, t.Writer)
	return err
}

func newEngine(t *testing.T) *Engine {
	e := New()
	t.Cleanup(e.Close)
	return e
}

func ctxT(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestSetupStatusAndRoles(t *testing.T) {
	ctx := ctxT(t)
	e := newEngine(t)
	tg := target(1)

	info, err := e.Status(ctx, tg)
	if err != nil {
		t.Fatal(err)
	}
	if info.VersionNum < 170000 || !strings.HasPrefix(info.Version, "17") {
		t.Fatalf("version %+v", info)
	}

	if _, err := e.Setup(ctx, tg, data.Credentials{User: "postgres", Password: "wrong"}, tg.Reader, tg.Writer); !errors.Is(err, data.ErrLoginFailed) {
		t.Fatalf("wrong owner password: %v", err)
	}

	bad := tg
	bad.ServiceID = 2
	bad.Reader.Password = "nope"
	if _, err := e.Status(ctx, bad); !errors.Is(err, data.ErrNotSetUp) {
		t.Fatalf("wrong reader password: %v", err)
	}

	// The roles can't escape their grants.
	reader, err := connect(ctx, tg, tg.Reader)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close(ctx) }()
	if _, err := reader.Exec(ctx, "INSERT INTO nokey VALUES (1, 'x')"); err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("reader insert: %v", err)
	}
	writer, err := connect(ctx, tg, tg.Writer)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Close(ctx) }()
	for _, ddl := range []string{"DROP TABLE nokey", "CREATE TABLE evil (a int)", "TRUNCATE nokey"} {
		if _, err := writer.Exec(ctx, ddl); err == nil {
			t.Fatalf("writer ran %q", ddl)
		}
	}

	// Rotating changes the passwords; setup is idempotent.
	rot := tg
	rot.Reader.Password, rot.Writer.Password = "rotated-r", "rotated-w"
	if _, err := e.Setup(ctx, rot, owner, rot.Reader, rot.Writer); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Status(ctx, tg); !errors.Is(err, data.ErrNotSetUp) {
		t.Fatalf("old password after rotation: %v", err)
	}
	if _, err := e.Status(ctx, rot); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Setup(ctx, tg, owner, tg.Reader, tg.Writer); err != nil {
		t.Fatal(err)
	}
}

func TestSchema(t *testing.T) {
	ctx := ctxT(t)
	e := newEngine(t)
	s, err := e.Schema(ctx, target(1), data.Call{Actor: "test"}, []apitypes.DataColumnRef{{Schema: "public", Table: "customers", Column: "password_hash"}})
	if err != nil {
		t.Fatal(err)
	}
	tables := map[string]apitypes.DataTable{}
	for _, tb := range s.Tables {
		tables[tb.Schema+"."+tb.Name] = tb
	}
	items := tables["public.items"]
	if !items.Editable || items.Kind != apitypes.TableKindTable || items.Comment != "things" || items.EstimatedRows != 250 {
		t.Fatalf("items: %+v", items)
	}
	cols := map[string]apitypes.DataColumn{}
	for _, c := range items.Columns {
		cols[c.Name] = c
	}
	if c := cols["price"]; c.Type != "numeric(10,2)" || c.TypeName != "numeric" || !c.Nullable {
		t.Fatalf("price: %+v", c)
	}
	if c := cols["qty"]; c.TypeName != "int2" || c.Nullable || c.Default != "0" {
		t.Fatalf("qty: %+v", c)
	}
	if c := cols["tags"]; c.TypeName != "_text" {
		t.Fatalf("tags: %+v", c)
	}
	if c := cols["m"]; c.TypeName != "mood" {
		t.Fatalf("m: %+v", c)
	}
	if !cols["total"].Generated {
		t.Fatal("total should be generated")
	}
	if len(items.ForeignKeys) != 1 || items.ForeignKeys[0].RefTable != "customers" || items.ForeignKeys[0].Columns[0] != "customer_id" {
		t.Fatalf("fks: %+v", items.ForeignKeys)
	}
	if len(items.PrimaryKey) != 1 || items.PrimaryKey[0] != "id" || len(items.Indexes) != 2 || len(items.Constraints) != 1 {
		t.Fatalf("keys: %+v %+v %+v", items.PrimaryKey, items.Indexes, items.Constraints)
	}
	if tables["public.nokey"].Editable || tables["public.cheap"].Editable || tables["public.cheap"].Kind != apitypes.TableKindView {
		t.Fatal("nokey and cheap aren't editable")
	}
	for _, c := range tables["public.customers"].Columns {
		if c.Sensitive != (c.Name == "password_hash") {
			t.Fatalf("sensitive mark on %s", c.Name)
		}
	}
}

// TestSchemaCountsUnanalysed: never-analysed tables get an exact count,
// smallest first, at most maxExactCounts per catalog read and only when
// it finishes within the count timeout. It uses its own database so the
// shared one stays analysed.
//
// Nothing here depends on how fast the database is: counts that must
// finish get a generous timeout, and the one that must time out waits on
// a policy that sleeps for longer than its timeout.
func TestSchemaCountsUnanalysed(t *testing.T) {
	ctx := ctxT(t)
	ownerConn, err := connect(ctx, target(0), owner)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ownerConn.Close(ctx) }()
	// Left by an earlier run of this test binary (-count).
	if err := simpleExec(ctx, ownerConn, "DROP DATABASE IF EXISTS counts WITH (FORCE)"); err != nil {
		t.Fatal(err)
	}
	if err := simpleExec(ctx, ownerConn, "CREATE DATABASE counts"); err != nil {
		t.Fatal(err)
	}
	tg := target(40)
	tg.Database = "counts"
	trips, _ := countTrips(&tg)
	// Grants are per database; the owner's tables created after setup are
	// readable through default privileges.
	if _, err := newEngine(t).Setup(ctx, tg, owner, tg.Reader, tg.Writer); err != nil {
		t.Fatal(err)
	}
	cn, err := connect(ctx, tg, owner)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cn.Close(ctx) }()
	// No autovacuum, so reltuples stays -1.
	const create = "CREATE TABLE %s (id int) WITH (autovacuum_enabled = off); INSERT INTO %[1]s SELECT generate_series(1, %d)"
	if err := simpleExec(ctx, cn, fmt.Sprintf(create, "a1", 1)+";"+fmt.Sprintf(create, "a2", 2)+";"+fmt.Sprintf(create, "big", 300_000)); err != nil {
		t.Fatal(err)
	}

	schema := func(e *Engine) map[string]apitypes.DataTable {
		t.Helper()
		e.Forget(tg.ServiceID)
		s, err := e.Schema(ctx, tg, data.Call{Actor: "test"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]apitypes.DataTable{}
		for _, tb := range s.Tables {
			if tb.EstimatedRows != -1 {
				t.Fatalf("%s was analysed: %d", tb.Name, tb.EstimatedRows)
			}
			out[tb.Name] = tb
		}
		return out
	}
	exact := func(tb apitypes.DataTable) int64 {
		if tb.ExactRows == nil {
			return -1
		}
		return *tb.ExactRows
	}

	// readCounts reads the schema on a used connection: its counts by
	// table, and its trips.
	readCounts := func(e *Engine) (map[string]int64, int64) {
		t.Helper()
		e.Forget(tg.ServiceID)
		used, err := e.acquire(ctx, tg, data.RoleReader)
		if err != nil {
			t.Fatal(err)
		}
		e.release(used)
		before := trips.Load()
		s, err := e.Schema(ctx, tg, data.Call{Actor: "test"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		n, got := trips.Load()-before, map[string]int64{}
		for _, tb := range s.Tables {
			got[tb.Name] = exact(tb)
		}
		return got, n
	}

	// Counting big's 300,000 rows within the production timeout depends on
	// the machine; that it is counted at all is what's tested here.
	e := newEngine(t)
	e.countTimeout = 10 * time.Second
	got := schema(e)
	if exact(got["a1"]) != 1 || exact(got["a2"]) != 2 || exact(got["big"]) != 300_000 {
		t.Fatalf("counts: a1 %d, a2 %d, big %d", exact(got["a1"]), exact(got["a2"]), exact(got["big"]))
	}
	// The read that counted still works: a page right after it.
	if page, err := e.Page(ctx, tg, data.Call{}, apitypes.DataPageRequest{Table: "public.a2"}); err != nil || len(page.Rows) != 2 {
		t.Fatalf("page after counting: %+v %v", page, err)
	}

	// A count over the timeout stays unknown, and the read goes on. Every
	// read of big now sleeps first (the policy's subquery runs once per
	// query), so its count outlasts the production timeout on any
	// machine. That timeout also bounds the ROLLBACK TO SAVEPOINT that
	// ends the count: a 1 ms one failed that statement, and the read,
	// whenever the backend stalled for a millisecond.
	if err := simpleExec(ctx, cn, "ALTER TABLE big ENABLE ROW LEVEL SECURITY; CREATE POLICY slow ON big USING ((SELECT true FROM pg_sleep(0.5)))"); err != nil {
		t.Fatal(err)
	}
	slow := newEngine(t)
	if got := schema(slow); exact(got["big"]) != -1 || len(got) != 3 {
		t.Fatalf("with a count over the timeout: big %d, %d tables", exact(got["big"]), len(got))
	}
	// Past maxExactCounts, the largest tables stay unknown.
	if err := simpleExec(ctx, cn, fmt.Sprintf(create, "a3", 3)+";"+fmt.Sprintf(create, "a4", 4)); err != nil {
		t.Fatal(err)
	}
	got = schema(e)
	if exact(got["big"]) != -1 || exact(got["a4"]) != 4 || exact(got["a1"]) != 1 {
		t.Fatalf("over the cap: a1 %d, a4 %d, big %d", exact(got["a1"]), exact(got["a4"]), exact(got["big"]))
	}
	// BEGIN, the catalog, the four counts together and ROLLBACK.
	if got, n := readCounts(e); n != 4 || got["a1"] != 1 || got["a2"] != 2 || got["a3"] != 3 || got["a4"] != 4 {
		t.Fatalf("four counts: %v in %d trips, want 4", got, n)
	}

	// Each count has the timeout to itself: a slow one, whichever its
	// place, and an unreadable one stay unknown, and the others are
	// counted. All four have one size, so they are counted by name.
	second := newEngine(t)
	second.countTimeout = time.Second
	for _, name := range []string{"a1", "a2", "a4"} {
		if err := simpleExec(ctx, cn, fmt.Sprintf("ALTER TABLE %s ENABLE ROW LEVEL SECURITY; CREATE POLICY slow ON %[1]s USING ((SELECT true FROM pg_sleep(5)))", name)); err != nil {
			t.Fatal(err)
		}
		got, n := readCounts(second)
		for i, other := range []string{"a1", "a2", "a3", "a4"} {
			if want := int64(i + 1); other == name && got[other] != -1 || other != name && got[other] != want {
				t.Errorf("%s slow: %v", name, got)
			}
		}
		if n != 4 {
			t.Errorf("%s slow: %d trips, want 4", name, n)
		}
		if err := simpleExec(ctx, cn, fmt.Sprintf("DROP POLICY slow ON %s; ALTER TABLE %[1]s DISABLE ROW LEVEL SECURITY", name)); err != nil {
			t.Fatal(err)
		}
	}
	// Three counts that take 0.4 s each are over the timeout together.
	for _, name := range []string{"a1", "a2", "a3"} {
		if err := simpleExec(ctx, cn, fmt.Sprintf("ALTER TABLE %s ENABLE ROW LEVEL SECURITY; CREATE POLICY slowish ON %[1]s USING ((SELECT true FROM pg_sleep(0.4)))", name)); err != nil {
			t.Fatal(err)
		}
	}
	if got, _ := readCounts(second); got["a1"] != 1 || got["a2"] != 2 || got["a3"] != 3 || got["a4"] != 4 {
		t.Errorf("counts within the timeout one by one: %v", got)
	}

	// Row-level security hides rows from the reader's count, too.
	if err := simpleExec(ctx, cn, "DROP POLICY slowish ON a1; REVOKE SELECT ON a2 FROM dock_reader"); err != nil {
		t.Fatal(err)
	}
	if got, _ := readCounts(second); got["a1"] != 0 || got["a2"] != -1 || got["a3"] != 3 || got["a4"] != 4 {
		t.Errorf("a1's rows hidden, a2 not readable: %v", got)
	}

	// Analysed tables keep their estimate and get no count.
	main, err := e.Schema(ctx, target(1), data.Call{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tb := range main.Tables {
		if tb.Name == "items" && (tb.ExactRows != nil || tb.EstimatedRows != 250) {
			t.Fatalf("analysed items: %+v", tb)
		}
	}
}

// TestCountUnanalysedKeepsTheTransaction: a table gone since the catalog
// was read stays unknown, the read's own statement timeout is back after
// the counts, and a canceled read stops at once.
func TestCountUnanalysedKeepsTheTransaction(t *testing.T) {
	ctx := ctxT(t)
	tg := target(75)
	e := newEngine(t)
	table := func(name string) apitypes.DataTable {
		return apitypes.DataTable{Schema: "public", Name: name, Kind: apitypes.TableKindTable, EstimatedRows: -1}
	}
	if err := e.read(ctx, tg, data.RoleReader, data.Call{}, 7*time.Second, func(cn *conn) error {
		cat := &catalog{tables: []apitypes.DataTable{table("customers"), table("gone"), table("nokey")}}
		if err := e.countUnanalysed(ctx, cn, cat); err != nil {
			return err
		}
		if c, n := cat.tables[0].ExactRows, cat.tables[2].ExactRows; c == nil || *c != 5 || cat.tables[1].ExactRows != nil || n == nil || *n != 30 {
			t.Errorf("counts around a dropped table: %+v", cat.tables)
		}
		var timeout string
		if err := cn.Conn.QueryRow(ctx, "SHOW statement_timeout").Scan(&timeout); err != nil || timeout != "7s" {
			t.Errorf("statement timeout after the counts: %q %v", timeout, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	ownerExec(t, ctx, `CREATE TABLE slow_count (id int); ALTER TABLE slow_count ENABLE ROW LEVEL SECURITY;
CREATE POLICY slow ON slow_count USING ((SELECT true FROM pg_sleep(20))); INSERT INTO slow_count VALUES (1)`)
	t.Cleanup(func() {
		ownerExec(t, context.Background(), "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE usename = 'dock_reader' AND query LIKE '%slow_count%'; DROP TABLE slow_count")
	})
	e.countTimeout = 20 * time.Second
	canceled, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := e.read(canceled, tg, data.RoleReader, data.Call{}, time.Minute, func(cn *conn) error {
		return e.countUnanalysed(canceled, cn, &catalog{tables: []apitypes.DataTable{table("slow_count"), table("slow_count"), table("slow_count")}})
	})
	if took := time.Since(start); !errors.Is(err, context.DeadlineExceeded) || took > 5*time.Second {
		t.Errorf("canceled: %v after %s", err, took)
	}
}

// A table read by its name is what the whole catalog has for it, whatever
// it is called and whichever kind it is, with every foreign key that
// references it.
func TestTablesMatchTheCatalog(t *testing.T) {
	ctx := ctxT(t)
	ownerExec(t, ctx, `CREATE SCHEMA "a.b"; CREATE SCHEMA a;
CREATE TABLE "a.b".c (id int PRIMARY KEY); COMMENT ON TABLE "a.b".c IS 'dotted'; COMMENT ON COLUMN "a.b".c.id IS 'its key';
CREATE TABLE a."b.c" (id int PRIMARY KEY, "Up" int REFERENCES "a.b".c, self int REFERENCES a."b.c");
CREATE TABLE a."Mixed Case" (id int, day date, "q""uote" int REFERENCES "a.b".c, PRIMARY KEY (id, day)) PARTITION BY RANGE (day);
CREATE TABLE a.mixed_26 PARTITION OF a."Mixed Case" FOR VALUES FROM ('2026-01-01') TO ('2027-01-01');
CREATE VIEW a.seen AS SELECT id FROM a."b.c"; CREATE MATERIALIZED VIEW a.kept AS SELECT id FROM a."b.c"`)
	t.Cleanup(func() { ownerExec(t, context.Background(), `DROP SCHEMA a, "a.b" CASCADE`) })

	tg := target(70)
	read := func(fn func(e *Engine, cn *conn) (*catalog, error)) *catalog {
		t.Helper()
		e := newEngine(t)
		var cat *catalog
		if err := e.read(ctx, tg, data.RoleReader, data.Call{}, time.Minute, func(cn *conn) (err error) {
			cat, err = fn(e, cn)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return cat
	}
	describe := func(cat *catalog, name string) string {
		t.Helper()
		tm, err := cat.table(name)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		tb := *tm.DataTable
		tb.ExactRows = nil
		var refs []string
		for _, in := range cat.incoming[tableKey(tb.Schema, tb.Name)] {
			refs = append(refs, fmt.Sprintf("%s.%s%v %+v", in.from.Schema, in.from.Name, in.from.key, in.fk))
		}
		doc, err := json.Marshal(tb)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%s\nkey %v %v\nreferenced by %q", doc, tm.key, tm.sysKey, refs)
	}
	all := read(func(e *Engine, cn *conn) (*catalog, error) { return e.catalog(ctx, tg, cn) })
	for _, tb := range all.tables {
		name := tb.Schema + "." + tb.Name
		one := read(func(e *Engine, cn *conn) (*catalog, error) { return e.tables(ctx, tg, cn, true, name) })
		if got, want := describe(one, name), describe(all, name); got != want {
			t.Errorf("%s\n got %s\nwant %s", name, got, want)
		}
	}
	if _, err := all.table("a.mixed_26"); !errors.Is(err, data.ErrNoTable) {
		t.Fatalf("a partition is listed: %v", err)
	}

	e := newEngine(t)
	for _, name := range []string{"items", "public.nope", "a.mixed_26", "public.a\x00b", "public.\xff", "public." + strings.Repeat("x", 100), "pg_catalog.pg_class"} {
		if _, err := e.Page(ctx, tg, data.Call{}, apitypes.DataPageRequest{Table: name}); !errors.Is(err, data.ErrNoTable) {
			t.Errorf("page of %q: %v", name, err)
		}
	}
}

// Pages, edit checks and references read the catalog of the tables they
// name and nothing else: a database's other tables neither cost them time
// nor make them wait for a lock. What they read is kept for the next call,
// and the whole catalog takes its place.
func TestTableCallsReadOnlyTheirTables(t *testing.T) {
	ctx := ctxT(t)
	ownerExec(t, ctx, "CREATE TABLE busy (id int PRIMARY KEY)")
	t.Cleanup(func() { ownerExec(t, context.Background(), "DROP TABLE busy") })
	pg, err := connect(ctx, target(0), owner)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pg.Close(ctx) }()
	if err := simpleExec(ctx, pg, "BEGIN; LOCK TABLE busy IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}

	e := newEngine(t)
	tg := target(71)
	key := map[string]string{"id": "1"}
	calls := []struct {
		name string
		run  func() error
		read []string
	}{
		{"page", func() error {
			_, err := e.Page(ctx, tg, data.Call{}, apitypes.DataPageRequest{Table: "public.customers"})
			return err
		}, []string{"customers"}},
		{"edit check", func() error {
			_, err := e.Render(ctx, tg, []apitypes.DataChange{
				{Op: apitypes.DataChangeDelete, Table: "public.notes", Key: key},
				{Op: apitypes.DataChangeDelete, Table: "public.notes", Key: key},
			})
			return err
		}, []string{"notes"}},
		{"references", func() error {
			_, err := e.References(ctx, tg, data.Call{}, apitypes.DataReferencesRequest{Table: "public.customers", Key: key})
			return err
		}, []string{"customers", "items"}},
	}
	for _, c := range calls {
		e.Forget(tg.ServiceID)
		if err := c.run(); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		kept := maps.Clone(e.schemas[tg.ServiceID])
		if len(kept) != 1 {
			t.Fatalf("%s: %d reads kept", c.name, len(kept))
		}
		for s, cat := range kept {
			var read []string
			for _, tb := range cat.tables {
				read = append(read, tb.Name)
			}
			if !slices.Equal(read, c.read) {
				t.Errorf("%s read the catalog of %v, want %v", c.name, read, c.read)
			}
			if err := c.run(); err != nil || e.schemas[tg.ServiceID][s] != cat {
				t.Errorf("%s again: read the catalog again, %v", c.name, err)
			}
		}
	}

	// Several tables together aren't kept: there is no end of such sets.
	e.Forget(tg.ServiceID)
	if _, err := e.Render(ctx, tg, []apitypes.DataChange{
		{Op: apitypes.DataChangeDelete, Table: "public.notes", Key: key},
		{Op: apitypes.DataChangeDelete, Table: "public.customers", Key: key},
	}); err != nil || len(e.schemas[tg.ServiceID]) != 0 {
		t.Errorf("edit check of two tables: %d reads kept, %v", len(e.schemas[tg.ServiceID]), err)
	}

	if err := simpleExec(ctx, pg, "ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Schema(ctx, tg, data.Call{}, nil); err != nil {
		t.Fatal(err)
	}
	if err := calls[0].run(); err != nil || len(e.schemas[tg.ServiceID]) != 1 {
		t.Fatalf("page after the schema: %d reads kept, %v", len(e.schemas[tg.ServiceID]), err)
	}

	// Expired reads go when the next one is kept.
	e.Forget(tg.ServiceID)
	e.schemaTTL = 0
	for _, c := range calls {
		if err := c.run(); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(e.schemas[tg.ServiceID]); n != 1 {
		t.Fatalf("%d reads kept, want the newest", n)
	}
}

// allRows pages through a table and returns every row, decoded.
func allRows(t *testing.T, e *Engine, req apitypes.DataPageRequest) [][]any {
	t.Helper()
	var out [][]any
	for i := 0; ; i++ {
		page, err := e.Page(ctxT(t), target(1), data.Call{}, req)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range page.Rows {
			var row []any
			if err := json.Unmarshal(r, &row); err != nil {
				t.Fatalf("row %s: %v", r, err)
			}
			out = append(out, row)
		}
		if page.Next == "" {
			return out
		}
		if i > 100 {
			t.Fatal("too many pages")
		}
		req.After = page.Next
	}
}

func TestPageKeyset(t *testing.T) {
	e := newEngine(t)
	rows := allRows(t, e, apitypes.DataPageRequest{Table: "public.items", Limit: 100})
	if len(rows) != 250 {
		t.Fatalf("got %d rows", len(rows))
	}
	for i, r := range rows {
		if r[0].(float64) != float64(i+1) {
			t.Fatalf("row %d has id %v", i, r[0])
		}
	}

	for _, order := range []string{"name", "-name", "-qty", "ratio"} {
		rows := allRows(t, e, apitypes.DataPageRequest{Table: "public.items", Order: order, Limit: 40})
		seen := map[float64]bool{}
		for _, r := range rows {
			seen[r[0].(float64)] = true
		}
		if len(rows) != 250 || len(seen) != 250 {
			t.Fatalf("order %s: %d rows, %d distinct", order, len(rows), len(seen))
		}
		if order == "name" && rows[249][1] != nil || order == "-name" && rows[0][1] != nil {
			t.Fatalf("order %s: nulls in the wrong place", order)
		}
	}

	if n := len(allRows(t, e, apitypes.DataPageRequest{Table: "public.nokey", Limit: 7})); n != 30 {
		t.Fatalf("nokey by ctid: %d rows", n)
	}
	if n := len(allRows(t, e, apitypes.DataPageRequest{Table: "public.cheap", Order: "id", Limit: 3})); n != 7 {
		t.Fatalf("view by offset: %d rows", n)
	}
}

func TestPageFilters(t *testing.T) {
	e := newEngine(t)
	ctx := ctxT(t)
	f := func(col string, op apitypes.DataFilterOp, v string, vs ...string) apitypes.DataFilter {
		return apitypes.DataFilter{Column: col, Op: op, Value: v, Values: vs}
	}
	cases := []struct {
		filter apitypes.DataFilter
		want   int64
	}{
		{f("id", apitypes.FilterGt, "200"), 50},
		{f("name", apitypes.FilterILike, "ITEM 00%"), 9},
		{f("uid", apitypes.FilterEq, "00000000-0000-0000-0000-000000000007"), 1},
		{f("doc", apitypes.FilterEq, `{"even": true, "n": 4}`), 1},
		{f("doc", apitypes.FilterLike, `%"even": true%`), 125},
		{f("j", apitypes.FilterEq, `{"n" : 5}`), 1},
		{f("at", apitypes.FilterGte, "2026-01-11 00:00:00+00"), 11},
		{f("price", apitypes.FilterLt, "2.50"), 1},
		{f("raw", apitypes.FilterEq, `\x0007`), 1},
		{f("tags", apitypes.FilterEq, "{t5,all}"), 1},
		{f("name", apitypes.FilterIsNull, ""), 25},
		{f("name", apitypes.FilterNotNull, ""), 225},
		{f("m", apitypes.FilterIn, "", "happy"), 125},
		{f("id", apitypes.FilterIn, "", "1", "2", "300"), 2},
		{f("name", apitypes.FilterIn, "", `item 001`, `it"em`, `a\b`), 1},
		{f("ok", apitypes.FilterEq, "true"), 125},
		{f("ratio", apitypes.FilterEq, "NaN"), 1},
		{f("big", apitypes.FilterGte, "2500000000000"), 1},
		{f("m", apitypes.FilterNe, "happy"), 125},
	}
	for _, c := range cases {
		page, err := e.Page(ctx, target(1), data.Call{}, apitypes.DataPageRequest{Table: "public.items", Filters: []apitypes.DataFilter{c.filter}, Count: true, Limit: 1000})
		if err != nil {
			t.Fatalf("%+v: %v", c.filter, err)
		}
		if page.ExactRows == nil || *page.ExactRows != c.want || int64(len(page.Rows)) != c.want {
			t.Fatalf("%+v: count %v, %d rows, want %d", c.filter, page.ExactRows, len(page.Rows), c.want)
		}
	}

	bad := []apitypes.DataPageRequest{
		{Table: "public.items", Filters: []apitypes.DataFilter{f("nope", apitypes.FilterEq, "1")}},
		{Table: "public.items", Filters: []apitypes.DataFilter{f("id", apitypes.FilterEq, "abc")}},
		{Table: "public.items", Filters: []apitypes.DataFilter{f("id", apitypes.FilterIsNull, "1")}},
		{Table: "public.items", Order: "nope"},
		{Table: "public.items", After: "garbage"},
		{Table: "public.items", Full: true, Limit: 2},
	}
	for _, req := range bad {
		if _, err := e.Page(ctx, target(1), data.Call{}, req); !errors.Is(err, data.ErrInvalid) {
			t.Fatalf("%+v: %v", req, err)
		}
	}
	if _, err := e.Page(ctx, target(1), data.Call{}, apitypes.DataPageRequest{Table: "public.nope"}); !errors.Is(err, data.ErrNoTable) {
		t.Fatalf("unknown table: %v", err)
	}
	// A cursor is bound to its request.
	p1, err := e.Page(ctx, target(1), data.Call{}, apitypes.DataPageRequest{Table: "public.items", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Page(ctx, target(1), data.Call{}, apitypes.DataPageRequest{Table: "public.items", Order: "name", After: p1.Next}); !errors.Is(err, data.ErrInvalid) {
		t.Fatalf("cursor of another order: %v", err)
	}
}

func TestPageCells(t *testing.T) {
	e := newEngine(t)
	ctx := ctxT(t)
	page, err := e.Page(ctx, target(1), data.Call{}, apitypes.DataPageRequest{Table: "public.items", Filters: []apitypes.DataFilter{{Column: "id", Op: apitypes.FilterIn, Values: []string{"3", "4"}}}})
	if err != nil {
		t.Fatal(err)
	}
	want := `[4,"item 004",4,"40000000000","5.00",1,true,"00000000-0000-0000-0000-000000000004","{\"n\": 4, \"even\": true}","{\"n\" : 4}","2026-01-01 04:00:00+00","\\x0004","{t4,all}","{4,5}","happy","20.00",5]`
	if string(page.Rows[1]) != want {
		t.Fatalf("row\n got %s\nwant %s", page.Rows[1], want)
	}
	if !strings.Contains(string(page.Rows[0]), `,"NaN",`) {
		t.Fatalf("NaN row: %s", page.Rows[0])
	}
	if page.Columns[2].TypeName != "int2" || page.Columns[14].TypeName != "mood" {
		t.Fatalf("columns: %+v", page.Columns)
	}

	notes, err := e.Page(ctx, target(1), data.Call{}, apitypes.DataPageRequest{Table: "public.notes"})
	if err != nil {
		t.Fatal(err)
	}
	var row []json.RawMessage
	_ = json.Unmarshal(notes.Rows[0], &row)
	var cell struct {
		Truncated string `json:"truncated"`
		Bytes     int    `json:"bytes"`
	}
	if err := json.Unmarshal(row[1], &cell); err != nil || cell.Bytes != 12000 || len(cell.Truncated) != apitypes.DataCellMaxBytes || !utf8.ValidString(cell.Truncated) {
		t.Fatalf("truncated cell: %d bytes, %d, %v", cell.Bytes, len(cell.Truncated), err)
	}
	full, err := e.Page(ctx, target(1), data.Call{}, apitypes.DataPageRequest{Table: "public.notes", Limit: 1, Full: true})
	if err != nil {
		t.Fatal(err)
	}
	var fullRow []any
	_ = json.Unmarshal(full.Rows[0], &fullRow)
	if s, _ := fullRow[1].(string); len(s) != 12000 {
		t.Fatalf("full value: %d bytes", len(s))
	}
}

func TestReferences(t *testing.T) {
	e := newEngine(t)
	refs, err := e.References(ctxT(t), target(1), data.Call{}, apitypes.DataReferencesRequest{Table: "public.customers", Key: map[string]string{"id": "1"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) != 1 || refs[0].Table != "items" || refs[0].Constraint != "items_customer_id_fkey" {
		t.Fatalf("refs: %+v", refs)
	}
	r := refs[0]
	if len(r.Page.Rows) != apitypes.DataReferencesLimit || r.Page.Next == "" || r.Filters[0].Column != "customer_id" || r.Filters[0].Value != "1" {
		t.Fatalf("ref page: %d rows, next %q, filters %+v", len(r.Page.Rows), r.Page.Next, r.Filters)
	}
	// The filters and cursor open the referencing table where it left off.
	rest := allRows(t, e, apitypes.DataPageRequest{Table: "public.items", Filters: r.Filters, After: r.Page.Next, Limit: apitypes.DataReferencesLimit})
	if len(rest) != 40 {
		t.Fatalf("rest: %d rows", len(rest))
	}
	if _, err := e.References(ctxT(t), target(1), data.Call{}, apitypes.DataReferencesRequest{Table: "public.customers", Key: map[string]string{"name": "x"}}); !errors.Is(err, data.ErrInvalid) {
		t.Fatalf("bad key: %v", err)
	}
}

// collect runs a query and returns its frames (rows copied, since the
// engine reuses them).
func collect(t *testing.T, ctx context.Context, e *Engine, req apitypes.DataQueryRequest) ([]apitypes.DataQueryFrame, data.QueryStats, error) {
	t.Helper()
	var frames []apitypes.DataQueryFrame
	stats, err := e.Query(ctx, target(1), data.Call{Actor: "alice"}, req, func(f apitypes.DataQueryFrame) error {
		b, _ := json.Marshal(f)
		var c apitypes.DataQueryFrame
		_ = json.Unmarshal(b, &c)
		frames = append(frames, c)
		return nil
	})
	return frames, stats, err
}

func TestQuery(t *testing.T) {
	e := newEngine(t)
	ctx := ctxT(t)

	frames, stats, err := collect(t, ctx, e, apitypes.DataQueryRequest{SQL: "SELECT g, 'x' || g AS s FROM generate_series(1, 1200) g;"})
	if err != nil {
		t.Fatal(err)
	}
	if len(frames) != 5 || frames[0].Type != apitypes.FrameHeader || frames[0].Columns[0] != (apitypes.DataResultColumn{Name: "g", TypeName: "int4"}) ||
		len(frames[1].Rows) != 500 || len(frames[2].Rows) != 500 || len(frames[3].Rows) != 200 ||
		frames[4].Type != apitypes.FrameEnd || frames[4].RowCount != 1200 || frames[4].Command != "SELECT 1200" || frames[4].Truncated {
		t.Fatalf("frames: %d %+v", len(frames), frames[len(frames)-1])
	}
	if string(frames[3].Rows[199]) != `[1200,"x1200"]` || stats.Rows != 1200 || stats.Outcome != apitypes.OutcomeOK {
		t.Fatalf("last row %s, stats %+v", frames[3].Rows[199], stats)
	}

	// The row cap truncates and cuts the connection; the next query works.
	frames, stats, err = collect(t, ctx, e, apitypes.DataQueryRequest{SQL: "SELECT g FROM generate_series(1, 10000000) g", Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	end := frames[len(frames)-1]
	if end.Type != apitypes.FrameEnd || !end.Truncated || end.RowCount != 1000 || stats.Rows != 1000 {
		t.Fatalf("truncated end: %+v", end)
	}

	// Types the driver doesn't know are named from pg_type.
	frames, _, err = collect(t, ctx, e, apitypes.DataQueryRequest{SQL: "SELECT 'happy'::mood AS m, now() AS t, 1.5::float4 AS f, 'Infinity'::float8 AS inf"})
	if err != nil {
		t.Fatal(err)
	}
	if frames[0].Columns[0].TypeName != "mood" || frames[0].Columns[1].TypeName != "timestamptz" || !strings.HasSuffix(string(frames[1].Rows[0]), `1.5,"Infinity"]`) {
		t.Fatalf("types: %+v %s", frames[0].Columns, frames[1].Rows[0])
	}

	// Session changes are rolled back with the read transaction.
	if _, _, err := collect(t, ctx, e, apitypes.DataQueryRequest{SQL: "SELECT set_config('search_path', 'evil', false)"}); err != nil {
		t.Fatal(err)
	}
	frames, _, _ = collect(t, ctx, e, apitypes.DataQueryRequest{SQL: "SHOW search_path"})
	if strings.Contains(string(frames[1].Rows[0]), "evil") {
		t.Fatal("search_path leaked into the next query")
	}

	// Writes fail in the database even when they look like reads.
	frames, stats, _ = collect(t, ctx, e, apitypes.DataQueryRequest{SQL: "WITH d AS (DELETE FROM items RETURNING 1) SELECT * FROM d"})
	if last := frames[len(frames)-1]; last.Type != apitypes.FrameError || last.Error.SQLState != "25006" || stats.Outcome != apitypes.OutcomeError {
		t.Fatalf("write in CTE: %+v", last)
	}
	frames, _, _ = collect(t, ctx, e, apitypes.DataQueryRequest{SQL: "SELECT nope FROM items"})
	if last := frames[len(frames)-1]; last.Type != apitypes.FrameError || last.Error.SQLState != "42703" || last.Error.Position != 8 {
		t.Fatalf("bad column: %+v", last.Error)
	}

	for _, sql := range []string{"SELECT 1; SELECT 2", "DELETE FROM items", "SET statement_timeout = 0", ""} {
		if _, _, err := collect(t, ctx, e, apitypes.DataQueryRequest{SQL: sql}); !errors.Is(err, data.ErrInvalid) {
			t.Fatalf("%q: %v", sql, err)
		}
	}
	if _, err := e.Query(ctx, target(1), data.Call{Masked: true}, apitypes.DataQueryRequest{SQL: "SELECT 1"}, func(apitypes.DataQueryFrame) error { return nil }); !errors.Is(err, data.ErrInvalid) {
		t.Fatalf("masked SQL: %v", err)
	}
}

func TestQueryTimeoutAndCancel(t *testing.T) {
	e := newEngine(t)
	frames, stats, err := collect(t, ctxT(t), e, apitypes.DataQueryRequest{SQL: "SELECT pg_sleep(5)", TimeoutSeconds: 1})
	if err != nil {
		t.Fatal(err)
	}
	if last := frames[len(frames)-1]; last.Type != apitypes.FrameError || last.Error.SQLState != "57014" || stats.Outcome != apitypes.OutcomeTimeout {
		t.Fatalf("timeout: %+v %+v", last, stats)
	}

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(300*time.Millisecond, cancel)
	start := time.Now()
	_, stats, err = collect(t, ctx, e, apitypes.DataQueryRequest{SQL: "SELECT pg_sleep(10)"})
	if err != nil {
		t.Fatal(err)
	}
	if stats.Outcome != apitypes.OutcomeCanceled || time.Since(start) > 3*time.Second {
		t.Fatalf("cancel: %+v after %s", stats, time.Since(start))
	}
	// The server canceled the query: no backend is still sleeping.
	frames, _, _ = collect(t, ctxT(t), e, apitypes.DataQueryRequest{SQL: "SELECT count(*) FROM pg_stat_activity WHERE query = 'SELECT pg_sleep(10)' AND state = 'active'"})
	if string(frames[1].Rows[0]) != `["0"]` {
		t.Fatalf("sleeping backends: %s", frames[1].Rows[0])
	}
}

func TestMasked(t *testing.T) {
	ctx := ctxT(t)
	e := newEngine(t)
	sensitive := []apitypes.DataColumnRef{{Schema: "public", Table: "customers", Column: "password_hash"}}
	masked := data.Call{Masked: true, Sensitive: sensitive}
	req := apitypes.DataPageRequest{Table: "public.customers", Limit: 1}
	page, err := e.Page(ctx, target(1), masked, req)
	if err != nil {
		t.Fatal(err)
	}
	if string(page.Rows[0]) != `[1,"c1","c1@x.io",{"masked":true}]` {
		t.Fatalf("masked row: %s", page.Rows[0])
	}
	page, _ = e.Page(ctx, target(1), data.Call{}, req)
	if string(page.Rows[0]) != `[1,"c1","c1@x.io","hash1"]` {
		t.Fatalf("unmasked row: %s", page.Rows[0])
	}
	req.Filters = []apitypes.DataFilter{{Column: "password_hash", Op: apitypes.FilterLike, Value: "hash1%"}}
	if _, err := e.Page(ctx, target(1), masked, req); !errors.Is(err, data.ErrInvalid) {
		t.Fatalf("filter on masked column: %v", err)
	}

	// SQL runs as the masked reader, whose column grants leave out the
	// sensitive columns.
	tg := target(1)
	tg.ReaderMasked = data.Credentials{User: string(data.RoleReaderMasked), Password: "masked-pw"}
	if _, err := e.Status(ctx, tg); !errors.Is(err, data.ErrNotSetUp) {
		t.Fatalf("status before the masked reader exists: %v", err)
	}
	if _, err := e.Setup(ctx, tg, owner, tg.Reader, tg.Writer); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Status(ctx, tg); err != nil {
		t.Fatal(err)
	}
	// Views run as their owner: one that reads the sensitive column, or
	// reads such a view, gets the masked reader nothing.
	ownerExec(t, ctx, `CREATE VIEW logins AS SELECT id, password_hash FROM customers;
CREATE VIEW logins2 AS SELECT * FROM logins;
CREATE VIEW names AS SELECT id, name FROM customers`)
	defer ownerExec(t, context.Background(), "DROP VIEW logins2, logins, names")
	hash, err := e.SyncGrants(ctx, tg, owner, sensitive)
	if err != nil {
		t.Fatal(err)
	}
	schema, err := e.Schema(ctx, tg, masked, sensitive)
	if err != nil || data.GrantsHash(schema.Tables) != hash {
		t.Fatalf("hash after sync: %s, schema's %s, %v", hash, data.GrantsHash(schema.Tables), err)
	}
	query := func(sql string) []apitypes.DataQueryFrame {
		t.Helper()
		var frames []apitypes.DataQueryFrame
		_, err := e.Query(ctx, tg, masked, apitypes.DataQueryRequest{SQL: sql}, func(f apitypes.DataQueryFrame) error {
			frames = append(frames, f)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return frames
	}
	if f := query("SELECT id, email FROM customers ORDER BY id LIMIT 1"); f[len(f)-1].Type != apitypes.FrameEnd {
		t.Fatalf("masked select of visible columns: %+v", f[len(f)-1])
	}
	for _, sql := range []string{"SELECT password_hash FROM customers", "SELECT * FROM customers", "SELECT * FROM logins", "SELECT * FROM logins2"} {
		if f := query(sql); f[len(f)-1].Type != apitypes.FrameError || f[len(f)-1].Error.SQLState != "42501" {
			t.Fatalf("%s: %+v", sql, f[len(f)-1])
		}
	}
	if f := query("SELECT * FROM names"); f[len(f)-1].Type != apitypes.FrameEnd {
		t.Fatalf("masked select of a view without sensitive columns: %+v", f[len(f)-1])
	}
	for _, view := range []string{"public.logins", "public.logins2"} {
		if _, err := e.Page(ctx, tg, masked, apitypes.DataPageRequest{Table: view, Limit: 1}); !errors.Is(err, data.ErrInvalid) {
			t.Fatalf("masked page of %s: %v", view, err)
		}
	}
	if _, err := e.Page(ctx, tg, masked, apitypes.DataPageRequest{Table: "public.names", Limit: 1}); err != nil {
		t.Fatalf("masked page of a view without sensitive columns: %v", err)
	}
	// Unmarking the column and syncing again grants it.
	if _, err := e.SyncGrants(ctx, tg, owner, nil); err != nil {
		t.Fatal(err)
	}
	if f := query("SELECT password_hash FROM customers"); f[len(f)-1].Type != apitypes.FrameEnd {
		t.Fatalf("after unmarking: %+v", f[len(f)-1])
	}
}

func TestCommit(t *testing.T) {
	ctx := ctxT(t)
	e := newEngine(t)
	tg := target(1)
	s := func(v string) *string { return &v }

	update := apitypes.DataChange{
		Op: apitypes.DataChangeUpdate, Table: "public.items",
		Key: map[string]string{"id": "1"},
		Old: map[string]*string{"name": s("item 001"), "price": s("1.25"), "j": s(`{"n" : 1}`)},
		New: map[string]*string{"price": s("2.00"), "name": s("it's")},
	}
	sql, err := e.Render(ctx, tg, []apitypes.DataChange{update})
	if err != nil {
		t.Fatal(err)
	}
	want := "BEGIN;\nUPDATE \"public\".\"items\" SET \"name\" = 'it''s', \"price\" = '2.00' WHERE \"id\" = '1' AND \"name\" = 'item 001' AND \"price\" = '1.25' AND \"j\"::text = '{\"n\" : 1}';\nCOMMIT;\n"
	if sql != want {
		t.Fatalf("render\n got %q\nwant %q", sql, want)
	}
	res, err := e.Commit(ctx, tg, data.Call{Actor: "alice"}, []apitypes.DataChange{update})
	if err != nil || len(res.Conflicts) > 0 || len(res.RowsAffected) != 1 || res.RowsAffected[0] != 1 || res.SQL != want {
		t.Fatalf("commit: %+v %v", res, err)
	}

	// A stale old value fails the whole changeset; nothing is written.
	res, err = e.Commit(ctx, tg, data.Call{}, []apitypes.DataChange{
		{Op: apitypes.DataChangeInsert, Table: "public.items", New: map[string]*string{"id": s("1000"), "name": s("new"), "doc": nil}},
		update,
		{Op: apitypes.DataChangeDelete, Table: "public.items", Key: map[string]string{"id": "9999"}},
		{Op: apitypes.DataChangeDelete, Table: "public.items", Key: map[string]string{"id": "10"}, Old: map[string]*string{"name": nil}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Conflicts) != 2 || res.RowsAffected != nil ||
		res.Conflicts[0].Change != 1 || res.Conflicts[0].Reason != apitypes.ConflictChanged || *res.Conflicts[0].Current["name"] != "it's" ||
		res.Conflicts[1].Change != 2 || res.Conflicts[1].Reason != apitypes.ConflictMissing {
		t.Fatalf("conflicts: %+v", res.Conflicts)
	}
	for _, id := range []string{"1000", "10"} {
		page, _ := e.Page(ctx, tg, data.Call{}, apitypes.DataPageRequest{Table: "public.items", Filters: []apitypes.DataFilter{{Column: "id", Op: apitypes.FilterEq, Value: id}}})
		if (id == "1000") != (len(page.Rows) == 0) {
			t.Fatalf("row %s after rolled back commit: %d rows", id, len(page.Rows))
		}
	}

	// A failing statement is a failed conflict.
	res, err = e.Commit(ctx, tg, data.Call{}, []apitypes.DataChange{{Op: apitypes.DataChangeInsert, Table: "public.items", New: map[string]*string{"id": s("2")}}})
	if err != nil || len(res.Conflicts) != 1 || res.Conflicts[0].Reason != apitypes.ConflictFailed || !strings.Contains(res.Conflicts[0].Message, "duplicate key") {
		t.Fatalf("duplicate: %+v %v", res, err)
	}

	for _, bad := range []apitypes.DataChange{
		{Op: apitypes.DataChangeUpdate, Table: "public.items", Key: map[string]string{"id": "1"}, Old: map[string]*string{"total": nil}, New: map[string]*string{"total": s("1")}},
		{Op: apitypes.DataChangeUpdate, Table: "public.items", Key: map[string]string{"id": "1"}, New: map[string]*string{"name": s("x")}},
		{Op: apitypes.DataChangeDelete, Table: "public.nokey", Key: map[string]string{"a": "1"}},
		{Op: apitypes.DataChangeDelete, Table: "public.cheap", Key: map[string]string{"id": "1"}},
		{Op: apitypes.DataChangeInsert, Table: "public.items", New: map[string]*string{"nope": nil}},
	} {
		if _, err := e.Commit(ctx, tg, data.Call{}, []apitypes.DataChange{bad}); !errors.Is(err, data.ErrInvalid) {
			t.Fatalf("%+v: %v", bad, err)
		}
	}
}

// TestConnCache checks the engine's use of the connection cache against a
// real server: a connection closes after its idle timeout and takes the
// service's cached schema with it, and Forget closes the rest. The cache's
// limits are conncache's own tests.
func TestConnCache(t *testing.T) {
	ctx := ctxT(t)
	e := newEngine(t)
	e.conns = e.newCache(200*time.Millisecond, 0)

	if _, err := e.Schema(ctx, target(1), data.Call{}, nil); err != nil {
		t.Fatal(err)
	}
	if n := e.conns.Len(); n != 1 {
		t.Fatalf("%d conns", n)
	}
	deadline := time.Now().Add(3 * time.Second)
	for e.conns.Len() > 0 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	e.mu.Lock()
	schemas := len(e.schemas)
	e.mu.Unlock()
	if n := e.conns.Len(); n != 0 || schemas != 0 {
		t.Fatalf("after idle: %d conns, %d schemas", n, schemas)
	}

	e.conns = e.newCache(time.Minute, 0)
	a, err := e.acquire(ctx, target(1), data.RoleReader)
	if err != nil {
		t.Fatal(err)
	}
	e.release(a)
	b, err := e.acquire(ctx, target(2), data.RoleReader)
	if err != nil {
		t.Fatal(err)
	}
	defer e.release(b)
	e.Forget(1)
	if n := e.conns.Len(); n != 1 {
		t.Fatalf("after forget: %d conns, want the busy one of service 2", n)
	}
}

// ownerExec runs sql as the owner on the shared database.
func ownerExec(t *testing.T, ctx context.Context, sql string) {
	t.Helper()
	pg, err := connect(ctx, target(0), owner)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pg.Close(ctx) }()
	if err := simpleExec(ctx, pg, sql); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// maskedTarget is target(id) with the masked reader's login.
func maskedTarget(id int64) data.Target {
	tg := target(id)
	tg.ReaderMasked = data.Credentials{User: string(data.RoleReaderMasked), Password: "masked-pw"}
	return tg
}

// TestRolesCantReadSecrets: Dock's roles read (and the writer writes) the
// user schemas, relations created later included, but none of the catalogs
// that hold secrets: password hashes, user mapping options, large objects.
// The pg_read_all_data grant of older setups is detected and undone.
func TestRolesCantReadSecrets(t *testing.T) {
	ctx := ctxT(t)
	e := newEngine(t)
	tg := maskedTarget(50)
	if _, err := e.Setup(ctx, tg, owner, tg.Reader, tg.Writer); err != nil {
		t.Fatal(err)
	}
	if _, err := e.SyncGrants(ctx, tg, owner, nil); err != nil {
		t.Fatal(err)
	}
	ownerExec(t, ctx, `CREATE EXTENSION IF NOT EXISTS postgres_fdw;
CREATE SERVER secret_remote FOREIGN DATA WRAPPER postgres_fdw;
CREATE USER MAPPING FOR postgres SERVER secret_remote OPTIONS (user 'u', password 'fdw-secret');
SELECT lo_from_bytea(0, 'lo-secret');
CREATE TABLE later (id serial PRIMARY KEY, v text)`)
	e.Forget(tg.ServiceID)

	secrets := []string{
		"SELECT passwd FROM pg_shadow",
		"SELECT rolpassword FROM pg_authid",
		"SELECT umoptions FROM pg_user_mapping",
		"SELECT data FROM pg_largeobject",
		"SELECT lo_get(oid) FROM pg_largeobject_metadata",
	}
	for _, cred := range []data.Credentials{tg.Reader, tg.Writer, tg.ReaderMasked, tg.Monitor} {
		pg, err := connect(ctx, tg, cred)
		if err != nil {
			t.Fatal(err)
		}
		for _, sql := range secrets {
			_, err := pg.Exec(ctx, sql)
			if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "42501" {
				t.Errorf("%s ran %q: %v", cred.User, sql, err)
			}
		}
		var opts string
		if err := pg.QueryRow(ctx, "SELECT coalesce(array_to_string(umoptions, ','), '') FROM pg_user_mappings WHERE srvname = 'secret_remote'").Scan(&opts); err != nil || strings.Contains(opts, "fdw-secret") {
			t.Errorf("%s reads the user mapping's options: %q %v", cred.User, opts, err)
		}
		_ = pg.Close(ctx)
	}

	// The owner's table created after setup: readable and writable
	// (sequence included) through default privileges.
	if page, err := e.Page(ctx, tg, data.Call{}, apitypes.DataPageRequest{Table: "public.later"}); err != nil || len(page.Rows) != 0 {
		t.Fatalf("page of a later table: %+v %v", page, err)
	}
	s := func(v string) *string { return &v }
	if res, err := e.Commit(ctx, tg, data.Call{}, []apitypes.DataChange{{Op: apitypes.DataChangeInsert, Table: "public.later", New: map[string]*string{"v": s("x")}}}); err != nil || len(res.Conflicts) > 0 {
		t.Fatalf("insert into a later table: %+v %v", res, err)
	}

	// Another role's table needs a sync.
	ownerExec(t, ctx, `CREATE ROLE app_role; GRANT CREATE ON SCHEMA public TO app_role;
SET ROLE app_role; CREATE TABLE app_owned (id int PRIMARY KEY); RESET ROLE`)
	e.Forget(tg.ServiceID)
	if _, err := e.Page(ctx, tg, data.Call{}, apitypes.DataPageRequest{Table: "public.app_owned"}); !errors.Is(err, data.ErrNoPrivilege) {
		t.Fatalf("page of another role's table before a sync: %v", err)
	}
	if _, err := e.SyncGrants(ctx, tg, owner, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Page(ctx, tg, data.Call{}, apitypes.DataPageRequest{Table: "public.app_owned"}); err != nil {
		t.Fatalf("after a sync: %v", err)
	}

	// An older setup's grant: Status asks for setup, a sync revokes it.
	ownerExec(t, ctx, "GRANT pg_read_all_data TO dock_reader")
	if _, err := e.Status(ctx, tg); !errors.Is(err, data.ErrNotSetUp) || !strings.Contains(err.Error(), "pg_read_all_data") {
		t.Fatalf("status with pg_read_all_data: %v", err)
	}
	if _, err := e.SyncGrants(ctx, tg, owner, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Status(ctx, tg); err != nil {
		t.Fatalf("status after the sync: %v", err)
	}
}

// TestQuerySessionEffects: reads can't leave effects behind the rolled
// back transaction. Advisory lock and logical message functions are
// refused however they are spelled, and a lock taken out of sight (inside
// a function) is released before the connection is reused.
func TestQuerySessionEffects(t *testing.T) {
	ctx := ctxT(t)
	e := newEngine(t)
	for _, sql := range []string{
		"SELECT pg_advisory_lock(1)",
		`SELECT "pg_advisory_lock"(1)`,
		"select PG_CATALOG.PG_TRY_ADVISORY_LOCK(1)",
		"SELECT pg_advisory_xact_lock_shared(1)",
		"SELECT pg_logical_emit_message(false, 'p', 'x')",
		"SELECT query_to_xml('select pg_logical_emit_message(false, ''p'', ''x'')', false, false, '')",
		`SELECT U&"\0070g_advisory_lock"(1)`,
	} {
		if _, _, err := collect(t, ctx, e, apitypes.DataQueryRequest{SQL: sql}); !errors.Is(err, data.ErrInvalid) {
			t.Errorf("%q: %v", sql, err)
		}
	}
	if frames, _, err := collect(t, ctx, e, apitypes.DataQueryRequest{SQL: "-- pg_advisory_lock\nSELECT 'pg_advisory_lock(1)'"}); err != nil || frames[len(frames)-1].Type != apitypes.FrameEnd {
		t.Fatalf("names in comments and strings: %v", err)
	}

	ownerExec(t, ctx, "CREATE FUNCTION grab_lock() RETURNS void LANGUAGE sql AS $$SELECT pg_advisory_lock(4242)$$")
	frames, _, err := collect(t, ctx, e, apitypes.DataQueryRequest{SQL: "SELECT grab_lock()"})
	if err != nil || frames[len(frames)-1].Type != apitypes.FrameEnd {
		t.Fatalf("grab_lock: %+v %v", frames, err)
	}
	pg, err := connect(ctx, target(0), owner)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pg.Close(ctx) }()
	var got bool
	if err := pg.QueryRow(ctx, "SELECT pg_try_advisory_lock(4242)").Scan(&got); err != nil || !got {
		t.Fatalf("the reader's lock outlived its query: %v %v", got, err)
	}
}

// A generated column can hold a sensitive one's value, so masked callers
// see it masked too, on pages, in SQL and through views. An identity
// column is no copy of anything and stays readable.
func TestMaskedGeneratedColumns(t *testing.T) {
	ctx := ctxT(t)
	e := newEngine(t)
	ownerExec(t, ctx, `CREATE TABLE people (id int GENERATED ALWAYS AS IDENTITY PRIMARY KEY, name text, email text,
  email_lower text GENERATED ALWAYS AS (lower(email)) STORED);
INSERT INTO people (name, email) VALUES ('Ada', 'Ada@x.io');
CREATE VIEW people_search AS SELECT id, email_lower FROM people;
CREATE VIEW people_names AS SELECT id, name FROM people`)
	defer ownerExec(t, context.Background(), "DROP TABLE people CASCADE")
	tg := maskedTarget(61)
	if _, err := e.Setup(ctx, tg, owner, tg.Reader, tg.Writer); err != nil {
		t.Fatal(err)
	}
	sensitive := []apitypes.DataColumnRef{{Schema: "public", Table: "people", Column: "email"}}
	if _, err := e.SyncGrants(ctx, tg, owner, sensitive); err != nil {
		t.Fatal(err)
	}
	c := data.Call{Masked: true, Sensitive: sensitive}
	page, err := e.Page(ctx, tg, c, apitypes.DataPageRequest{Table: "public.people", Limit: 1})
	if err != nil || string(page.Rows[0]) != `[1,"Ada",{"masked":true},{"masked":true}]` {
		t.Fatalf("masked page: %s %v", page.Rows, err)
	}
	if _, err := e.Page(ctx, tg, c, apitypes.DataPageRequest{Table: "public.people", Order: "email_lower"}); !errors.Is(err, data.ErrInvalid) {
		t.Errorf("sort by the generated column: %v", err)
	}
	if _, err := e.Page(ctx, tg, c, apitypes.DataPageRequest{Table: "public.people_search", Limit: 1}); !errors.Is(err, data.ErrInvalid) {
		t.Errorf("page of a view with the generated column: %v", err)
	}
	for sql, want := range map[string]apitypes.DataFrameType{
		"SELECT id, name FROM people":    apitypes.FrameEnd,
		"SELECT * FROM people_names":     apitypes.FrameEnd,
		"SELECT email_lower FROM people": apitypes.FrameError,
		"SELECT * FROM people_search":    apitypes.FrameError,
	} {
		var last apitypes.DataQueryFrame
		if _, err := e.Query(ctx, tg, c, apitypes.DataQueryRequest{SQL: sql}, func(f apitypes.DataQueryFrame) error { last = f; return nil }); err != nil || last.Type != want {
			t.Errorf("%s: %+v %v, want %s", sql, last, err, want)
		}
	}
}

// TestReferencesMasked: masked references run as the masked reader, can't
// name a row by a sensitive key and leave out foreign keys over sensitive
// columns.
func TestReferencesMasked(t *testing.T) {
	ctx := ctxT(t)
	e := newEngine(t)
	tg := maskedTarget(60)
	ref := func(sensitive ...apitypes.DataColumnRef) ([]apitypes.DataReferences, error) {
		t.Helper()
		if _, err := e.SyncGrants(ctx, tg, owner, sensitive); err != nil {
			t.Fatal(err)
		}
		return e.References(ctx, tg, data.Call{Masked: true, Sensitive: sensitive}, apitypes.DataReferencesRequest{Table: "public.customers", Key: map[string]string{"id": "1"}})
	}
	col := func(table, column string) apitypes.DataColumnRef {
		return apitypes.DataColumnRef{Schema: "public", Table: table, Column: column}
	}
	refs, err := ref(col("customers", "password_hash"), col("items", "name"))
	if err != nil || len(refs) != 1 || len(refs[0].Page.Rows) != apitypes.DataReferencesLimit || !strings.Contains(string(refs[0].Page.Rows[0]), `{"masked":true}`) {
		t.Fatalf("masked refs: %+v %v", refs, err)
	}
	if _, err := ref(col("customers", "id")); !errors.Is(err, data.ErrInvalid) {
		t.Fatalf("sensitive key: %v", err)
	}
	if refs, err := ref(col("items", "customer_id")); err != nil || len(refs) != 0 {
		t.Fatalf("sensitive foreign key column: %+v %v", refs, err)
	}
	// The masked reader really runs them: a column it isn't granted fails
	// in the database.
	if _, err := e.SyncGrants(ctx, tg, owner, []apitypes.DataColumnRef{col("items", "id")}); err != nil {
		t.Fatal(err)
	}
	_, err = e.References(ctx, tg, data.Call{Masked: true}, apitypes.DataReferencesRequest{Table: "public.customers", Key: map[string]string{"id": "1"}})
	if !errors.Is(err, data.ErrNoPrivilege) {
		t.Fatalf("references as the masked reader without its grant: %v", err)
	}
	if _, err := e.SyncGrants(ctx, tg, owner, nil); err != nil {
		t.Fatal(err)
	}
}

// TestCheck: Check reports the server for an owner that can set up, and
// says why not for one that can't, without changing anything.
func TestCheck(t *testing.T) {
	ctx := ctxT(t)
	e := newEngine(t)
	info, err := e.Check(ctx, target(0), owner)
	if err != nil || info.VersionNum < 170000 {
		t.Fatalf("superuser: %+v %v", info, err)
	}
	ownerExec(t, ctx, "CREATE ROLE plain LOGIN PASSWORD 'plain-pw'")
	t.Cleanup(func() { ownerExec(t, ctxT(t), "DROP ROLE plain") })
	if info, err := e.Check(ctx, target(0), data.Credentials{User: "plain", Password: "plain-pw"}); !errors.Is(err, data.ErrCannotSetUp) || info.VersionNum == 0 {
		t.Fatalf("plain owner: %+v %v", info, err)
	}
	if _, err := e.Check(ctx, target(0), data.Credentials{User: "postgres", Password: "wrong"}); !errors.Is(err, data.ErrLoginFailed) {
		t.Fatalf("wrong password: %v", err)
	}
}
