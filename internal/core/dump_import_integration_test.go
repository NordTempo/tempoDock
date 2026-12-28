//go:build integration

package core

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// pgImportDump is a plain dump as another server's pg_dump -C writes it:
// a database and owners that don't exist here, grants to unknown roles,
// psql's \restrict and \connect.
const pgImportDump = `--
-- PostgreSQL database dump
--

\restrict k3y

SET statement_timeout = 0;
SET client_encoding = 'UTF8';
SET standard_conforming_strings = on;
SELECT pg_catalog.set_config('search_path', '', false);

CREATE DATABASE shop WITH TEMPLATE = template0 ENCODING = 'UTF8';
ALTER DATABASE shop OWNER TO shop_owner;

\connect shop

CREATE SCHEMA billing;
ALTER SCHEMA billing OWNER TO shop_owner;

CREATE TABLE billing.invoices (
    id integer NOT NULL,
    note text
);
ALTER TABLE billing.invoices OWNER TO shop_owner;

COPY billing.invoices (id, note) FROM stdin;
1	first; GRANT nothing
2	\N
3	third
\.

GRANT SELECT ON TABLE billing.invoices TO readers;

\unrestrict k3y
`

// cutReader reads r and then fails, as an upload that broke off.
type cutReader struct{ r io.Reader }

func (c cutReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if errors.Is(err, io.EOF) {
		return n, errors.New("connection reset")
	}
	return n, err
}

