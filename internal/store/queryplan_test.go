package store_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"unsafe"

	"modernc.org/libc"
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/NordTempo/tempoDock/internal/store/storetest"
)

// growingTables are the tables whose rows pile up over time (a row per
// deploy, event, request bucket or check) rather than per thing a person
// set up. A query that reads one of them without an index gets slower for
// as long as Dock runs.
var growingTables = map[string]bool{
	"alerts": true, "audit_details": true, "audit_events": true,
	"backup_checks": true, "backup_logs": true, "backups": true, "changesets": true,
	"diagnoses": true, "email_outbox": true,
	"error_counts": true, "error_issues": true, "git_deliveries": true, "image_findings": true,
	"password_resets": true, "release_events": true, "releases": true, "server_stats": true,
	"service_runs": true, "service_stats": true, "sessions": true, "status_incidents": true,
	"status_updates": true, "traffic_bots": true, "traffic_paths": true, "traffic_stats": true,
	"traffic_visitors": true, "uptime_events": true, "uptime_stats": true, "variables": true,
	"volume_snapshots": true,
}

// scansAllowed are the queries that read a growing table whole on purpose,
// with why that is fine. Keep it short: an index is almost always the fix.
var scansAllowed = map[string]string{
	"ListOpenAlerts":        "read once when the daemon starts",
	"ListCarriedVariables":  "runs once per database, to reseal values",
	"DetachBaseBackupsWAL":  "runs once after a backup move",
	"ListOldestAuditEvents": "reads in id order and stops at its LIMIT",
	"ListEmail":             "reads in id order and stops at its LIMIT",
	"ListKeptDigests":       "registry pruning, at most hourly, reads each release once",
	"EmailCounts":           "the console's email settings, on view; retention trims the outbox",
}

// TestNoQueryScansAGrowingTable runs EXPLAIN QUERY PLAN on every generated
// query against the migrated schema and fails for a full SCAN of a table
// in growingTables. Scanning a partial
// index (SCAN x USING INDEX open_rows) is fine: it reads only the open
// subset.
func TestNoQueryScansAGrowingTable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dock.db")
	if err := storetest.Open(t, path).Close(); err != nil {
		t.Fatal(err)
	}
	explain := queryPlanner(t, path)

	created := createdTables(t)
	for g := range growingTables {
		if !created[g] {
			t.Errorf("growingTables names %s, which no migration creates: remove it or fix the name", g)
		}
	}
	for name := range scansAllowed {
		if !strings.Contains(queriesText(t), "-- name: "+name+" ") {
			t.Errorf("scansAllowed names %s, which is no longer a query: remove it", name)
		}
	}

	for _, q := range generatedQueries(t) {
		if _, ok := scansAllowed[q.name]; ok {
			continue
		}
		aliases := tableAliases(q.sql)
		for _, detail := range explain(q) {
			m := fullScan.FindStringSubmatch(detail)
			if m == nil {
				continue
			}
			table := m[1]
			if real, ok := aliases[table]; ok {
				table = real
			}
			if growingTables[table] {
				t.Errorf("%s (queries/%s) reads all of %s (%q), a table that grows for as long as Dock runs. "+
					"Add an index for its filter in a migration (a partial index for an open subset, "+
					"like `CREATE INDEX x ON t (id) WHERE done_at IS NULL`), or, if the query reads every row "+
					"on purpose and rarely, add it to scansAllowed in queryplan_test.go with why.",
					q.name, q.file, table, detail)
			}
		}
	}
}

// queryPlanner opens the database at path through SQLite's C API, which
// leaves unbound parameters NULL, and returns a function giving the
// detail column of a query's EXPLAIN QUERY PLAN.
func queryPlanner(t *testing.T, path string) func(generatedQuery) []string {
	tls := libc.NewTLS()
	t.Cleanup(tls.Close)
	cstr := func(s string) uintptr {
		p, err := libc.CString(s)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { libc.Xfree(tls, p) })
		return p
	}
	out := uintptr(unsafe.Pointer(&sqliteOut))
	if rc := sqlite3.Xsqlite3_open_v2(tls, cstr(path), out, sqlite3.SQLITE_OPEN_READONLY, 0); rc != sqlite3.SQLITE_OK {
		t.Fatalf("open %s: %d", path, rc)
	}
	db := sqliteOut
	t.Cleanup(func() { sqlite3.Xsqlite3_close_v2(tls, db) })
	return func(q generatedQuery) []string {
		if rc := sqlite3.Xsqlite3_prepare_v2(tls, db, cstr("EXPLAIN QUERY PLAN "+q.sql), -1, out, 0); rc != sqlite3.SQLITE_OK {
			t.Errorf("%s (queries/%s): explain: %d", q.name, q.file, rc)
			return nil
		}
		stmt := sqliteOut
		defer sqlite3.Xsqlite3_finalize(tls, stmt)
		var details []string
		for sqlite3.Xsqlite3_step(tls, stmt) == sqlite3.SQLITE_ROW {
			details = append(details, libc.GoString(sqlite3.Xsqlite3_column_text(tls, stmt, 3)))
		}
		return details
	}
}

// fullScan matches a plan step that reads a whole table: SCAN with no
// index. A scan of an index may be of a partial one, which the plan
// doesn't say, so it passes.
var fullScan = regexp.MustCompile(`^SCAN (\w+)$`)

// aliasRef matches `FROM table alias` and `JOIN table alias`, the forms
// the queries use.
var aliasRef = regexp.MustCompile(`(?i)\b(?:FROM|JOIN)\s+(\w+)\s+(?:AS\s+)?(\w+)`)

// tableAliases maps each alias a query declares to its table, since a
// plan names a table by its alias.
func tableAliases(sql string) map[string]string {
	out := map[string]string{}
	for _, m := range aliasRef.FindAllStringSubmatch(sql, -1) {
		switch strings.ToUpper(m[2]) {
		case "WHERE", "ON", "JOIN", "LEFT", "INNER", "GROUP", "ORDER", "LIMIT", "USING", "SET", "VALUES", "CROSS", "UNION":
			continue
		}
		out[m[2]] = m[1]
	}
	return out
}

// createdTables names every table a migration creates.
func createdTables(t *testing.T) map[string]bool {
	files, err := filepath.Glob(filepath.Join("migrations", "*.sql"))
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`(?i)CREATE TABLE (?:IF NOT EXISTS )?(\w+)`)
	out := map[string]bool{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range re.FindAllStringSubmatch(string(b), -1) {
			out[m[1]] = true
		}
	}
	return out
}

// queriesText is every file in queries/, for checking names exist.
func queriesText(t *testing.T) string {
	files, err := filepath.Glob(filepath.Join("queries", "*.sql"))
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(data)
	}
	return b.String()
}
