package store

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// dataFixture is a store with one server, project "shop" (environments
// staging and production, a postgres service in staging) and a user.
type dataFixture struct {
	s             *Store
	project       Project
	staging, prod Environment
	svc           Service
	user          User
}

func newDataFixture(t *testing.T) dataFixture {
	t.Helper()
	ctx := context.Background()
	s := openMigrated(t, filepath.Join(t.TempDir(), "p.db"))
	t.Cleanup(func() { _ = s.Close() })
	srv, err := s.CreateServer(ctx, CreateServerParams{Name: "local", Local: true})
	if err != nil {
		t.Fatal(err)
	}
	f := dataFixture{s: s}
	f.project, _ = s.CreateProject(ctx, CreateProjectParams{OrgID: testOrg(t, s), Name: "shop"})
	f.staging, _ = s.CreateEnvironment(ctx, CreateEnvironmentParams{ProjectID: f.project.ID, Name: "staging", Kind: "non_production", ServerID: srv.ID})
	f.prod, _ = s.CreateEnvironment(ctx, CreateEnvironmentParams{ProjectID: f.project.ID, Name: "production", Kind: "production", ServerID: srv.ID})
	if f.svc, err = s.CreateService(ctx, CreateServiceParams{EnvironmentID: f.staging.ID, Name: "postgres", Image: "postgres:16"}); err != nil {
		t.Fatal(err)
	}
	if f.user, err = s.CreateUser(ctx, CreateUserParams{Email: "a@example.com", Name: "A", PasswordHash: "x"}); err != nil {
		t.Fatal(err)
	}
	return f
}

