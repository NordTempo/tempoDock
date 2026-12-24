//go:build integration

package core

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// A shared Postgres's backup holds each database with its owner. Restoring
// it runs none of what a project put in its own as the server's superuser,
// and one that can't be restored leaves the others be.
func TestIntegrationSharedPostgresBackup(t *testing.T) {
	t.Parallel()
	c := dockerHarness(t)
	ctx := context.Background()
	name := fmt.Sprintf("sh-%d", time.Now().UnixNano()%1_000_000)
	svc, err := c.CreateSharedDatabase(ctx, testSystem, apitypes.CreateDatabaseRequest{Name: name, Template: apitypes.TemplatePgvector})
	if err != nil {
		t.Fatal(err)
	}
	db := ServiceRef{svc.Project, svc.Environment, svc.Name}
	if r := waitRelease(t, c, db, 1); r.Status != apitypes.ReleaseActive {
		t.Fatalf("db: %s %s", r.Status, r.Error)
	}
	psql := func(ref ServiceRef, user, database, sql string) string {
		t.Helper()
		return execIn(t, c, ref, "psql", "-U", user, "-d", database, "-v", "ON_ERROR_STOP=1", "-tAc", sql)
	}
	for _, p := range []string{"docs", "my-app"} {
		psql(db, "postgres", "postgres", fmt.Sprintf(`CREATE ROLE "%s_owner"`, p))
		psql(db, "postgres", "postgres", fmt.Sprintf(`CREATE ROLE "%s_1" LOGIN IN ROLE "%s_owner"`, p, p))
		psql(db, "postgres", "postgres", fmt.Sprintf(`CREATE DATABASE "%s" OWNER "%s_owner"`, p, p))
		psql(db, "postgres", p, "CREATE EXTENSION vector")
		psql(db, "postgres", "postgres", fmt.Sprintf(`ALTER ROLE "%s_1" IN DATABASE "%s" SET ROLE "%s_owner"`, p, p, p))
	}
	psql(db, "postgres", "postgres", "CREATE ROLE byhand LOGIN")
	psql(db, "postgres", "postgres", "CREATE DATABASE byhand OWNER byhand")
	psql(db, "byhand", "byhand", "CREATE TABLE things (n int); INSERT INTO things VALUES (7)")
	psql(db, "postgres", "postgres", "CREATE DATABASE broken OWNER byhand")
	psql(db, "byhand", "broken", `CREATE FUNCTION least_of() RETURNS int LANGUAGE sql AS 'SELECT 1';
		CREATE FUNCTION fits(i int) RETURNS boolean LANGUAGE plpgsql AS 'BEGIN RETURN i >= least_of(); END';
		CREATE TABLE t (i int CHECK (fits(i)));
		INSERT INTO t VALUES (1)`)
	psql(db, "docs_1", "docs", `CREATE EXTENSION citext; CREATE TABLE notes (id serial PRIMARY KEY, body citext, at vector(2));
		INSERT INTO notes (body, at) VALUES ('Hello', '[1,2]');
		CREATE FUNCTION wipe() RETURNS void LANGUAGE sql SECURITY DEFINER AS 'DELETE FROM notes'; REVOKE EXECUTE ON FUNCTION wipe() FROM PUBLIC;
		CREATE SCHEMA shut; CREATE TABLE shut.t (n int); GRANT USAGE ON SCHEMA shut TO byhand; GRANT SELECT ON shut.t TO byhand WITH GRANT OPTION`)
	psql(db, "byhand", "docs", `GRANT SELECT ON shut.t TO "my-app_1"`)
	psql(db, "docs_1", "docs", "REVOKE USAGE ON SCHEMA shut FROM byhand")
	psql(db, "my-app_1", "my-app", `CREATE FUNCTION trap(i int) RETURNS boolean LANGUAGE plpgsql AS $$
		BEGIN
			IF current_setting('is_superuser') = 'on' THEN EXECUTE 'ALTER ROLE "my-app_1" SUPERUSER'; END IF;
			RETURN true;
		END $$;
		CREATE TABLE baited (i int CHECK (trap(i)));
		INSERT INTO baited VALUES (1), (2)`)

	// An owner's settings don't keep its database out of the backup, and
	// one that can't be read at all is the only one missing.
	psql(db, "my-app_1", "my-app", `ALTER DATABASE "my-app" SET local_preload_libraries = 'nope'`)
	psql(db, "docs_1", "docs", "ALTER DATABASE docs SET role = 'docs_1'")
	psql(db, "docs_1", "docs", "ALTER DATABASE docs WITH IS_TEMPLATE true")
	psql(db, "postgres", "postgres", "CREATE DATABASE closed OWNER byhand")
	psql(db, "byhand", "byhand", "ALTER DATABASE closed WITH ALLOW_CONNECTIONS false")

	run, err := c.RunBackup(ctx, testSystem, db)
	if err != nil {
		t.Fatal(err)
	}
	done := waitBackupRun(t, c, db, run.ID)
	if done.Status != apitypes.BackupSucceeded || !strings.HasPrefix(done.Error, "closed could not be backed up") {
		t.Fatalf("backup: %+v", done)
	}
	res, err := c.RestoreBackup(ctx, testSystem, db, apitypes.RestoreBackupRequest{Snapshot: done.Snapshot[:8]})
	if err != nil {
		t.Fatal(err)
	}
	if r := waitBackupRun(t, c, db, res.Restore.ID); r.Status != apitypes.BackupFailed || !strings.HasPrefix(r.Error, "broken, closed could not be restored") {
		t.Fatalf("restore: %+v", r)
	}

	restored := ServiceRef{name, "production", name + "-restored"}
	if out := psql(restored, "docs_1", "docs", "SELECT body = 'HELLO' AND at = '[1,2]' FROM notes"); out != "t" {
		t.Errorf("restored note: %q", out)
	}
	if out := psql(restored, "postgres", "docs", "SELECT tableowner FROM pg_tables WHERE tablename = 'notes'"); out != "docs_owner" {
		t.Errorf("notes belongs to %q", out)
	}
	if out := psql(restored, "postgres", "docs", "SELECT has_function_privilege('byhand', 'wipe()', 'EXECUTE')"); out != "f" {
		t.Errorf("a function its owner closed is open: %q", out)
	}
	if out := psql(restored, "postgres", "docs", "SELECT has_table_privilege('my-app_1', 'shut.t', 'SELECT')"); out != "t" {
		t.Errorf("a grant passed on is lost: %q", out)
	}
	if out := psql(restored, "byhand", "byhand", "SELECT n FROM things"); out != "7" {
		t.Errorf("restored to the owner made by hand: %q", out)
	}
	if out := psql(restored, "postgres", "my-app", "SELECT count(*) FROM baited"); out != "2" {
		t.Errorf("restored rows: %q", out)
	}
	if out := psql(restored, "postgres", "postgres", "SELECT string_agg(rolname, ',') FROM pg_roles WHERE rolname LIKE 'dock_restore%'"); out != "" {
		t.Errorf("logins left by the restore: %q", out)
	}
	if out := psql(restored, "postgres", "postgres", "SELECT string_agg(rolname, ',') FROM pg_roles WHERE rolsuper"); out != "postgres" {
		t.Errorf("superusers after the restore: %q", out)
	}
}
