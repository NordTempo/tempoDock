// Package dbimport loads an uploaded dump into a template database
// (ADR 2026-12-16-import-a-dump): Open reads the upload's first bytes to
// learn its compression and format and checks that the format fits the
// database, Dump.WriteTo streams what the load job reads on its standard
// input, and Script and Env say what the job runs. Core runs the job in
// the template's pinned image on the database's server; nothing here
// holds more of the dump than a buffer.
package dbimport

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/restic"
)

// Format is a dump's format, as Open finds it.
type Format string

const (
	PostgresSQL    Format = "postgres-sql"
	PostgresCustom Format = "postgres-custom"
	MySQLSQL       Format = "mysql-sql"
	MongoArchive   Format = "mongodb-archive"
	RedisRDB       Format = "redis-rdb"
	LibSQLSQL      Format = "libsql-sql"
)

// Title names f for people.
func (f Format) Title() string {
	switch f {
	case PostgresSQL:
		return "Postgres plain SQL"
	case PostgresCustom:
		return "Postgres custom format"
	case MySQLSQL:
		return "MySQL SQL"
	case MongoArchive:
		return "MongoDB archive"
	case RedisRDB:
		return "Redis RDB"
	case LibSQLSQL:
		return "SQLite SQL"
	}
	return string(f)
}

// Problem is a dump that can't be imported, said for the person who
// uploaded it.
type Problem string

func (p Problem) Error() string { return string(p) }

// Dump is an opened upload.
type Dump struct {
	Format Format
	// Compression is how the upload was compressed: "" or "gzip".
	Compression string

	raw  *counter
	out  *counter
	body *bufio.Reader
	end  func()
}

const bufSize = 1 << 20

// Open reads the start of an upload of a dump for a database of kind
// engine (the template's backup kind) and returns it ready to stream,
// decompressed (mongodump --archive --gzip gzips the whole archive). A
// format that doesn't fit engine, or isn't one Dock imports, is a
// Problem. Close the Dump when done.
func Open(r io.Reader, engine apitypes.BackupKind) (*Dump, error) {
	raw := &counter{r: r}
	in := bufio.NewReaderSize(raw, 64<<10)
	d := &Dump{raw: raw, end: func() {}}
	magic, err := in.Peek(6)
	if len(magic) == 0 {
		if err == nil || errors.Is(err, io.EOF) {
			return nil, Problem("the upload is empty")
		}
		return nil, err
	}
	var body io.Reader = in
	switch {
	case bytes.HasPrefix(magic, []byte{0x1f, 0x8b}):
		zr, err := gzip.NewReader(in)
		if err != nil {
			return nil, Problem("the upload starts like gzip but isn't: " + err.Error())
		}
		d.Compression, body, d.end = "gzip", zr, func() { _ = zr.Close() }
	case bytes.HasPrefix(magic, []byte{0x28, 0xb5, 0x2f, 0xfd}):
		return nil, Problem("the upload is compressed with zstd; upload it uncompressed, or gzipped")
	case bytes.HasPrefix(magic, []byte("PK\x03\x04")):
		return nil, Problem("the upload is a zip file; unzip it and upload the dump inside (gzipped is fine)")
	case bytes.HasPrefix(magic, []byte("BZh")), bytes.HasPrefix(magic, []byte{0xfd, '7', 'z', 'X', 'Z'}):
		return nil, Problem("the upload is compressed with bzip2 or xz; upload it uncompressed, or gzipped")
	}
	d.out = &counter{r: body}
	d.body = bufio.NewReaderSize(d.out, bufSize)
	head, err := d.body.Peek(512)
	if len(head) == 0 {
		d.Close()
		if err == nil || errors.Is(err, io.EOF) {
			return nil, Problem("the dump is empty")
		}
		return nil, readProblem(err)
	}
	// SQL may open with a long comment; the wider look finds its first
	// statement.
	wide, err := d.body.Peek(64 << 10)
	f, err := sniff(head, wide, err != nil, engine)
	if err != nil {
		d.Close()
		return nil, err
	}
	d.Format = f
	return d, nil
}