// openBefore creates a database migrated up to (not including) the
// migration whose name ends in suffix, with the given rows, like an install
// from before it.
func openBefore(t *testing.T, suffix string, rows ...string) string {
	t.Helper()
	images, err := beforeEach()
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(images, func(m beforeMigration) bool { return strings.HasSuffix(m.name, suffix) })
	if i < 0 {
		t.Fatalf("no migration %s", suffix)
	}
	path := filepath.Join(t.TempDir(), "old.db")
	if err := os.WriteFile(path, images[i].db, 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	for _, stmt := range rows {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

// beforeMigration is a database as it was before the migration name.
type beforeMigration struct {
	name string
	db   []byte
}

// beforeEach applies every migration once per test binary and returns the
// database from before each, in order.
var beforeEach = sync.OnceValues(func() ([]beforeMigration, error) {
	dir, err := os.MkdirTemp("", "store-before-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	path := filepath.Join(dir, "p.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()
	names, err := fs.Glob(migrations, "migrations/*.sql")
	if err != nil {
		return nil, err
	}
	slices.Sort(names)
	if _, err := db.Exec("PRAGMA user_version = 0"); err != nil {
		return nil, err
	}
	var images []beforeMigration
	for _, name := range names {
		image, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		images = append(images, beforeMigration{name, image})
		body, err := migrations.ReadFile(name)
		if err != nil {
			return nil, err
		}
		num, _, _ := strings.Cut(strings.TrimPrefix(name, "migrations/"), "_")
		version, err := strconv.Atoi(num)
		if err != nil {
			return nil, err
		}
		if _, err := db.Exec(string(body) + "\n;PRAGMA user_version = " + strconv.Itoa(version)); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
	}
	return images, nil
})

// openMigrated opens a new database with every migration applied, as Open
// does but from a copy made once per test binary. The package's own tests
// can't use storetest, which imports it.
func openMigrated(t *testing.T, path string) *Store {
	t.Helper()
	image, err := migratedImage()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, image, 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

var migratedImage = sync.OnceValues(func() ([]byte, error) {
	dir, err := os.MkdirTemp("", "store-migrated-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	path := filepath.Join(dir, "p.db")
	s, err := Open(context.Background(), path)
	if err != nil {
		return nil, err
	}
	if err := s.Close(); err != nil {
		return nil, err
	}
	return os.ReadFile(path)
})

// A pending changeset is decided once; expired ones can't be decided and
// the sweep marks them.
func TestChangesetLifecycle(t *testing.T) {
	ctx := context.Background()
	f := newDataFixture(t)
	s := f.s
	t0 := time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC)
	create := func(created time.Time) Changeset {
		t.Helper()
		cs, err := s.CreateChangeset(ctx, CreateChangesetParams{
			ServiceID: f.svc.ID, Author: "agent", AuthorKind: "token", Changes: `[{"op":"insert"},{"op":"delete"}]`, Sql: "BEGIN; COMMIT;",
			CreatedAt: created, ExpiresAt: created.Add(7 * 24 * time.Hour),
		})
		if err != nil {
			t.Fatal(err)
		}
		return cs
	}
	a, old := create(t0), create(t0.Add(-8*24*time.Hour))

	if _, err := s.GetChangeset(ctx, GetChangesetParams{ID: a.ID, ServiceID: f.svc.ID + 1}); !IsNotFound(err) {
		t.Errorf("changeset read through another service: %v", err)
	}
	decide := func(id int64, status string) (Changeset, error) {
		at := t0.Add(time.Hour)
		return s.DecideChangeset(ctx, DecideChangesetParams{ID: id, Status: status, DecidedAt: &at, DecidedBy: "admin", RowsAffected: "[1]"})
	}
	if cs, err := decide(a.ID, "committed"); err != nil || cs.Status != "committed" || cs.DecidedBy != "admin" {
		t.Fatalf("commit = %+v, %v", cs, err)
	}
	if _, err := decide(a.ID, "rejected"); !IsNotFound(err) {
		t.Errorf("second decision: err = %v, want not found", err)
	}
	if _, err := decide(old.ID, "committed"); !IsNotFound(err) {
		t.Errorf("deciding an expired changeset: err = %v, want not found", err)
	}

	if n, err := s.ExpireChangesets(ctx, t0); err != nil || n != 1 {
		t.Fatalf("expire = %d, %v; want 1", n, err)
	}
	got, _ := s.GetChangeset(ctx, GetChangesetParams{ID: old.ID, ServiceID: f.svc.ID})
	if got.Status != "expired" || got.DecidedAt == nil || !got.DecidedAt.Equal(old.ExpiresAt) {
		t.Errorf("expired changeset = %+v", got)
	}
	if pending, _ := s.ListPendingChangesets(ctx, f.svc.ID); len(pending) != 0 {
		t.Errorf("pending = %+v", pending)
	}
	all, _ := s.ListChangesets(ctx, ListChangesetsParams{ServiceID: f.svc.ID, BeforeID: math.MaxInt64, MaxRows: 10})
	if len(all) != 2 || all[0].ID != old.ID || all[0].ChangeCount != 2 {
		t.Errorf("changesets = %+v, want newest first with 2 changes each", all)
	}
}

// Saved queries are per user and database: saving under a name replaces,
// other users can't touch them, and deleting the user removes them.
func TestSavedQueries(t *testing.T) {
	ctx := context.Background()
	f := newDataFixture(t)
	s := f.s
	t0 := time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC)
	other, _ := s.CreateUser(ctx, CreateUserParams{Email: "b@example.com", Name: "B", PasswordHash: "x"})

	q, err := s.SaveQuery(ctx, SaveQueryParams{ServiceID: f.svc.ID, UserID: f.user.ID, Name: "paid", Sql: "select 1", Now: t0})
	if err != nil {
		t.Fatal(err)
	}
	again, err := s.SaveQuery(ctx, SaveQueryParams{ServiceID: f.svc.ID, UserID: f.user.ID, Name: "paid", Sql: "select 2", Now: t0.Add(time.Minute)})
	if err != nil || again.ID != q.ID || again.Sql != "select 2" || !again.CreatedAt.Equal(t0) {
		t.Errorf("save under the same name = %+v, %v; want the same query replaced", again, err)
	}
	if _, err := s.UpdateSavedQuery(ctx, UpdateSavedQueryParams{ID: q.ID, ServiceID: f.svc.ID, UserID: other.ID, Name: "x", Sql: "y", Now: t0}); !IsNotFound(err) {
		t.Errorf("another user's update: err = %v, want not found", err)
	}
	if n, _ := s.DeleteSavedQuery(ctx, DeleteSavedQueryParams{ID: q.ID, ServiceID: f.svc.ID, UserID: other.ID}); n != 0 {
		t.Error("another user deleted the query")
	}

	if err := s.DeleteUser(ctx, f.user.ID); err != nil {
		t.Fatal(err)
	}
	if left, _ := s.ListSavedQueries(ctx, ListSavedQueriesParams{ServiceID: f.svc.ID, UserID: f.user.ID}); len(left) != 0 {
		t.Errorf("saved queries of a deleted user: %+v", left)
	}
}

// Query history is one actor's data.query events on one database, with
// their details, newest first.
func TestDataQueryHistory(t *testing.T) {
	ctx := context.Background()
	f := newDataFixture(t)
	s := f.s
	target, tokenID := "shop/staging/postgres", int64(7)
	add := func(action, target string, userID, tokenID *int64, sql string) int64 {
		t.Helper()
		var id int64
		err := s.Tx(ctx, func(q *Queries) error {
			detail, err := q.AddAuditDetail(ctx, AddAuditDetailParams{Sql: sql, Rows: 1, Outcome: "ok"})
			if err != nil {
				return err
			}
			ev, err := q.AddAuditEventWithDetail(ctx, AddAuditEventWithDetailParams{
				Actor: "a", ActorKind: "user", UserID: userID, TokenID: tokenID, Action: action, EnvironmentID: &f.staging.ID,
				Target: target, Summary: "query", CreatedAt: time.Now(), DetailID: &detail,
			})
			id = ev.ID
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	first := add("data.query", target, &f.user.ID, nil, "select 1")
	second := add("data.query", target, &f.user.ID, nil, "select 2")
	add("data.query", target, nil, &tokenID, "select token")
	add("data.query", "shop/staging/other", &f.user.ID, nil, "select other")
	add("data.commit", target, &f.user.ID, nil, "update")

	if _, err := s.RenameProject(ctx, RenameProjectParams{ID: f.project.ID, Name: "storefront"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RenameEnvironment(ctx, RenameEnvironmentParams{ID: f.staging.ID, Name: "next"}); err != nil {
		t.Fatal(err)
	}
	rows, err := s.ListDataQueryHistory(ctx, ListDataQueryHistoryParams{EnvironmentID: &f.staging.ID, Service: "/postgres", UserID: &f.user.ID, BeforeID: math.MaxInt64, MaxRows: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].AuditID != second || rows[0].AuditDetail.Sql != "select 2" || rows[1].AuditID != first {
		t.Errorf("history = %+v, want select 2, select 1", rows)
	}
	page, _ := s.ListDataQueryHistory(ctx, ListDataQueryHistoryParams{EnvironmentID: &f.staging.ID, Service: "/postgres", UserID: &f.user.ID, BeforeID: second, MaxRows: 10})
	if len(page) != 1 || page[0].AuditID != first {
		t.Errorf("history before %d = %+v", second, page)
	}
	tok, _ := s.ListDataQueryHistory(ctx, ListDataQueryHistoryParams{EnvironmentID: &f.staging.ID, Service: "/postgres", TokenID: &tokenID, BeforeID: math.MaxInt64, MaxRows: 10})
	if len(tok) != 1 || tok[0].AuditDetail.Sql != "select token" {
		t.Errorf("token history = %+v", tok)
	}
}

// Every data query reads through an index: no table scans and no sorting
// in a temporary b-tree. Run with -v to see the plans.
func TestDataQueryPlans(t *testing.T) {
	f := newDataFixture(t)
	now := time.Now()
	checkPlans(t, f.s, []planCase{
		{"GetDataAccess", getDataAccess, []any{1}},
		{"SetDataGrantsSyncedHash", setDataGrantsSyncedHash, []any{"h", 1}},
		{"ListSensitiveColumns", listSensitiveColumns, []any{1}},
		{"DeleteSensitiveColumns", deleteSensitiveColumns, []any{1}},
		{"ListSavedQueries", listSavedQueries, []any{1, 1}},
		{"UpdateSavedQuery", updateSavedQuery, []any{"n", "s", now, 1, 1, 1}},
		{"DeleteSavedQuery", deleteSavedQuery, []any{1, 1, 1}},
		{"GetChangeset", getChangeset, []any{1, 1}},
		{"ListChangesets", listChangesets, []any{1, math.MaxInt64, 50}},
		{"ListPendingChangesets", listPendingChangesets, []any{1}},
		{"DecideChangeset", decideChangeset, []any{"committed", now, "a", "", "", "", 1}},
		{"ExpireChangesets", expireChangesets, []any{now}},
		{"ExpireServiceChangesets", expireServiceChangesets, []any{now, "r", 1}},
		{"GetAuditDetail", getAuditDetail, []any{1}},
		{"GetAuditEventByDetail", getAuditEventByDetail, []any{1}},
		{"ListDataQueryHistory", listDataQueryHistory, []any{f.staging.ID, "/postgres", 1, nil, math.MaxInt64, nil, nil, 50}},
		{"SetServiceDatabaseSettings", setServiceDatabaseSettings, []any{"", "", 1}},
		{"ListOrgDataPolicyRules", listOrgDataPolicyRules, []any{1}},
		{"ListOrgAgentTokens", listOrgAgentTokens, []any{1}},
	})
}

// planCase is one query for checkPlans: its SQL and arguments to plan it with.
type planCase struct {
	name string
	sql  string
	args []any
}

// checkPlans fails the test for every query whose plan scans a table or
// sorts in a temporary b-tree. Reading a JSON array argument (json_each)
// is no table scan. Run with -v to see the plans.
func checkPlans(t *testing.T, s *Store, cases []planCase) {
	t.Helper()
	for _, tc := range cases {
		rows, err := s.DB.Query("EXPLAIN QUERY PLAN "+tc.sql, tc.args...)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		var plan []string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, detail)
		}
		_ = rows.Close()
		t.Logf("%s: %s", tc.name, strings.Join(plan, "; "))
		for _, step := range plan {
			if strings.HasPrefix(step, "SCAN") && !strings.HasPrefix(step, "SCAN json_each ") || strings.Contains(step, "TEMP B-TREE") {
				t.Errorf("%s: %s", tc.name, step)
			}
		}
	}
}
