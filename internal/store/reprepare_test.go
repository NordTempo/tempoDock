package store_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"unsafe"

	"modernc.org/libc"
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/NordTempo/tempoDock/internal/store/storetest"
)

// TestNoQueryIsReprepared runs every generated query on the migrated
// schema and fails for one SQLite re-prepares on each call. It does that
// when the planner reads a bound value: LIMIT ?, LIKE ?, or any
// parameter it compares with a partial index's WHERE (col = ? on a table
// with a partial index). modernc's SQLite then re-parses and re-plans the
// statement on every execution, which costs what preparing saved,
// through a libc malloc with one global lock (BenchmarkPreparedQuery,
// docs/performance.md).
func TestNoQueryIsReprepared(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dock.db")
	if err := storetest.Open(t, path).Close(); err != nil {
		t.Fatal(err)
	}
	queries := generatedQueries(t)
	if len(queries) < 100 {
		t.Fatalf("found %d generated queries; is the parser still reading *.sql.go?", len(queries))
	}

	tls := libc.NewTLS()
	defer tls.Close()
	cstr := func(s string) uintptr {
		p, err := libc.CString(s)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { libc.Xfree(tls, p) })
		return p
	}
	out := uintptr(unsafe.Pointer(&sqliteOut))
	if rc := sqlite3.Xsqlite3_open_v2(tls, cstr(path), out, sqlite3.SQLITE_OPEN_READWRITE, 0); rc != sqlite3.SQLITE_OK {
		t.Fatalf("open %s: %d", path, rc)
	}
	db := sqliteOut
	defer sqlite3.Xsqlite3_close_v2(tls, db)
	exec := func(sql string) {
		if rc := sqlite3.Xsqlite3_exec(tls, db, cstr(sql), 0, 0, 0); rc != sqlite3.SQLITE_OK {
			t.Fatalf("%s: %d", sql, rc)
		}
	}

	for _, q := range queries {
		if rc := sqlite3.Xsqlite3_prepare_v2(tls, db, cstr(q.sql), -1, out, 0); rc != sqlite3.SQLITE_OK {
			t.Errorf("%s (%s): prepare: %d", q.name, q.file, rc)
			continue
		}
		stmt := sqliteOut
		// Binding a parameter the plan depends on marks the statement
		// expired; the next step re-prepares it. One run, rolled back,
		// shows it.
		exec("SAVEPOINT reprepare")
		for i := range sqlite3.Xsqlite3_bind_parameter_count(tls, stmt) {
			sqlite3.Xsqlite3_bind_int64(tls, stmt, i+1, 1)
		}
		sqlite3.Xsqlite3_step(tls, stmt)
		n := sqlite3.Xsqlite3_stmt_status(tls, stmt, sqlite3.SQLITE_STMTSTATUS_REPREPARE, 0)
		sqlite3.Xsqlite3_finalize(tls, stmt)
		exec("ROLLBACK TO reprepare; RELEASE reprepare")
		if n > 0 {
			t.Errorf("%s (queries/%s) is re-prepared on every call: SQLite's planner reads one of its parameters. "+
				"Write the parameter it compares as +? or +sqlc.arg(x) (`col = +?`, `LIMIT +?`; the index is still used), "+
				"CAST(? AS INTEGER) if sqlc can't infer a type through the plus, a range (`col >= ? AND col < ?`) instead of LIKE, "+
				"and sqlc.slice only where the list is short and rare. Then go generate ./internal/store.", q.name, q.file)
		}
	}
}

// sqliteOut receives the handles SQLite hands back through a pointer.
// modernc's C is Go and writes through the address directly; a package
// variable stays where it is, where a local could sit on a stack that
// moves during the call.
var sqliteOut uintptr

// generatedQuery is one query sqlc generated: its name, its source file in
// queries/ and its SQL as the store runs it.
type generatedQuery struct{ name, file, sql string }

// sliceParam is sqlc.slice's placeholder, which the generated code
// expands to one ? per item at run time.
var sliceParam = regexp.MustCompile(`/\*SLICE:\w+\*/\?`)

// generatedQueries reads the SQL constants from the generated *.sql.go.
func generatedQueries(t *testing.T) []generatedQuery {
	files, err := filepath.Glob("*.sql.go")
	if err != nil {
		t.Fatal(err)
	}
	var queries []generatedQuery
	fset := token.NewFileSet()
	for _, file := range files {
		f, err := parser.ParseFile(fset, file, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			sql, err := strconv.Unquote(lit.Value)
			if err != nil {
				t.Fatal(err)
			}
			header, _, _ := strings.Cut(sql, "\n")
			name, ok := strings.CutPrefix(header, "-- name: ")
			if !ok {
				return true
			}
			name, _, _ = strings.Cut(name, " ")
			queries = append(queries, generatedQuery{
				name: name,
				file: strings.TrimSuffix(file, ".go"),
				sql:  sliceParam.ReplaceAllString(sql, "?"),
			})
			return true
		})
	}
	return queries
}
