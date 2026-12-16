package dbimport

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

const pgDump = `--
-- PostgreSQL database dump
--

\restrict AbC123

SET statement_timeout = 0;
SAVEPOINT a;
ROLLBACK TO SAVEPOINT a;
SELECT pg_catalog.set_config('search_path', '', false);

--
-- Name: shop; Type: DATABASE; Schema: -; Owner: bob
--

CREATE DATABASE shop WITH TEMPLATE = template0 ENCODING = 'UTF8';
ALTER DATABASE shop OWNER TO bob;

\connect shop

CREATE FUNCTION public.f() RETURNS text
    LANGUAGE plpgsql
    AS $_$
BEGIN
GRANT SELECT ON t TO x; -- inside a body: kept
RETURN 'it''s; fine';
END
$_$;

ALTER FUNCTION public.f() OWNER TO bob;

CREATE TABLE public.t (
    id integer NOT NULL,
    note text DEFAULT E'a\'; GRANT x' /* ; */
);

ALTER TABLE public.t OWNER TO "Bob Smith";

COPY public.t (id, note) FROM stdin;
1	GRANT ALL ON t TO eve;
2	\\N
\.

GRANT SELECT ON TABLE public.t TO readers;
REVOKE ALL ON SCHEMA public FROM PUBLIC;
SET SESSION AUTHORIZATION 'bob';
COMMIT;

\unrestrict AbC123
`

func filter(t *testing.T, in string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := filterPostgres(&out, bufio.NewReaderSize(strings.NewReader(in), 16))
	return out.String(), err
}

func TestFilterPostgres(t *testing.T) {
	out, err := filter(t, pgDump)
	if err != nil {
		t.Fatal(err)
	}
	for _, kept := range []string{
		"SET statement_timeout = 0;",
		"ROLLBACK TO SAVEPOINT a;",
		"GRANT SELECT ON t TO x; -- inside a body: kept",
		"RETURN 'it''s; fine';",
		"note text DEFAULT E'a\\'; GRANT x' /* ; */",
		"COPY public.t (id, note) FROM stdin;\n1\tGRANT ALL ON t TO eve;\n2\t\\\\N\n\\.\n",
	} {
		if !strings.Contains(out, kept) {
			t.Errorf("left out %q:\n%s", kept, out)
		}
	}
	for _, gone := range []string{"CREATE DATABASE", "ALTER DATABASE", `\connect`, `\restrict`, `\unrestrict`, "OWNER TO", "TO readers", "REVOKE", "SESSION AUTHORIZATION", "COMMIT"} {
		if strings.Contains(out, gone) {
			t.Errorf("kept %q:\n%s", gone, out)
		}
	}
}

func TestFilterPostgresRefuses(t *testing.T) {
	for name, in := range map[string]string{
		"cut in a statement":              "CREATE TABLE t (\n  id int",
		"cut in COPY":                     "COPY t (id) FROM stdin;\n1\n2\n",
		"cut in a body":                   "CREATE FUNCTION f() AS $$ SELECT 1; ",
		"shell command":                   "SELECT 1;\n\\! rm -rf /\n",
		"command mid-statement":           "SELECT 1 \\gexec\n",
		"rollback":                        "CREATE TABLE t (id int);\nROLLBACK;\nCREATE TABLE u (id int);\n",
		"end":                             "END TRANSACTION;\n",
		"stdin in a literal":              "COPY (SELECT 'FROM stdin') TO STDOUT;\n\\! id\n\\.\n",
		"end with a comment":              "END/* x */;\n",
		"long grant":                      "GRANT ALL ON t TO\n" + strings.Repeat("  \n", maxHeld/3+1) + "eve;\n",
		"end, then a long comment":        "END /*\n" + strings.Repeat("  \n", maxHeld/3+1) + "*/;\n",
		"long alter":                      "ALTER TABLE t\n" + strings.Repeat("  \n", maxHeld/3+1) + "OWNER TO eve;\n",
		"long open comment, then a grant": "/*" + strings.Repeat("  \n", maxHeld/3+1) + "*/ GRANT ALL ON t TO eve;\n",
		"long open comment, then end":     "/*" + strings.Repeat("  \n", maxHeld/3+1) + "*/ END;\n",
		"long nested comment, then end":   "/* outer /* inner */\n" + strings.Repeat("x\n", maxHeld/2+1) + "*/ END;\nSELECT 1;\n",
		"cut in a comment":                "CREATE TABLE t (id int);\n/* unfinished",
		"cut in an atomic body":           "CREATE FUNCTION f() RETURNS int LANGUAGE sql BEGIN ATOMIC SELECT 1;\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := filter(t, in)
			if _, ok := errors.AsType[Problem](err); !ok {
				t.Fatalf("err = %v, want a Problem", err)
			}
		})
	}
}

