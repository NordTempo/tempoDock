package store_test

import (
	"database/sql"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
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
	"outgoing_answers": true, "outgoing_paths": true, "outgoing_stats": true,
	"password_resets": true, "release_events": true, "releases": true, "server_stats": true,
	"service_runs": true, "service_stats": true, "sessions": true, "status_incidents": true,
	"status_updates": true, "traffic_bots": true, "traffic_paths": true, "traffic_stats": true,
	"traffic_visitors": true, "uptime_events": true, "uptime_stats": true, "variables": true,
	"volume_snapshots": true,
}

// scansAllowed are the queries that read a growing table whole on purpose,
// with why that is fine. Keep it short: an index is almost always the fix.
var scansAllowed = map[string]string{
	"ListOpenAlerts":             "read once when the daemon starts",
	"RenameEnvironmentAlerts":    "a rename, by hand; retention trims closed alerts",
	"ListCarriedVariables":       "runs once per database, to reseal values",
	"DetachBaseBackupsWAL":       "runs once after a backup move",
	"ListOldestAuditEvents":      "reads in id order and stops at its LIMIT",
	"ListEmail":                  "reads in id order and stops at its LIMIT",
	"ListKeptDigests":            "registry pruning, at most hourly, reads each release once",
	"EmailCounts":                "the console's email settings, on view; retention trims the outbox",
	"ListBackupRepositories":     "the Backups page's repositories, on view; a few rows per service and day",
	"ListLatestScheduledBackups": "the backup scheduler, once per pass when a backup falls due",
}

