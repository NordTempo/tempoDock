package dbimport

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"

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
		"cut in a statement":    "CREATE TABLE t (\n  id int",
		"cut in COPY":           "COPY t (id) FROM stdin;\n1\n2\n",
		"cut in a body":         "CREATE FUNCTION f() AS $$ SELECT 1; ",
		"shell command":         "SELECT 1;\n\\! rm -rf /\n",
		"command mid-statement": "SELECT 1 \\gexec\n",
		"rollback":              "CREATE TABLE t (id int);\nROLLBACK;\nCREATE TABLE u (id int);\n",
		"end":                   "END TRANSACTION;\n",
		"stdin in a literal":    "COPY (SELECT 'FROM stdin') TO STDOUT;\n\\! id\n\\.\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := filter(t, in)
			if _, ok := errors.AsType[Problem](err); !ok {
				t.Fatalf("err = %v, want a Problem", err)
			}
		})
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

func zst(b []byte) []byte {
	w, _ := zstd.NewWriter(nil)
	return w.EncodeAll(b, nil)
}

func TestOpen(t *testing.T) {
	mongo := append([]byte{0x6d, 0xe2, 0x99, 0x81}, "prelude"...)
	for _, c := range []struct {
		name   string
		file   string
		body   []byte
		engine apitypes.BackupKind
		want   Format
		comp   string
		inner  bool
	}{
		{"pg plain", "x.sql", []byte(pgDump), apitypes.BackupPostgres, PostgresSQL, "", false},
		{"pg plain gzip", "x.sql.gz", gz([]byte(pgDump)), apitypes.BackupPostgres, PostgresSQL, "gzip", false},
		{"pg custom zstd", "x.dump.zst", zst([]byte("PGDMP\x01\x10")), apitypes.BackupPostgres, PostgresCustom, "zstd", false},
		{"bare sql into mysql", "x.sql", []byte("CREATE TABLE t (id int);\n"), apitypes.BackupMySQL, MySQLSQL, "", false},
		{"mariadb dump", "x.sql", []byte("-- MariaDB dump 10.19\n"), apitypes.BackupMySQL, MySQLSQL, "", false},
		{"mongo --gzip archive", "x.archive.gz", mongo, apitypes.BackupMongoDB, MongoArchive, "", true},
		{"mongo archive gzipped whole", "x.archive.gz", gz(mongo), apitypes.BackupMongoDB, MongoArchive, "gzip", false},
		{"rdb", "dump.rdb", []byte("REDIS0012\xfa"), apitypes.BackupRedis, RedisRDB, "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			d, err := Open(bytes.NewReader(c.body), c.engine, c.file)
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			if d.Format != c.want || d.Compression != c.comp || d.InnerGzip != c.inner {
				t.Fatalf("got %s %q inner=%v, want %s %q inner=%v", d.Format, d.Compression, d.InnerGzip, c.want, c.comp, c.inner)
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
		{"sql into mongo", []byte("CREATE TABLE t (id int);"), apitypes.BackupMongoDB, "takes (MongoDB archive)"},
		{"cluster dump", []byte("--\n-- PostgreSQL database cluster dump\n--\n"), apitypes.BackupPostgres, "pg_dumpall"},
		{"pg tar", tar, apitypes.BackupPostgres, "tar archive"},
		{"zip", []byte("PK\x03\x04rest"), apitypes.BackupPostgres, "zip"},
		{"bad gzip", append([]byte{0x1f, 0x8b}, "nope"...), apitypes.BackupPostgres, "gzip"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := Open(bytes.NewReader(c.body), c.engine, "f")
			p, ok := errors.AsType[Problem](err)
			if !ok || !strings.Contains(string(p), c.says) {
				t.Fatalf("err = %v, want a Problem saying %q", err, c.says)
			}
		})
	}
}

func TestCutGzip(t *testing.T) {
	z := gz([]byte(strings.Repeat("COPY t FROM stdin;\n1\n\\.\n", 1000)))
	d, err := Open(bytes.NewReader(z[:len(z)/2]), apitypes.BackupPostgres, "x.sql.gz")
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
	d, err := Open(strings.NewReader("-- MySQL dump 10.13\nCREATE DATABASE `app`;\nUSE `app`;\nUSE `mysql`;\n"), apitypes.BackupMySQL, "all.sql")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	_, err = d.WriteTo(io.Discard)
	if _, ok := errors.AsType[Problem](err); !ok {
		t.Fatalf("err = %v, want a Problem", err)
	}
}