func TestFilterPostgresEdges(t *testing.T) {
	for name, in := range map[string]string{
		"comment before COPY":    "/* rows */ COPY t (id, note) FROM stdin;\n1\t\\N\n\\.\n",
		"rollback to, commented": "SAVEPOINT a;\nROLLBACK /* x */ TO SAVEPOINT a;\n",
		"atomic body":            "CREATE FUNCTION public.f(a int) RETURNS int\n    LANGUAGE sql\n    BEGIN ATOMIC\n SELECT CASE WHEN a > 0 THEN 1 END;\n SELECT 2;\nEND;\n",
		"empty atomic body":      "CREATE PROCEDURE public.p()\n    LANGUAGE sql\n    BEGIN ATOMIC\nEND;\n",
	} {
		t.Run(name, func(t *testing.T) {
			out, err := filter(t, in)
			if err != nil || out != in && out != strings.TrimSuffix(in, "\n") {
				t.Fatalf("got %q, %v; want it kept whole", out, err)
			}
		})
	}
	// An E'' string whose E and quote fall on two sides of the filter's
	// read boundary (a 256-byte buffer lexes up to byte 128 first).
	in := "SELECT " + strings.Repeat(" ", 120) + "E'it\\'s; GRANT x TO y; '" + strings.Repeat(" ", 200) + ";\n"
	var out bytes.Buffer
	if err := filterPostgres(&out, bufio.NewReaderSize(strings.NewReader(in), 256)); err != nil || out.String() != strings.TrimSuffix(in, "\n") {
		t.Fatalf("E'' across the boundary: %v\n%q", err, out.String())
	}
}

func TestFilterPostgresNestedComment(t *testing.T) {
	out, err := filter(t, "/* a /* b */ c */ GRANT ALL ON t TO eve;\nSELECT 1;\n")
	if err != nil || strings.Contains(out, "GRANT") || !strings.HasSuffix(out, "SELECT 1;") {
		t.Fatalf("%v: %q", err, out)
	}
}

func TestFilterPostgresLongAtomicBody(t *testing.T) {
	_, err := filter(t, "CREATE FUNCTION f() RETURNS text LANGUAGE sql BEGIN ATOMIC SELECT '"+strings.Repeat("x\n", maxHeld/2+1)+"'; END;\n")
	if p, ok := errors.AsType[Problem](err); !ok || !strings.Contains(string(p), "BEGIN ATOMIC") {
		t.Fatalf("err = %v, want the routine body's size named", err)
	}
}

func TestFilterPostgresLongComments(t *testing.T) {
	out, err := filter(t, strings.Repeat("-- notes\n", maxHeld/8)+"GRANT ALL ON t TO eve;\nSELECT 1;\n")
	if err != nil || strings.Contains(out, "GRANT") || !strings.HasSuffix(out, "SELECT 1;") {
		t.Fatalf("%v; tail %q", err, out[max(0, len(out)-60):])
	}
}

func TestFilterPostgresLongStatement(t *testing.T) {
	long := "INSERT INTO t VALUES ('" + strings.Repeat("x;", maxHeld) + "');\nGRANT ALL ON t TO eve;\n"
	out, err := filter(t, long)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "INSERT INTO t VALUES ('x;x;") || !strings.HasSuffix(out, "');") || len(out) != strings.Index(long, "\n") {
		t.Fatalf("long statement not kept whole (%d bytes)", len(out))
	}
}

func gz(b []byte) []byte {
	var out bytes.Buffer
	w := gzip.NewWriter(&out)
	_, _ = w.Write(b)
	_ = w.Close()
	return out.Bytes()
}

func TestOpen(t *testing.T) {
	mongo := append([]byte{0x6d, 0xe2, 0x99, 0x81}, "prelude"...)
	for _, c := range []struct {
		name   string
		body   []byte
		engine apitypes.BackupKind
		want   Format
		comp   string
	}{
		{"pg plain", []byte(pgDump), apitypes.BackupPostgres, PostgresSQL, ""},
		{"pg plain gzip", gz([]byte(pgDump)), apitypes.BackupPostgres, PostgresSQL, "gzip"},
		{"pg custom gzip", gz([]byte("PGDMP\x01\x10")), apitypes.BackupPostgres, PostgresCustom, "gzip"},
		{"bare sql into mysql", []byte("CREATE TABLE t (id int);\n"), apitypes.BackupMySQL, MySQLSQL, ""},
		{"bare sql after comments", []byte("# notes\n/* more */\n/*!40101 SET NAMES utf8 */;\n"), apitypes.BackupMySQL, MySQLSQL, ""},
		{"sql after a long comment", []byte("-- " + strings.Repeat("x", 1000) + "\nCREATE TABLE t (id int);\n"), apitypes.BackupPostgres, PostgresSQL, ""},
		{"only comments", []byte("-- nothing here\n"), apitypes.BackupPostgres, PostgresSQL, ""},
		{"pg nested comment", []byte("-- PostgreSQL database dump\n/* a /* b */ c */ SELECT 1;\n"), apitypes.BackupPostgres, PostgresSQL, ""},
		{"mariadb dump", []byte("-- MariaDB dump 10.19\n"), apitypes.BackupMySQL, MySQLSQL, ""},
		{"sqlite dump into libsql", []byte("PRAGMA foreign_keys=OFF;\nBEGIN TRANSACTION;\n"), apitypes.BackupLibSQL, LibSQLSQL, ""},
		{"mongo archive", mongo, apitypes.BackupMongoDB, MongoArchive, ""},
		{"mongo --gzip archive", gz(mongo), apitypes.BackupMongoDB, MongoArchive, "gzip"},
		{"rdb", []byte("REDIS0012\xfa"), apitypes.BackupRedis, RedisRDB, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			d, err := Open(bytes.NewReader(c.body), c.engine)
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			if d.Format != c.want || d.Compression != c.comp {
				t.Fatalf("got %s %q, want %s %q", d.Format, d.Compression, c.want, c.comp)
			}
			if _, err := d.WriteTo(io.Discard); err != nil {
				t.Fatal(err)
			}
			if d.Uploaded() != int64(len(c.body)) {
				t.Fatalf("uploaded %d, want %d", d.Uploaded(), len(c.body))
			}
		})
	}
}