// The pgvector image's shell has no pipefail, so a dump pg_restore can't
// read must fail the import by itself.
func TestIntegrationImportBrokenCustomDump(t *testing.T) {
	t.Parallel()
	c := dockerHarness(t)
	ctx := context.Background()
	db := importDatabase(t, c, apitypes.TemplatePgvector)
	psql := func(sql string) string {
		return execIn(t, c, db, "psql", "-U", "postgres", "-d", "app", "-tAc", sql)
	}
	psql("CREATE TABLE kept (id int); INSERT INTO kept VALUES (1);")
	custom, err := base64.StdEncoding.DecodeString(execIn(t, c, db, "sh", "-c", "pg_dump -Fc -U postgres app | base64 | tr -d '\\n'"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.ImportDump(ctx, testSystem, db, "app.dump", strings.NewReader(string(custom[:len(custom)/3]))); err == nil || !strings.Contains(err.Error(), "nothing changed") {
		t.Errorf("a dump cut in its table of contents: %v", err)
	}
	if _, err := c.ImportDump(ctx, testSystem, db, "app.dump", strings.NewReader(string(custom))); err != nil {
		t.Errorf("the whole dump: %v", err)
	}
	if out := psql("SELECT count(*) FROM kept"); out != "1" {
		t.Errorf("rows after the imports: %s, want 1", out)
	}
}

func TestIntegrationImportPostgres(t *testing.T) {
	t.Parallel()
	c := dockerHarness(t)
	ctx := context.Background()
	db := importDatabase(t, c, apitypes.TemplatePostgres)
	psql := func(sql string) string {
		return execIn(t, c, db, "psql", "-U", "postgres", "-d", "app", "-tAc", sql)
	}
	// The template's setup creates pg_stat_statements after data access,
	// and the import must keep it.
	const stats = "SELECT count(*) FROM pg_extension WHERE extname = 'pg_stat_statements'"
	for start := time.Now(); psql(stats) != "1"; time.Sleep(100 * time.Millisecond) {
		if time.Since(start) > time.Minute {
			t.Fatal("the template's setup created no pg_stat_statements")
		}
	}
	psql("CREATE TABLE old (id int); INSERT INTO old VALUES (1);")

	res, err := c.ImportDump(ctx, testSystem, db, "shop.sql", strings.NewReader(pgImportDump))
	if err != nil {
		t.Fatal(err)
	}
	if res.Format != "postgres-sql" || res.SafetySnapshot == 0 {
		t.Fatalf("import: %+v", res)
	}
	if out := psql("SELECT string_agg(coalesce(note, 'null'), ',' ORDER BY id) FROM billing.invoices"); out != "first; GRANT nothing,null,third" {
		t.Fatalf("imported rows: %q", out)
	}
	if out := psql("SELECT count(*) FROM pg_tables WHERE tablename = 'old'"); out != "0" {
		t.Fatal("the import kept a table the dump doesn't hold")
	}
	if out := psql(stats); out != "1" {
		t.Fatal("the import dropped pg_stat_statements")
	}

	// A cut upload, and a dump the server refuses halfway, change nothing,
	// so what was proposed against the data stays open.
	proposed := proposeChange(t, c, db)
	cut := strings.Replace(pgImportDump, "3\tthird", "3\tthird\n4\tfourth", 1)
	if _, err := c.ImportDump(ctx, testSystem, db, "cut.sql", cutReader{strings.NewReader(cut[:len(cut)-40])}); err == nil {
		t.Fatal("a cut upload imported")
	}
	bad := strings.Replace(pgImportDump, "3\tthird", "x\tnot a number", 1)
	if _, err := c.ImportDump(ctx, testSystem, db, "bad.sql", strings.NewReader(bad)); err == nil || !strings.Contains(err.Error(), "nothing changed") || CodeOf(err) != apitypes.CodeConflict {
		t.Fatalf("a refused dump: %v", err)
	}
	if out := psql("SELECT count(*) FROM billing.invoices"); out != "3" {
		t.Fatalf("after failed imports: %s rows, want the 3 imported before", out)
	}
	if cs := readProposal(t, c, proposed); cs.Status != "pending" {
		t.Fatalf("a proposed change after failed imports = %+v", cs)
	}

	// A custom-format dump of the database itself goes back in.
	psql("INSERT INTO billing.invoices VALUES (9, 'nine'); SELECT lo_from_bytea(4242, 'blob');")
	custom, err := base64.StdEncoding.DecodeString(execIn(t, c, db, "sh", "-c", "pg_dump -Fc -U postgres app | base64 | tr -d '\\n'"))
	if err != nil {
		t.Fatal(err)
	}
	psql("DROP SCHEMA billing CASCADE")
	if res, err = c.ImportDump(ctx, testSystem, db, "app.dump", strings.NewReader(string(custom))); err != nil {
		t.Fatal(err)
	}
	if cs := readProposal(t, c, proposed); cs.Status != "expired" {
		t.Fatalf("a proposed change after an import = %+v", cs)
	}
	if res.Format != "postgres-custom" {
		t.Fatalf("format %s", res.Format)
	}
	if out := psql("SELECT count(*) FROM billing.invoices"); out != "4" {
		t.Fatalf("custom import: %s rows", out)
	}
	if out := psql("SELECT convert_from(lo_get(4242), 'UTF8')"); out != "blob" {
		t.Fatalf("large object after the import: %q", out)
	}

	// So does its plain dump, with a SQL-standard routine body.
	psql("CREATE FUNCTION billing.sign(a int) RETURNS int LANGUAGE sql BEGIN ATOMIC SELECT CASE WHEN a > 0 THEN 1 ELSE 0 END; END")
	plain := execIn(t, c, db, "pg_dump", "-U", "postgres", "app")
	psql("DROP SCHEMA billing CASCADE")
	if _, err = c.ImportDump(ctx, testSystem, db, "app.sql", strings.NewReader(plain)); err != nil {
		t.Fatal(err)
	}
	if out := psql("SELECT billing.sign(5) + count(*) FROM billing.invoices"); out != "5" {
		t.Fatalf("plain import: %q", out)
	}
}

func TestIntegrationImportOthers(t *testing.T) {
	t.Parallel()
	c := dockerHarness(t)
	ctx := context.Background()

	t.Run("mysql", func(t *testing.T) {
		db := importDatabase(t, c, apitypes.TemplateMySQL)
		pw := liveVar(t, c, db, "MYSQL_ROOT_PASSWORD")
		sql := func(q string) string {
			return execIn(t, c, db, "env", "MYSQL_PWD="+pw, "mysql", "-uroot", "-N", "-B", "-e", q)
		}
		sql("CREATE DATABASE other; CREATE TABLE app.old (id int)")
		dump := "-- MySQL dump 10.13\nCREATE TABLE notes (id int, body text);\nINSERT INTO notes VALUES (1,'a;b'),(2,NULL);\n"
		if _, err := c.ImportDump(ctx, testSystem, db, "notes.sql", strings.NewReader(dump)); err != nil {
			t.Fatal(err)
		}
		if out := sql("SELECT count(*) FROM app.notes"); out != "2" {
			t.Fatalf("rows: %q", out)
		}
		if out := sql("SELECT count(*) FROM information_schema.schemata WHERE schema_name = 'other'"); out != "0" {
			t.Fatal("the import kept a database the dump doesn't hold")
		}
	})

	t.Run("mongodb", func(t *testing.T) {
		db := importDatabase(t, c, apitypes.TemplateMongoDB)
		pw := liveVar(t, c, db, "MONGO_INITDB_ROOT_PASSWORD")
		sh := func(js string) string {
			return execIn(t, c, db, "mongosh", "--quiet", "-u", "root", "-p", pw, "--authenticationDatabase", "admin", "--eval", js)
		}
		sh(`db.getSiblingDB("app").notes.insertMany([{n: 1}, {n: 2}])`)
		archive, err := base64.StdEncoding.DecodeString(execIn(t, c, db, "sh", "-c",
			fmt.Sprintf("mongodump -u root -p '%s' --authenticationDatabase admin --archive --gzip --quiet | base64 | tr -d '\\n'", pw)))
		if err != nil {
			t.Fatal(err)
		}
		sh(`db.getSiblingDB("app").notes.drop(); db.getSiblingDB("junk").x.insertOne({})`)
		if _, err := c.ImportDump(ctx, testSystem, db, "app.archive.gz", strings.NewReader(string(archive))); err != nil {
			t.Fatal(err)
		}
		if out := sh(`db.getSiblingDB("app").notes.countDocuments()`); out != "2" {
			t.Fatalf("documents: %q", out)
		}
		if out := sh(`db.getMongo().getDBNames().includes("junk")`); out != "false" {
			t.Fatal("the import kept a database the archive doesn't hold")
		}
	})

	t.Run("redis", func(t *testing.T) {
		db := importDatabase(t, c, apitypes.TemplateRedis)
		pw := liveVar(t, c, db, "REDIS_PASSWORD")
		cli := func(args ...string) string {
			return execIn(t, c, db, append([]string{"redis-cli", "-a", pw, "--no-auth-warning"}, args...)...)
		}
		cli("SET", "greeting", "hello")
		rdb, err := base64.StdEncoding.DecodeString(execIn(t, c, db, "sh", "-c",
			fmt.Sprintf("redis-cli -a '%s' --no-auth-warning --rdb /tmp/x.rdb >/dev/null 2>&1 && base64 /tmp/x.rdb | tr -d '\\n'", pw)))
		if err != nil {
			t.Fatal(err)
		}
		cli("SET", "greeting", "changed")
		res, err := c.ImportDump(ctx, testSystem, db, "dump.rdb", strings.NewReader(string(rdb)))
		if err != nil {
			t.Fatal(err)
		}
		if res.Format != "redis-rdb" {
			t.Fatalf("format %s", res.Format)
		}
		waitGreeting := func(when string) {
			for start := time.Now(); ; time.Sleep(500 * time.Millisecond) {
				if out := cli("GET", "greeting"); out == "hello" {
					return
				} else if time.Since(start) > time.Minute {
					t.Fatalf("%s: %q", when, out)
				}
			}
		}
		waitGreeting("after the import")

		// A cut RDB is refused before it replaces anything.
		if _, err := c.ImportDump(ctx, testSystem, db, "cut.rdb", strings.NewReader(string(rdb[:len(rdb)-12]))); err == nil || !strings.Contains(err.Error(), "can't load this RDB") {
			t.Fatalf("a cut RDB: %v", err)
		}
		waitGreeting("after a refused import")
	})
}

func importDatabase(t *testing.T, c *Core, tmpl apitypes.Template) ServiceRef {
	t.Helper()
	ctx := context.Background()
	project := fmt.Sprintf("im-%d", time.Now().UnixNano()%1_000_000_000)
	if _, err := c.CreateProject(ctx, testSystem, apitypes.CreateProjectRequest{Name: project}); err != nil {
		t.Fatal(err)
	}
	db := ServiceRef{project, "production", "db"}
	if _, err := c.CreateService(ctx, testSystem, db.Env(), apitypes.CreateServiceRequest{Name: db.Service, Template: tmpl}); err != nil {
		t.Fatal(err)
	}
	if r := waitRelease(t, c, db, 1); r.Status != apitypes.ReleaseActive {
		t.Fatalf("db: %s %s", r.Status, r.Error)
	}
	for start := time.Now(); ; time.Sleep(200 * time.Millisecond) {
		if info, err := c.DataInfo(ctx, testSystem, db); err == nil && info.Status == apitypes.DataReady {
			return db
		}
		if time.Since(start) > time.Minute {
			t.Fatal("data setup of the template database")
		}
	}
}