// TestNoQueryScansAGrowingTable runs EXPLAIN QUERY PLAN on every generated
// query against the migrated schema and fails for a SCAN of a table in
// growingTables, bare or through an index that covers every row. Scanning
// a partial index (SCAN x USING INDEX open_rows) is fine: it reads only
// the open subset.
func TestNoQueryScansAGrowingTable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dock.db")
	if err := storetest.Open(t, path).Close(); err != nil {
		t.Fatal(err)
	}
	explain := queryPlanner(t, path)
	partial := partialIndexes(t, path)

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
			if m[2] != "" && partial[m[2]] {
				continue
			}
			table := m[1]
			if aliased, ok := aliases[table]; ok {
				table = aliased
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

// TestServiceStatsReadsOneRowAPoint checks that a service's chart finds
// each of its points by the whole key. By res and at alone it would read
// every other service's points too.
func TestServiceStatsReadsOneRowAPoint(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dock.db")
	if err := storetest.Open(t, path).Close(); err != nil {
		t.Fatal(err)
	}
	queries := generatedQueries(t)
	i := slices.IndexFunc(queries, func(q generatedQuery) bool { return q.name == "ListServiceStats" })
	if i < 0 {
		t.Fatal("ListServiceStats is no longer a query: remove this test or fix the name")
	}
	plan := queryPlanner(t, path)(queries[i])
	if !slices.ContainsFunc(plan, func(step string) bool {
		return strings.HasPrefix(step, "SEARCH s USING PRIMARY KEY (res=? AND at=? AND service_id=?)")
	}) {
		t.Errorf("ListServiceStats doesn't look its points up by (res, at, service_id):\n%s", strings.Join(plan, "\n"))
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

// fullScan matches a plan step that reads a table in full: SCAN, with no
// index or through one (m[2]), which may be partial: the plan doesn't say.
var fullScan = regexp.MustCompile(`^SCAN (\w+)(?: USING (?:COVERING )?INDEX (\w+))?$`)

// partialIndexes names the indexes in the database at path that have a
// WHERE clause, so scanning one reads only its subset.
func partialIndexes(t *testing.T, path string) map[string]bool {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	rows, err := db.Query(`SELECT il.name FROM sqlite_master, pragma_index_list(sqlite_master.name) AS il
		WHERE sqlite_master.type = 'table' AND il.partial = 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		out[name] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// sqlToken splits a query into words, commas and parentheses, dropping
// other punctuation and spaces.
var sqlToken = regexp.MustCompile(`\w+|[,()]`)

// sqlComment matches a block or line comment, whose punctuation isn't
// the query's.
var sqlComment = regexp.MustCompile(`(?s)/\*.*?\*/|--[^\n]*`)

// tableAliases maps each alias a query declares (`FROM table alias`,
// `JOIN table AS alias`, `FROM a x JOIN b y ON ..., c z`) to its table,
// since a plan names a table by its alias.
func tableAliases(sql string) map[string]string {
	out := map[string]string{}
	toks := sqlToken.FindAllString(sqlComment.ReplaceAllString(sql, " "), -1)
	keyword := func(tok string) bool {
		switch strings.ToUpper(tok) {
		case "WHERE", "ON", "JOIN", "LEFT", "INNER", "GROUP", "ORDER", "LIMIT", "USING", "SET", "VALUES", "CROSS",
			"UNION", "NATURAL", "OUTER", "HAVING", "WINDOW", "RETURNING", "EXCEPT", "INTERSECT", "SELECT",
			"AND", "OR", "NOT", "IS", "IN", ",", "(", ")":
			return true
		}
		return false
	}
	// froms holds the parenthesis depth of each FROM list still open; a
	// comma at the innermost one's depth starts its next table.
	var froms []int
	depth := 0
	for i := 0; i+1 < len(toks); i++ {
		tok := strings.ToUpper(toks[i])
		inFrom := len(froms) > 0 && froms[len(froms)-1] == depth
		switch tok {
		case "(":
			depth++
			continue
		case ")":
			depth--
			for len(froms) > 0 && froms[len(froms)-1] > depth {
				froms = froms[:len(froms)-1]
			}
			continue
		case "FROM":
			if !inFrom {
				froms = append(froms, depth)
			}
		case "JOIN":
		case ",":
			if !inFrom {
				continue
			}
		case "WHERE", "GROUP", "ORDER", "LIMIT", "HAVING", "WINDOW", "RETURNING", "UNION", "EXCEPT", "INTERSECT",
			"SET", "VALUES":
			if inFrom {
				froms = froms[:len(froms)-1]
			}
			continue
		default:
			continue
		}
		table, j := toks[i+1], i+2
		if j < len(toks) && strings.EqualFold(toks[j], "AS") {
			j++
		}
		if j < len(toks) && !keyword(toks[j]) && !keyword(table) {
			out[toks[j]] = table
		}
	}
	return out
}

// TestTableAliases covers the FROM and JOIN forms tableAliases reads.
func TestTableAliases(t *testing.T) {
	for q, want := range map[string]map[string]string{
		"SELECT * FROM services s, audit_events a WHERE a.x IN (1, 2)":                    {"s": "services", "a": "audit_events"},
		"SELECT e.* FROM services JOIN audit_events e ON 1=1":                             {"e": "audit_events"},
		"FROM services s JOIN projects p ON p.id = s.project_id, audit_events a":          {"s": "services", "p": "projects", "a": "audit_events"},
		"FROM services s JOIN projects p ON p.id IN (1, 2), audit_events a":               {"s": "services", "p": "projects", "a": "audit_events"},
		"SELECT a, b c FROM t AS x GROUP BY a, b":                                         {"x": "t"},
		"SELECT * FROM t x WHERE id IN (SELECT max(id) FROM u v GROUP BY a, b)":           {"x": "t", "v": "u"},
		"SELECT a.* FROM audit_events a /* , sqlite_schema a */":                          {"a": "audit_events"},
		"FROM a x JOIN (SELECT id FROM b y WHERE k = 1) z ON z.id = x.id, audit_events e": {"x": "a", "y": "b", "e": "audit_events"},
	} {
		if got := tableAliases(q); !maps.Equal(got, want) {
			t.Errorf("%s: got %v, want %v", q, got, want)
		}
	}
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