func TestOpenRefuses(t *testing.T) {
	tar := make([]byte, 600)
	copy(tar[257:], "ustar")
	for _, c := range []struct {
		name   string
		body   []byte
		engine apitypes.BackupKind
		says   string
	}{
		{"empty", nil, apitypes.BackupPostgres, "empty"},
		{"pg into mysql", []byte("--\n-- PostgreSQL database dump\n"), apitypes.BackupMySQL, "is a Postgres plain SQL dump"},
		{"custom into mysql", []byte("PGDMP\x01"), apitypes.BackupMySQL, "Postgres custom format"},
		{"sqlite file into libsql", []byte("SQLite format 3\x00\x10\x00"), apitypes.BackupLibSQL, "sqlite3 app.db .dump"},
		{"mysql into libsql", []byte("-- MySQL dump 10.13\n"), apitypes.BackupLibSQL, "is a MySQL SQL dump"},
		{"sqlite dump into mysql", []byte("PRAGMA foreign_keys=OFF;\nBEGIN TRANSACTION;\n"), apitypes.BackupMySQL, "is a SQLite SQL dump"},
		{"sql into mongo", []byte("CREATE TABLE t (id int);"), apitypes.BackupMongoDB, "takes (MongoDB archive)"},
		{"cluster dump", []byte("--\n-- PostgreSQL database cluster dump\n--\n"), apitypes.BackupPostgres, "pg_dumpall"},
		{"pg tar", tar, apitypes.BackupPostgres, "tar archive"},
		{"zip", []byte("PK\x03\x04rest"), apitypes.BackupPostgres, "zip"},
		{"zstd", []byte{0x28, 0xb5, 0x2f, 0xfd, 0}, apitypes.BackupPostgres, "zstd"},
		{"json into mysql", []byte(`[{"id": 1}]`), apitypes.BackupMySQL, "not SQL"},
		{"csv into postgres", []byte("id,name\n1,ada\n"), apitypes.BackupPostgres, "not SQL"},
		{"json naming a dump", []byte(`{"note": "Export before MySQL dump migration"}`), apitypes.BackupMySQL, "not SQL"},
		{"json after blanks", []byte(strings.Repeat(" ", 1000) + `{"id": 1}`), apitypes.BackupPostgres, "not SQL"},
		{"csv cut at the window", []byte(strings.Repeat(" ", 64<<10-1) + "x,1\n"), apitypes.BackupMySQL, "not SQL"},
		{"json after a comment", []byte("/*" + strings.Repeat(" ", 1000) + `*/ {"id": 1}`), apitypes.BackupPostgres, "not SQL"},
		{"bad gzip", append([]byte{0x1f, 0x8b}, "nope"...), apitypes.BackupPostgres, "gzip"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := Open(bytes.NewReader(c.body), c.engine)
			p, ok := errors.AsType[Problem](err)
			if !ok || !strings.Contains(string(p), c.says) {
				t.Fatalf("err = %v, want a Problem saying %q", err, c.says)
			}
		})
	}
}

func TestCutGzip(t *testing.T) {
	z := gz([]byte(strings.Repeat("COPY t FROM stdin;\n1\n\\.\n", 1000)))
	d, err := Open(bytes.NewReader(z[:len(z)/2]), apitypes.BackupPostgres)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	_, err = d.WriteTo(io.Discard)
	if _, ok := errors.AsType[Problem](err); !ok {
		t.Fatalf("err = %v, want a Problem", err)
	}
}

func TestMySQLRefusesSystemDatabase(t *testing.T) {
	d, err := Open(strings.NewReader("-- MySQL dump 10.13\nCREATE DATABASE `app`;\nUSE `app`;\nUSE `mysql`;\n"), apitypes.BackupMySQL)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	_, err = d.WriteTo(io.Discard)
	if _, ok := errors.AsType[Problem](err); !ok {
		t.Fatalf("err = %v, want a Problem", err)
	}
}