// sqlStarts are the first words a SQL dump without a tool's header may
// start with.
var sqlStarts = []string{"ALTER", "BEGIN", "COMMENT", "COPY", "CREATE", "DELETE", "DELIMITER", "DO", "DROP", "GRANT", "INSERT", "LOCK",
	"PRAGMA", "REPLACE", "REVOKE", "SELECT", "SET", "START", "TRUNCATE", "UNLOCK", "UPDATE", "USE", "WITH"}

// sqlStart says whether text starts as SQL: comments (--, #, /* */;
// MySQL's /*! is SQL) and then a statement's first word or a psql
// command. word is that first word, upper case, when there is one.
// whole says text is the entire upload, so ending inside comments or
// blanks is an empty script rather than something else. nested says
// block comments nest (Postgres) rather than end at the first */
// (MySQL).
func sqlStart(text []byte, whole, nested bool) (word string, ok bool) {
	s := text
	for {
		s = bytes.TrimLeft(s, " \t\r\n\ufeff")
		switch {
		case bytes.HasPrefix(s, []byte("/*!")), bytes.HasPrefix(s, []byte("\\")):
			return "", true
		case bytes.HasPrefix(s, []byte("--")), bytes.HasPrefix(s, []byte("#")):
			i := bytes.IndexByte(s, '\n')
			if i < 0 {
				return "", whole
			}
			s = s[i+1:]
			continue
		case bytes.HasPrefix(s, []byte("/*")):
			i := bytes.Index(s, []byte("*/")) + 2
			if nested {
				i = blockEnd(s)
			}
			if i < 2 {
				return "", whole
			}
			s = s[i:]
			continue
		}
		break
	}
	if len(s) == 0 {
		return "", whole
	}
	end := bytes.IndexFunc(s, func(r rune) bool { return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') })
	if end < 0 {
		if !whole {
			return "", false // a word cut off by the end of what was read
		}
		end = len(s)
	}
	word = strings.ToUpper(string(s[:end]))
	return word, slices.Contains(sqlStarts, word)
}

func sniff(head, wide []byte, whole bool, engine apitypes.BackupKind) (Format, error) {
	text := !bytes.ContainsRune(head, 0)
	word, sql := sqlStart(wide, whole, engine == apitypes.BackupPostgres)
	var found Format
	switch {
	case bytes.HasPrefix(head, []byte("PGDMP")):
		found = PostgresCustom
	case bytes.HasPrefix(head, []byte{0x6d, 0xe2, 0x99, 0x81}):
		found = MongoArchive
	case bytes.HasPrefix(head, []byte("REDIS")), bytes.HasPrefix(head, []byte("VALKEY")):
		found = RedisRDB
	case bytes.HasPrefix(head, []byte("SQLite format 3\x00")):
		return "", Problem("the upload is a SQLite database file, not a dump; dump it with `sqlite3 app.db .dump > app.sql` and import that")
	case len(head) > 262 && bytes.Equal(head[257:262], []byte("ustar")):
		return "", Problem("the upload is a tar archive; for Postgres, dump with pg_dump -Fc (custom) or as plain SQL")
	case text && !sql:
		return "", Problem("the upload is text but not SQL (it starts with neither a statement nor a comment); import a dump made by the database's own dump tool")
	case text && bytes.Contains(head, []byte("PostgreSQL database cluster dump")):
		return "", Problem("this is a pg_dumpall file of a whole server; import one database's dump (pg_dump), plain or custom (-Fc)")
	case text && bytes.Contains(head, []byte("PostgreSQL database dump")):
		found = PostgresSQL
	case text && (bytes.Contains(head, []byte("MySQL dump")) || bytes.Contains(head, []byte("MariaDB dump"))):
		found = MySQLSQL
	case text && word == "PRAGMA":
		found = LibSQLSQL
	case text:
		// SQL without a dump tool's header: the database says which.
		switch engine {
		case apitypes.BackupPostgres:
			return PostgresSQL, nil
		case apitypes.BackupMySQL:
			return MySQLSQL, nil
		case apitypes.BackupLibSQL:
			return LibSQLSQL, nil
		default:
		}
	}
	want := map[apitypes.BackupKind][]Format{
		apitypes.BackupPostgres: {PostgresSQL, PostgresCustom},
		apitypes.BackupMySQL:    {MySQLSQL},
		apitypes.BackupMongoDB:  {MongoArchive},
		apitypes.BackupRedis:    {RedisRDB},
		apitypes.BackupLibSQL:   {LibSQLSQL},
	}[engine]
	if slices.Contains(want, found) {
		return found, nil
	}
	if len(want) == 0 {
		return "", Problem(fmt.Sprintf("%s databases don't take imports", engine))
	}
	titles := make([]string, len(want))
	for i, w := range want {
		titles[i] = w.Title()
	}
	if found == "" {
		return "", Problem(fmt.Sprintf("the upload isn't a dump this database takes (%s)", strings.Join(titles, " or ")))
	}
	return "", Problem(fmt.Sprintf("the upload is a %s dump; this database takes %s", found.Title(), strings.Join(titles, " or ")))
}

// WriteTo streams the dump as the load job reads it: a Postgres plain
// dump filtered (pgFilter) and followed by the COMMIT of the job's
// transaction, which only a dump read to its end gets; anything else as
// it is.
func (d *Dump) WriteTo(w io.Writer) (int64, error) {
	cw := &countWriter{w: w}
	var err error
	switch d.Format {
	case PostgresSQL:
		if err = filterPostgres(cw, d.body); err == nil {
			_, err = io.WriteString(cw, "\nCOMMIT;\n")
		}
	case MySQLSQL:
		err = checkMySQL(cw, d.body)
	default:
		_, err = d.body.WriteTo(cw)
	}
	return cw.n, readProblem(err)
}

// checkMySQL copies a MySQL dump, refusing one that loads the server's
// own databases (mysqldump --all-databases): their users would replace
// the root login Dock reaches the database with.
func checkMySQL(w io.Writer, r *bufio.Reader) error {
	for {
		line, err := r.ReadSlice('\n')
		if bytes.HasPrefix(line, []byte("USE `mysql`")) || bytes.HasPrefix(line, []byte("USE `sys`")) {
			return Problem("the dump loads MySQL's own mysql database (mysqldump --all-databases); dump your databases with mysqldump --databases <names> instead")
		}
		if _, werr := w.Write(line); werr != nil {
			return werr
		}
		switch {
		case errors.Is(err, bufio.ErrBufferFull):
			if err := copyLine(w, r); err != nil {
				return err
			}
		case errors.Is(err, io.EOF):
			return nil
		case err != nil:
			return err
		}
	}
}

// copyLine copies the rest of a line longer than r's buffer.
func copyLine(w io.Writer, r *bufio.Reader) error {
	for {
		line, err := r.ReadSlice('\n')
		if _, werr := w.Write(line); werr != nil {
			return werr
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

// Uploaded is how many bytes of the upload were read; Size how many of
// the dump (after decompressing).
func (d *Dump) Uploaded() int64 { return d.raw.n }

// Size is how many bytes of the dump were read, after decompressing.
func (d *Dump) Size() int64 { return d.out.n }

// Close frees the decompressor.
func (d *Dump) Close() { d.end() }

func readProblem(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, gzip.ErrChecksum), errors.Is(err, gzip.ErrHeader), errors.Is(err, io.ErrUnexpectedEOF):
		return Problem("the upload is damaged or cut short: " + err.Error())
	}
	return err
}

type counter struct {
	r io.Reader
	n int64
}

func (c *counter) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

type countWriter struct {
	w io.Writer
	n int64
}

func (c *countWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

// Target is how the load job reaches the database (for libSQL, Password
// is its auth token). Redis is written into its volume instead, mounted
// at DataDir while it is stopped.
type Target struct {
	Host     string
	Port     int
	User     string
	Password string
	// Database is the Postgres database, or MySQL's default one (where
	// statements without a USE go), created anew.
	Database string
	// New says that the Postgres database is new and empty: what it has,
	// such as extensions its user can't make, stays.
	New     bool
	DataDir string
}

// MongoPasswordEnv carries the MongoDB password into the job, read from
// a file by the tools rather than their command line.
const MongoPasswordEnv = "DOCK_MONGO_PASSWORD"

// Env is the load job's environment for d into t.
func (d *Dump) Env(t Target) map[string]string {
	port := strconv.Itoa(t.Port)
	switch d.Format {
	case PostgresSQL, PostgresCustom:
		return map[string]string{
			"PGHOST": t.Host, "PGPORT": port, "PGUSER": t.User, "PGPASSWORD": t.Password, "PGDATABASE": t.Database,
			"DOCK_FORMAT": string(d.Format), "DOCK_NEW": map[bool]string{true: "1"}[t.New],
		}
	case MySQLSQL:
		return map[string]string{"DOCK_DB_HOST": t.Host, "DOCK_DB_PORT": port, "MYSQL_PWD": t.Password, "DOCK_DB_NAME": t.Database}
	case MongoArchive:
		return map[string]string{"DOCK_DB_HOST": t.Host, "DOCK_DB_PORT": port, "DOCK_DB_USER": t.User, MongoPasswordEnv: t.Password}
	case RedisRDB:
		return map[string]string{"DOCK_DATA": t.DataDir}
	case LibSQLSQL:
		return map[string]string{"DOCK_DB_HOST": t.Host, "DOCK_DB_PORT": port, restic.LibSQLToken: t.Password, restic.LibSQLReplace: "1"}
	}
	return nil
}

// Script is the load job's script for d. Every script reads the dump on
// standard input and fails on the first error.
func (d *Dump) Script() string {
	switch d.Format {
	case PostgresSQL, PostgresCustom:
		return shell + restic.PostgresQuiet + pgLoad
	case MySQLSQL:
		return shell + mysqlLoad
	case MongoArchive:
		return shell + mongoLoad
	case RedisRDB:
		return shell + redisLoad
	case LibSQLSQL:
		return shell + "cat > /tmp/dock-libsql-load.pl <<'PERL'\n" + restic.LibSQLLoad + "PERL\nperl /tmp/dock-libsql-load.pl\n"
	}
	return ""
}

const shell = `set -eu
if (set -o pipefail) 2>/dev/null; then set -o pipefail; fi
`

// pgClear empties the database inside the import's transaction: its
// large objects, publications and every schema but the system's are
// dropped, and public made anew as a new
// database has it (owned by pg_database_owner, usable by all), with
// pg_stat_statements again if it was there (the Data panel's query
// stats read it). Nothing is gone unless the import commits.
const pgClear = `DO $dock$
DECLARE
  s text;
  stats boolean := EXISTS (SELECT FROM pg_extension WHERE extname = 'pg_stat_statements');
BEGIN
  PERFORM lo_unlink(oid) FROM pg_largeobject_metadata;
  FOR s IN SELECT pubname FROM pg_publication LOOP
    EXECUTE format('DROP PUBLICATION %I', s);
  END LOOP;
  FOR s IN SELECT nspname FROM pg_namespace WHERE nspname NOT LIKE 'pg\_%' AND nspname <> 'information_schema' LOOP
    EXECUTE format('DROP SCHEMA %I CASCADE', s);
  END LOOP;
  CREATE SCHEMA public AUTHORIZATION pg_database_owner;
  GRANT USAGE ON SCHEMA public TO PUBLIC;
  IF stats THEN
    CREATE EXTENSION pg_stat_statements SCHEMA public;
  END IF;
END
$dock$;
`

// pgLoad runs the whole import as one transaction: a custom archive is
// turned into SQL by pg_restore (without owners and grants), whose
// success alone adds the COMMIT; a plain dump comes filtered, its COMMIT
// sent only once it was read to the end (Dump.WriteTo). psql leaving
// without a COMMIT (an error, a cut upload) rolls everything back. The
// session's keepalives end it within about 25 seconds when its client
// vanishes without closing (a cancelled job), so a cancel never leaves
// the transaction holding its locks. The clear locks every table until
// the commit, so apps wait for the import; its lock timeout makes it
// give up, rather than queue every app query behind it, when an app
// holds a table in a long transaction.
const pgLoad = `{
  printf 'SET client_min_messages = warning;\nSET tcp_keepalives_idle = 10;\nSET tcp_keepalives_interval = 5;\nSET tcp_keepalives_count = 3;\nSET lock_timeout = '"'"'10s'"'"';\nBEGIN;\n'
  [ -n "$DOCK_NEW" ] || cat <<'DOCKSQL'
` + pgClear + `DOCKSQL
  if [ "$DOCK_FORMAT" = postgres-custom ]; then
    pg_restore -f - --no-owner --no-acl || { : >/tmp/dock-restore-failed; exit 1; }
    printf '\nCOMMIT;\n'
  else
    cat
  fi
} | psql -X -q -v ON_ERROR_STOP=1 -f - >/dev/null
[ ! -e /tmp/dock-restore-failed ]
`

// mysqlLoad drops every database but the server's own, creates the
// default one anew and loads the dump into it. Not one transaction:
// MySQL commits each CREATE and DROP at once.
const mysqlLoad = `CLIENT="$(command -v mariadb || command -v mysql)"
AT="-h $DOCK_DB_HOST -P $DOCK_DB_PORT -u root"
cat > /tmp/dock-list.sql <<'DOCKSQL'
SELECT CONCAT('DROP DATABASE ` + "`" + `', REPLACE(schema_name, '` + "`', '``'" + `), '` + "`" + `;') FROM information_schema.schemata
WHERE schema_name NOT IN ('mysql', 'sys', 'information_schema', 'performance_schema');
DOCKSQL
$CLIENT $AT -N -B -r < /tmp/dock-list.sql > /tmp/dock-drop.sql
$CLIENT $AT < /tmp/dock-drop.sql
printf 'CREATE DATABASE ` + "`%s`" + `;\n' "$(printf '%s' "$DOCK_DB_NAME" | sed 's/` + "`/``" + `/g')" | $CLIENT $AT
$CLIENT $AT "$DOCK_DB_NAME"
`

// mongoLoad drops every database but admin, config and local, then
// restores the archive (leaving out admin and config, whose users and
// settings are the server's own).
const mongoLoad = `umask 077
printf "password: '%s'\n" "$(printf '%s' "$` + MongoPasswordEnv + `" | sed "s/'/''/g")" > /tmp/dock-mongo.yaml
mongosh --quiet --nodb --eval '
const e = process.env;
const m = new Mongo("mongodb://" + encodeURIComponent(e.DOCK_DB_USER) + ":" + encodeURIComponent(e.` + MongoPasswordEnv + `) + "@" + e.DOCK_DB_HOST + ":" + e.DOCK_DB_PORT + "/?authSource=admin");
m.getDBNames().filter(n => !["admin", "config", "local"].includes(n)).forEach(n => m.getDB(n).dropDatabase());
' >/dev/null
mongorestore --host="$DOCK_DB_HOST" --port="$DOCK_DB_PORT" --authenticationDatabase=admin --config=/tmp/dock-mongo.yaml --username="$DOCK_DB_USER" \
  --archive --drop --nsExclude='admin.*' --nsExclude='config.*' --nsExclude='local.*' --stopOnError --quiet
`

// redisLoad writes the RDB as the AOF base of the stopped server's
// volume (Redis with appendonly reads its AOF, not a plain dump.rdb),
// replacing what was there once the server's own checker read it whole.
const redisLoad = `cd "$DOCK_DATA"
rm -rf appendonlydir.new
mkdir appendonlydir.new
cat > appendonlydir.new/appendonly.aof.1.base.rdb
if ! "$(command -v valkey-check-rdb || command -v redis-check-rdb)" appendonlydir.new/appendonly.aof.1.base.rdb > /tmp/dock-check.out 2>&1; then
  rm -rf appendonlydir.new
  tail -n 4 /tmp/dock-check.out >&2
  echo "the server can't load this RDB (cut short, or from a newer version)" >&2
  exit 1
fi
printf 'file appendonly.aof.1.base.rdb seq 1 type b\n' > appendonlydir.new/appendonly.aof.manifest
rm -rf appendonlydir dump.rdb
mv appendonlydir.new appendonlydir
`
