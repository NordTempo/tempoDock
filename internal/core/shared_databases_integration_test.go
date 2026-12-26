//go:build integration

package core

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/dbtemplates"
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

func TestIntegrationSharedMySQL(t *testing.T) {
	t.Parallel()
	testSharedMySQL(t, apitypes.TemplateMySQL)
}

func TestIntegrationSharedMariaDB(t *testing.T) {
	t.Parallel()
	testSharedMySQL(t, apitypes.TemplateMariaDB)
}

// testSharedMySQL has projects share a MySQL or MariaDB: each gets a
// database, or reads another's and changes nothing there. The backup holds
// each by itself, and restores without what one project broke in its own.
func testSharedMySQL(t *testing.T, template apitypes.Template) {
	t.Helper()
	c := dockerHarness(t)
	ctx := context.Background()
	id := time.Now().UnixNano() % 1_000_000
	name := fmt.Sprintf("my-%d", id)
	svc, err := c.CreateSharedDatabase(ctx, testSystem, apitypes.CreateDatabaseRequest{Name: name, Template: template})
	if err != nil {
		t.Fatal(err)
	}
	db := ServiceRef{svc.Project, svc.Environment, svc.Name}
	ready := func(ref ServiceRef, release int64) {
		t.Helper()
		if r := waitRelease(t, c, ref, release); r.Status != apitypes.ReleaseActive {
			t.Fatalf("%v: %s %s", ref, r.Status, r.Error)
		}
	}
	ready(db, 1)
	const client = `client="$(command -v mariadb || command -v mysql)"; `
	// Each project's service idles in the database's image, for its client.
	connect := func(project string, req apitypes.ConnectDatabaseRequest) (string, func(string) string) {
		t.Helper()
		project = fmt.Sprintf("%s-%d", project, id)
		if _, err := c.CreateProject(ctx, testSystem, apitypes.CreateProjectRequest{Name: project}); err != nil {
			t.Fatal(err)
		}
		app := ServiceRef{project, "production", "app"}
		if _, err := c.CreateService(ctx, testSystem, app.Env(), apitypes.CreateServiceRequest{Name: "app", StartCommand: "trap 'exit 0' TERM; while true; do sleep 1; done"}); err != nil {
			t.Fatal(err)
		}
		req.Project, req.Service, req.Variable = project, "app", "SHARED_URL"
		conn, err := c.ConnectDatabase(ctx, testSystem, name, req)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.DeployImage(ctx, testSystem, app, apitypes.DeployImageRequest{Image: dbtemplates.All[template].Image}); err != nil {
			t.Fatal(err)
		}
		return conn.Data, func(sql string) string {
			t.Helper()
			ready(app, 1)
			return execIn(t, c, app, "sh", "-c", client+`u="${SHARED_URL#mysql://}"; login="${u%%@*}"; at="${u#*@}"
MYSQL_PWD="${login#*:}" "$client" -u "${login%%:*}" -h "${at%%:*}" -N -e "$1" "${at#*/}" 2>&1 || true`, "sh", sql)
		}
	}
	docs, own := connect("docs", apitypes.ConnectDatabaseRequest{})
	_, reads := connect("stats", apitypes.ConnectDatabaseRequest{Data: docs})
	broken, breaks := connect("blog", apitypes.ConnectDatabaseRequest{})
	if out := own(`CREATE TABLE notes (id int AUTO_INCREMENT PRIMARY KEY, body varchar(200), len int);
		CREATE TRIGGER measure BEFORE INSERT ON notes FOR EACH ROW SET NEW.len = CHAR_LENGTH(NEW.body);
		CREATE VIEW shown AS SELECT body, len FROM notes;
		CREATE PROCEDURE wipe() DELETE FROM notes;
		CREATE FUNCTION most() RETURNS int READS SQL DATA RETURN (SELECT MAX(len) FROM notes);
		CREATE EVENT tidy ON SCHEDULE EVERY 1 DAY STARTS CURRENT_TIMESTAMP + INTERVAL 1 DAY DO CALL wipe();
		SET SESSION sql_mode = CONCAT(@@sql_mode, ',ANSI_QUOTES');
		CREATE TRIGGER "quoted" BEFORE UPDATE ON notes FOR EACH ROW SET NEW.len = 0;
		CREATE PROCEDURE "quoted"() SELECT 1;
		INSERT INTO notes (body) VALUES ('Hello'), ('CREATE DEFINER=\` + "`" + `x\` + "`" + `@\` + "`" + `y\` + "`" + ` stays')`); out != "" {
		t.Fatalf("docs fills its database: %s", out)
	}
	if out := reads("SELECT len FROM shown WHERE body = 'Hello'"); out != "5" {
		t.Fatalf("stats reads %q", out)
	}
	for _, sql := range []string{"INSERT INTO notes (body) VALUES ('x')", "DELETE FROM notes", "DROP TABLE notes", "CREATE TABLE mine (n int)", "CALL wipe()"} {
		if out := reads(sql); !strings.Contains(out, "denied") {
			t.Errorf("stats may only read, and did %q: %s", sql, out)
		}
	}
	if out := breaks("CREATE TABLE t (n int); CREATE VIEW v AS SELECT n FROM t; DROP TABLE t"); out != "" {
		t.Fatalf("blog breaks its view: %s", out)
	}
	if out := breaks("SELECT * FROM `" + docs + "`.notes"); !strings.Contains(out, "denied") {
		t.Errorf("blog reads docs: %s", out)
	}

	run, err := c.RunBackup(ctx, testSystem, db)
	if err != nil {
		t.Fatal(err)
	}
	done := waitBackupRun(t, c, db, run.ID)
	if done.Status != apitypes.BackupSucceeded || !strings.HasPrefix(done.Error, broken+" could not be backed up") {
		t.Fatalf("backup: %+v", done)
	}
	if _, err := c.RestoreBackup(ctx, testSystem, db, apitypes.RestoreBackupRequest{Snapshot: done.Snapshot[:8], Database: docs}); CodeOf(err) != apitypes.CodeValidation {
		t.Errorf("restore one project's data: %v", err)
	}
	res, err := c.RestoreBackup(ctx, testSystem, db, apitypes.RestoreBackupRequest{Snapshot: done.Snapshot[:8]})
	if err != nil {
		t.Fatal(err)
	}
	if r := waitBackupRun(t, c, db, res.Restore.ID); r.Status != apitypes.BackupFailed || !strings.HasPrefix(r.Error, broken+" could not be restored") {
		t.Fatalf("restore: %+v", r)
	}
	root := func(sql string) string {
		t.Helper()
		return execIn(t, c, ServiceRef{name, "production", name + "-restored"}, "sh", "-c", client+`MYSQL_PWD="${MYSQL_ROOT_PASSWORD:-$MARIADB_ROOT_PASSWORD}" "$client" -u root -N -e "$1" "$2"`, "sh", sql, docs)
	}
	if out := root("INSERT INTO notes (body) VALUES ('new one'); SELECT GROUP_CONCAT(len ORDER BY len), most(), MAX(body = 'CREATE DEFINER=`x`@`y` stays') FROM shown"); out != "5,7,28\t28\t1" {
		t.Errorf("restored: %q", out)
	}
	if out := root("SELECT DISTINCT DEFINER FROM information_schema.ROUTINES WHERE ROUTINE_SCHEMA = DATABASE() UNION SELECT DEFINER FROM information_schema.EVENTS WHERE EVENT_SCHEMA = DATABASE() UNION SELECT DEFINER FROM information_schema.VIEWS WHERE TABLE_SCHEMA = DATABASE()"); !strings.HasPrefix(out, "dock_restored_") || strings.Contains(out, "\n") {
		t.Errorf("what was restored works as %q", out)
	}
}
