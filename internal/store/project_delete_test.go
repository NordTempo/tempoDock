package store

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// openTest opens a migrated database with the test org.
func openTest(t *testing.T) *Store {
	t.Helper()
	st := openMigrated(t, filepath.Join(t.TempDir(), "dock.db"))
	t.Cleanup(func() { _ = st.Close() })
	if _, err := st.CreateOrg(t.Context(), CreateOrgParams{Slug: "test", Name: "test"}); err != nil {
		t.Fatal(err)
	}
	return st
}

// Every table with a foreign key into one projectDeletes empties must be
// emptied too, or cascade or unlink: otherwise deleting a project fails on
// the first row it holds. Deleting some environments keeps the others'
// rows, so a statement also selects its rows by each foreign key into the
// rows that go (deleteSets), or the key is unlinked, or its rows only
// point within their own environment (sameEnvironment): otherwise a row
// of a kept environment blocks the delete, as releases copied from a
// deleted environment did.
func TestProjectDeletesCoverForeignKeys(t *testing.T) {
	st := openTest(t)
	where := map[string]rowDelete{}
	for _, d := range projectDeletes {
		where[d.table] = d
	}
	unlinked := map[string]bool{}
	for _, u := range deleteUnlinks {
		unlinked[u[0]+"."+u[1]] = true
	}
	// The set each parent's deleted rows are, as a statement selects them.
	sets := map[string]string{"environments": "{envs}", "services": "{services}", "releases": "{releases}", "sites": "{sites}", "environment_moves": "{moves}"}
	rows, err := st.DB.QueryContext(t.Context(), `SELECT m.name, f."from", f."table", f.on_delete
		FROM sqlite_master m, pragma_foreign_key_list(m.name) f WHERE m.type = 'table'`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var table, col, parent, onDelete string
		if err := rows.Scan(&table, &col, &parent, &onDelete); err != nil {
			t.Fatal(err)
		}
		key := table + "." + col
		child, listed := where[table]
		_, emptied := where[parent]
		switch {
		case !emptied || unlinked[key] || onDelete == "CASCADE" || onDelete == "SET NULL":
		case !listed:
			t.Errorf("%s references %s, which deleting a project empties: add %s to projectDeletes", key, parent, table)
		case parent == "projects":
			// Only a whole project's delete removes it.
			if !strings.Contains(child.project, col+" = +?1") {
				t.Errorf("%s references projects, but %s's project clause doesn't select by it", key, table)
			}
		case sameEnvironment[key] != "":
		case sets[parent] != "" && strings.Contains(child.where, col+" IN "+sets[parent]),
			sets[parent] == "" && strings.Contains(child.where, col+" IN "),
			key == "environments.id":
		default:
			t.Errorf("%s references %s: a row of an environment that stays may point at a deleted one; select %s's rows by %s too, unlink it (deleteUnlinks) or say in sameEnvironment why it can't",
				key, parent, table, col)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}

// keptOnDelete are the tables with a project's, environment's or
// service's ID and no foreign key that deleting a project leaves on
// purpose, with why.
var keptOnDelete = map[string]string{
	"audit_events":  "the audit log outlives what it names",
	"service_stats": "ages out with the stats' retention; IDs are never reused",
}

// cheapForeignKeys are the foreign keys no index serves, so deleting a
// row they point at reads their whole table, with why that stays cheap.
var cheapForeignKeys = map[string]string{
	"access_requests.environment_id":        "a table people and agents fill by hand; retention trims it",
	"access_requests.project_id":            "a table people and agents fill by hand; retention trims it",
	"agent_settings.org_id":                 "a row per org or token that has agent settings",
	"agent_settings.token_id":               "a row per org or token that has agent settings",
	"alert_channel_copies.org_id":           "a few rows per org",
	"alert_channels.org_id":                 "a few rows per org",
	"alerts.org_id":                         "read once, by the delete of an org without projects",
	"alerts.project_id":                     "read once per project delete, which reads alerts anyway",
	"backup_checks.service_id":              "ten rows per database (TrimDrillChecks)",
	"backup_settings.storage_id":            "one row",
	"builder_scopes.org_id":                 "a few rows per build server",
	"builder_scopes.project_id":             "a few rows per build server",
	"cli_logins.user_id":                    "sign-ins under way",
	"cloudflare_connections.org_id":         "a few rows per org",
	"cloudflare_tunnels.connection_id":      "a row per server",
	"data_policy_rules.environment_id":      "a few rows per org, set by hand",
	"data_policy_rules.project_id":          "a few rows per org, set by hand",
	"dns_connections.org_id":                "a few rows per org",
	"email_outbox.org_id":                   "read once, by the delete of an org without projects",
	"error_seen.org_id":                     "a row per member",
	"grants.org_id":                         "read once, by the delete of an org without projects",
	"join_tokens.cloudflare_id":             "servers being added",
	"org_invites.org_id":                    "read once, by the delete of an org without projects",
	"platform_settings.registry_storage_id": "one row",
	"preview_data.from_service_id":          "a few rows per preview",
	"previews.base_environment_id":          "a row per pull request preview",
	"tokens.environment_id":                 "a table people fill by hand",
	"tokens.project_id":                     "a table people fill by hand",
}

// Deleting a row looks for the rows that point at it through each foreign
// key, under the write lock. TestForeignKeysHaveAnIndex fails for a
// foreign key where SQLite has to read the whole table for that, once per
// row deleted.
func TestForeignKeysHaveAnIndex(t *testing.T) {
	st := openTest(t)
	rows, err := st.DB.QueryContext(t.Context(), `SELECT m.name, f."table", group_concat(f."from", ','), group_concat(f."from" || ' = ?1', ' AND ')
		FROM sqlite_master m, pragma_foreign_key_list(m.name) f WHERE m.type = 'table' GROUP BY m.name, f.id`)
	if err != nil {
		t.Fatal(err)
	}
	type foreignKey struct{ table, parent, cols, where string }
	var keys []foreignKey
	for rows.Next() {
		var k foreignKey
		if err := rows.Scan(&k.table, &k.parent, &k.cols, &k.where); err != nil {
			t.Fatal(err)
		}
		keys = append(keys, k)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		t.Fatal(err)
	}
	if len(keys) == 0 {
		t.Fatal("found no foreign keys")
	}
	scanned := map[string]bool{}
	for _, k := range keys {
		// The search SQLite itself makes when a parent row goes.
		plan := queryPlan(t, st, "SELECT 1 FROM "+k.table+" WHERE "+k.where, 1)
		if !strings.HasPrefix(plan, "SCAN") {
			continue
		}
		key := k.table + "." + k.cols
		scanned[key] = true
		if cheapForeignKeys[key] == "" {
			t.Errorf("deleting a row of %s reads all of %s for %s, under the write lock: add an index that starts with it "+
				"(partial, WHERE ... IS NOT NULL, if it is often NULL), or say in cheapForeignKeys why the table stays small", k.parent, k.table, key)
		}
	}
	for key := range cheapForeignKeys {
		if !scanned[key] {
			t.Errorf("cheapForeignKeys names %s, which has an index or is gone: remove it", key)
		}
	}
}

// queryPlan is the steps of a statement's EXPLAIN QUERY PLAN.
func queryPlan(t *testing.T, st *Store, q string, args ...any) string {
	t.Helper()
	rows, err := st.DB.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+q, args...)
	if err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	defer func() { _ = rows.Close() }()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return strings.Join(plan, "; ")
}

// TestProjectDeletesCoverIDColumns fails for a table that holds a
// project's, environment's, service's, release's or site's ID without a
// foreign key (which TestProjectDeletesCoverForeignKeys checks) and isn't
// in projectDeletes: its rows would outlive what they belong to.
func TestProjectDeletesCoverIDColumns(t *testing.T) {
	st := openTest(t)
	listed := map[string]bool{}
	for _, d := range projectDeletes {
		listed[d.table] = true
	}
	for _, c := range serviceCounts {
		listed[c.table] = true
	}
	rows, err := st.DB.QueryContext(t.Context(), `SELECT m.name, c.name FROM sqlite_master m, pragma_table_info(m.name) c
		WHERE m.type = 'table' AND c.name IN ('project_id', 'environment_id', 'service_id', 'release_id', 'site_id')
		AND NOT EXISTS (SELECT 1 FROM pragma_foreign_key_list(m.name) f WHERE f."from" = c.name)`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var table, col string
		if err := rows.Scan(&table, &col); err != nil {
			t.Fatal(err)
		}
		if _, kept := keptOnDelete[table]; !listed[table] && !kept {
			t.Errorf("%s.%s holds an ID that deleting a project removes, with no foreign key: add %s to projectDeletes "+
				"(project_delete.go), to serviceCounts if it holds many rows per service, or to keptOnDelete with why its rows may stay", table, col, table)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}

// Each unlink seeks the rows that point into the deleted set through an
// index: none scans its table.
func TestDeleteUnlinksPlan(t *testing.T) {
	st := openTest(t)
	unlinks, _ := deleteStatements(`(SELECT value FROM json_each(?1))`, false)
	for i, q := range unlinks {
		rows, err := st.DB.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+q, "[1]")
		if err != nil {
			t.Fatalf("%s: %v", q, err)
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
		if table := deleteUnlinks[i][0]; slices.ContainsFunc(plan, func(step string) bool { return strings.HasPrefix(step, "SCAN "+table) }) {
			t.Errorf("%s scans %s: %s", q, table, strings.Join(plan, "; "))
		}
	}
}

// sameEnvironment are the foreign keys between projectDeletes' tables
// whose rows only point within their own environment, so selecting them
// by another key takes all of them; each says why.
var sameEnvironment = map[string]string{
	"variables.service_id":                 "a variable is its service's environment's",
	"sites.service_id":                     "a site is in its service's environment (MoveSite sets both)",
	"previews.base_environment_id":         "an open preview refuses the delete, a closed one goes with its base",
	"preview_data.service_id":              "a preview's data is copied into its own services",
	"preview_data.from_service_id":         "a preview's data comes from its base, which goes with it",
	"environment_move_services.release_id": "a move carries its environment's releases",
	"service_runs.release_id":              "a run runs its own service's release",
	"service_runs.job_id":                  "a run is its own service's job's",
}

// DeleteProject leaves no row of the project and nothing dangling, keeps
// other projects and the audit log, and a project created after it never
// gets its ID.
func TestDeleteProject(t *testing.T) {
	ctx := context.Background()
	st := openTest(t)
	srv, err := st.CreateServer(ctx, CreateServerParams{Name: "local", Local: true})
	if err != nil {
		t.Fatal(err)
	}
	seed := func(name string) (Project, Service) {
		p, err := st.CreateProject(ctx, CreateProjectParams{OrgID: 1, Name: name})
		if err != nil {
			t.Fatal(err)
		}
		e, err := st.CreateEnvironment(ctx, CreateEnvironmentParams{ProjectID: p.ID, Name: "production", Kind: "production", ServerID: srv.ID})
		if err != nil {
			t.Fatal(err)
		}
		s, err := st.CreateService(ctx, CreateServiceParams{EnvironmentID: e.ID, Name: "web"})
		if err != nil {
			t.Fatal(err)
		}
		for _, q := range []string{
			`INSERT INTO releases (service_id, number, source, config, created_by) VALUES (?1, 1, 'image', x'00', 'test')`,
			`INSERT INTO release_events (release_id, message) SELECT id, 'started' FROM releases WHERE service_id = ?1`,
			`INSERT INTO volumes (service_id, name, docker_name, mount_path) VALUES (?1, 'data', 'v' || ?1, '/data')`,
			`INSERT INTO domains (hostname, service_id) VALUES ('x' || ?1 || '.example.com', ?1)`,
			`INSERT INTO variables (environment_id, service_id, key, value) SELECT environment_id, id, 'K', x'00' FROM services WHERE id = ?1`,
			`INSERT INTO traffic_stats (service_id, res, at, requests, status_2xx, status_3xx, status_4xx, status_5xx, bytes, duration_ms) VALUES (?1, 60, 1, 1, 1, 0, 0, 0, 1, 1)`,
		} {
			if _, err := st.DB.ExecContext(ctx, q, s.ID); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
		if _, err := st.DB.ExecContext(ctx, `INSERT INTO audit_events (actor, actor_kind, action, project_id, target, summary, org_id) VALUES ('test', 'system', 'project.create', ?, ?, 'created', 1)`, p.ID, p.Name); err != nil {
			t.Fatal(err)
		}
		return p, s
	}
	keep, _ := seed("keep")
	gone, svc := seed("gone")
	if err := st.DeleteProject(ctx, gone.ID, func(*Queries) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if n, err := st.PurgeServiceCounts(ctx); n != 1 || err != nil {
		t.Errorf("purged %d rows, %v; want the deleted service's traffic", n, err)
	}
	count := func(q string, args ...any) int {
		var n int
		if err := st.DB.QueryRowContext(ctx, q, args...).Scan(&n); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return n
	}
	for _, table := range []string{"releases", "release_events", "volumes", "domains", "variables", "traffic_stats", "services", "environments", "projects"} {
		if n := count("SELECT count(*) FROM " + table); n != 1 {
			t.Errorf("%s has %d rows, want only the other project's", table, n)
		}
	}
	if n := count("SELECT count(*) FROM pragma_foreign_key_check"); n != 0 {
		t.Errorf("%d dangling foreign keys", n)
	}
	if n := count("SELECT count(*) FROM audit_events WHERE project_id = ?", gone.ID); n != 1 {
		t.Errorf("the deleted project's audit events: %d, want 1", n)
	}
	if _, err := st.GetProject(ctx, keep.ID); err != nil {
		t.Errorf("the other project: %v", err)
	}
	again, s2 := seed("gone")
	if again.ID <= gone.ID || s2.ID <= svc.ID {
		t.Errorf("the new project and service got IDs %d and %d, the deleted ones' were %d and %d: IDs must not be reused", again.ID, s2.ID, gone.ID, svc.ID)
	}
}

// DeleteEnvironments deletes the environments' rows and nothing of the
// project's other environments or of the project itself.
func TestDeleteEnvironments(t *testing.T) {
	ctx := context.Background()
	st := openTest(t)
	srv, err := st.CreateServer(ctx, CreateServerParams{Name: "local", Local: true})
	if err != nil {
		t.Fatal(err)
	}
	p, err := st.CreateProject(ctx, CreateProjectParams{OrgID: 1, Name: "shop"})
	if err != nil {
		t.Fatal(err)
	}
	seed := func(name string) Environment {
		e, err := st.CreateEnvironment(ctx, CreateEnvironmentParams{ProjectID: p.ID, Name: name, Kind: "non_production", ServerID: srv.ID})
		if err != nil {
			t.Fatal(err)
		}
		s, err := st.CreateService(ctx, CreateServiceParams{EnvironmentID: e.ID, Name: "web"})
		if err != nil {
			t.Fatal(err)
		}
		for _, q := range []string{
			`INSERT INTO releases (service_id, number, source, config, created_by) VALUES (?1, 1, 'image', x'00', 'test')`,
			`INSERT INTO volumes (service_id, name, docker_name, mount_path) VALUES (?1, 'data', 'v' || ?1, '/data')`,
			`INSERT INTO domains (hostname, service_id) VALUES ('x' || ?1 || '.example.com', ?1)`,
			`INSERT INTO variables (environment_id, service_id, key, value) SELECT environment_id, id, 'K', x'00' FROM services WHERE id = ?1`,
		} {
			if _, err := st.DB.ExecContext(ctx, q, s.ID); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
		return e
	}
	keep, gone, preview := seed("production"), seed("staging"), seed("pr-1")
	// Production's release runs staging's image.
	if _, err := st.DB.ExecContext(ctx, `UPDATE releases SET promoted_from_release_id =
		(SELECT r.id FROM releases r JOIN services s ON s.id = r.service_id WHERE s.environment_id = ?2)
		WHERE service_id IN (SELECT id FROM services WHERE environment_id = ?1)`, keep.ID, gone.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.ExecContext(ctx, `INSERT INTO previews (project_id, environment_id, base_environment_id, repo, number, title, author, html_url, head_branch, head_sha, created_at, updated_at, pr_updated_at)
		VALUES (?, ?, ?, 'o/r', 1, 't', 'a', 'u', 'b', 's', 0, 0, 0)`, p.ID, preview.ID, gone.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteEnvironments(ctx, []int64{gone.ID, preview.ID}, func(*Queries) error { return nil }); err != nil {
		t.Fatal(err)
	}
	count := func(q string, args ...any) int {
		var n int
		if err := st.DB.QueryRowContext(ctx, q, args...).Scan(&n); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return n
	}
	for _, table := range []string{"releases", "volumes", "domains", "variables", "services", "environments"} {
		if n := count("SELECT count(*) FROM " + table); n != 1 {
			t.Errorf("%s has %d rows, want only %s's", table, n, keep.Name)
		}
	}
	if n := count("SELECT count(*) FROM releases WHERE promoted_from_release_id IS NOT NULL"); n != 0 {
		t.Errorf("%d releases still point at a deleted one", n)
	}
	if n := count("SELECT count(*) FROM previews"); n != 0 {
		t.Errorf("previews has %d rows", n)
	}
	if n := count("SELECT count(*) FROM pragma_foreign_key_check"); n != 0 {
		t.Errorf("%d dangling foreign keys", n)
	}
	if _, err := st.GetEnvironment(ctx, keep.ID); err != nil {
		t.Errorf("the other environment: %v", err)
	}
	if _, err := st.GetProject(ctx, p.ID); err != nil {
		t.Errorf("the project: %v", err)
	}
}

// Migration 0103 keeps every row of the tables it rebuilds, and IDs keep
// counting from the highest one there was.
func TestAutoincrementMigrationKeepsRows(t *testing.T) {
	ctx := context.Background()
	path := openBefore(t, "_autoincrement_ids.sql",
		`INSERT INTO orgs (id, slug, name) VALUES (1, 'one', 'One')`,
		`INSERT INTO servers (id, name, local, accepts_production, accepts_non_production) VALUES (1, 'local', 1, 1, 1)`,
		`INSERT INTO projects (id, org_id, name, archived_at) VALUES (1, 1, 'shop', '2026-11-01 00:00:00'), (7, 1, 'blog', NULL)`,
		`INSERT INTO environments (id, project_id, name, server_id, kind, network) VALUES (3, 7, 'production', 1, 'production', 'net')`,
		`INSERT INTO services (id, environment_id, name, image, database, staged) VALUES (9, 3, 'db', 'postgres:17', 'postgres', 'create')`,
		`INSERT INTO sites (id, environment_id, name, created_by, created_at, public_slug) VALUES (4, 3, 'www', 'test', '2026-11-01 00:00:00', 'blog')`,
		`INSERT INTO releases (service_id, number, source, config, created_by) VALUES (9, 1, 'image', x'00', 'test')`,
	)
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	p, err := s.GetProject(ctx, 1)
	if err != nil || p.Name != "shop" || p.ArchivedAt == nil {
		t.Fatalf("project 1 = %+v, %v", p, err)
	}
	e, err := s.GetEnvironment(ctx, 3)
	if err != nil || e.Network != "net" || e.Kind != "production" {
		t.Fatalf("environment 3 = %+v, %v", e, err)
	}
	svc, err := s.GetService(ctx, 9)
	if err != nil || svc.Database != "postgres" || svc.Staged != "create" {
		t.Fatalf("service 9 = %+v, %v", svc, err)
	}
	if _, err := s.DB.ExecContext(ctx, `DELETE FROM projects WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	next, err := s.CreateProject(ctx, CreateProjectParams{OrgID: 1, Name: "shop"})
	if err != nil || next.ID != 8 {
		t.Fatalf("new project = %+v, %v; want ID 8", next, err)
	}
}

// Migration 0119 keeps the rows of access requests, groups, grants and
// runs, and a deleted newest row's ID isn't handed out again.
func TestIDsNotReusedMigrationKeepsRows(t *testing.T) {
	ctx := context.Background()
	path := openBefore(t, "_ids_not_reused.sql",
		`INSERT INTO orgs (id, slug, name) VALUES (1, 'one', 'One')`,
		`INSERT INTO servers (id, name, local, accepts_production, accepts_non_production) VALUES (1, 'local', 1, 1, 1)`,
		`INSERT INTO projects (id, org_id, name) VALUES (1, 1, 'shop')`,
		`INSERT INTO environments (id, project_id, name, server_id, kind) VALUES (1, 1, 'production', 1, 'production')`,
		`INSERT INTO services (id, environment_id, name, image) VALUES (1, 1, 'web', 'app:1')`,
		`INSERT INTO access_requests (id, nonce, org_id, project_id, environment_id, status, via, operation, title, action, args, fingerprint,
			requested_by, audit_mark, created_at, expires_at) VALUES
			(9, 'n9', 1, 1, 1, 'pending', 'api', 'op', 't', 'a', x'00', 'f9', 'ci', 0, '2026-11-01 00:00:00', '2026-11-02 00:00:00')`,
		`INSERT INTO groups (id, org_id, name) VALUES (5, 1, 'Ops')`,
		`INSERT INTO grants (id, org_id, group_id, role, granted_by) VALUES (6, 1, 5, 'full', 'test')`,
		`INSERT INTO service_runs (id, service_id, trigger, command, volumes, timeout_seconds, status, actor, actor_kind, started_at)
			VALUES (8, 1, 'command', 'ls', 'none', 60, 'succeeded', 'ci', 'token', '2026-11-01 00:00:00')`,
	)
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	for _, c := range []struct{ table, insert string }{
		{"access_requests", `INSERT INTO access_requests (nonce, org_id, project_id, environment_id, status, via, operation, title, action, args,
			fingerprint, requested_by, audit_mark, created_at, expires_at) VALUES
			('n10', 1, 1, 1, 'pending', 'api', 'op', 't', 'a', x'00', 'f10', 'ci', 0, '2026-11-01 00:00:00', '2026-11-02 00:00:00') RETURNING id`},
		{"grants", `INSERT INTO grants (org_id, group_id, role, granted_by) VALUES (1, 5, 'full', 'test') RETURNING id`},
		{"service_runs", `INSERT INTO service_runs (service_id, trigger, command, volumes, timeout_seconds, status, actor, actor_kind, started_at)
			VALUES (1, 'command', 'ls', 'none', 60, 'succeeded', 'ci', 'token', '2026-11-01 00:00:00') RETURNING id`},
		{"groups", `INSERT INTO groups (org_id, name) VALUES (1, 'Ops') RETURNING id`},
	} {
		var old, n int64
		if err := s.DB.QueryRowContext(ctx, `SELECT max(id) FROM `+c.table).Scan(&old); err != nil || old == 0 {
			t.Fatalf("%s kept no rows: %v", c.table, err)
		}
		if _, err := s.DB.ExecContext(ctx, `DELETE FROM `+c.table+` WHERE id = ?`, old); err != nil {
			t.Fatal(err)
		}
		if err := s.DB.QueryRowContext(ctx, c.insert).Scan(&n); err != nil || n <= old {
			t.Errorf("%s: new row got ID %d after %d was deleted (%v); IDs must not be reused", c.table, n, old, err)
		}
	}
}
