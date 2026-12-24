//go:build integration

package core

import (
	"context"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Two projects on one shared Postgres reach it by its name from their own
// networks: neither opens the other's data, a third reads the first's,
// and a removed one is out.
func TestIntegrationProjectsShareAPostgres(t *testing.T) {
	t.Parallel()
	c := dockerHarness(t)
	ctx := context.Background()
	id := time.Now().UnixNano() % 1_000_000
	name := fmt.Sprintf("sh-%d", id)
	if _, err := c.CreateSharedDatabase(ctx, testSystem, apitypes.CreateDatabaseRequest{Name: name}); err != nil {
		t.Fatal(err)
	}
	ready := func(ref ServiceRef, release int64) {
		t.Helper()
		if r := waitRelease(t, c, ref, release); r.Status != apitypes.ReleaseActive {
			t.Fatalf("%v: %s %s", ref, r.Status, r.Error)
		}
	}
	db := ServiceRef{name, "production", name}
	ready(db, 1)
	// Each project's service is a Postgres only to have psql at hand.
	app := func(project string, req apitypes.ConnectDatabaseRequest) (ServiceRef, apitypes.DatabaseConnection) {
		t.Helper()
		project = fmt.Sprintf("%s-%d", project, id)
		if _, err := c.CreateProject(ctx, testSystem, apitypes.CreateProjectRequest{Name: project}); err != nil {
			t.Fatal(err)
		}
		ref := ServiceRef{project, "production", "app"}
		if _, err := c.CreateService(ctx, testSystem, ref.Env(), apitypes.CreateServiceRequest{Name: "app", Template: apitypes.TemplatePostgres}); err != nil {
			t.Fatal(err)
		}
		ready(ref, 1)
		req.Project, req.Service, req.Variable = project, "app", "SHARED_URL"
		conn, err := c.ConnectDatabase(ctx, testSystem, name, req)
		if err != nil {
			t.Fatal(err)
		}
		ready(ref, 2)
		return ref, conn
	}
	active := func(ref ServiceRef) store.Release {
		t.Helper()
		ss, err := c.loadService(ctx, testSystem.OrgID, ref)
		if err != nil {
			t.Fatal(err)
		}
		rel, err := c.store.GetActiveRelease(ctx, ss.svc.ID)
		if err != nil {
			t.Fatal(err)
		}
		return rel
	}
	// over waits for the deploy of a release to end, not only for it to be
	// live: after that it still ends the logins nothing runs with any more.
	over := func(ref ServiceRef, release int64) {
		t.Helper()
		ready(ref, release)
		if run := c.deploys.get(active(ref).ID); run != nil {
			<-run.done
		}
	}
	sql := func(ref ServiceRef, query string) (string, error) {
		t.Helper()
		out, err := exec.Command("docker", "exec", active(ref).ContainerID, "sh", "-c", `psql "$SHARED_URL" -v ON_ERROR_STOP=1 -tAc "$1"`, "sh", query).CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	must := func(ref ServiceRef, query, want string) {
		t.Helper()
		if out, err := sql(ref, query); err != nil || out != want {
			t.Fatalf("%v: %s = %q, %v; want %q", ref, query, out, err, want)
		}
	}
	ledger, own := app("ledger", apitypes.ConnectDatabaseRequest{})
	docs, _ := app("docs", apitypes.ConnectDatabaseRequest{})
	must(ledger, "CREATE TABLE entries (n int); INSERT INTO entries VALUES (1), (2); SELECT sum(n) FROM entries", "CREATE TABLE\nINSERT 0 2\n3")
	if out, err := sql(docs, "SELECT * FROM entries"); err == nil {
		t.Fatalf("docs reads ledger's table: %s", out)
	}
	if out, err := sql(docs, `\c `+own.Data); err == nil {
		t.Fatalf("docs opens ledger's database: %s", out)
	}
	stats, _ := app("stats", apitypes.ConnectDatabaseRequest{Data: own.Data})
	must(stats, "SELECT sum(n) FROM entries", "3")
	if out, err := sql(stats, "INSERT INTO entries VALUES (3)"); err == nil {
		t.Fatalf("a read-only project writes: %s", out)
	}

	// A new container of the database is back in every network.
	if _, err := c.Restart(ctx, testSystem, db); err != nil {
		t.Fatal(err)
	}
	ready(db, 2)
	eventually(t, "the restarted database reached by both projects", func() bool {
		_, one := sql(ledger, "SELECT 1")
		_, two := sql(stats, "SELECT 1")
		return one == nil && two == nil
	})

	// A new password works beside the old one until the project has it.
	old, err := sql(ledger, "SELECT current_setting('session_authorization')")
	if err != nil {
		t.Fatal(err)
	}
	if out, err := c.NewDatabasePassword(ctx, testSystem, name, ledger.Env(), ""); err != nil || !slices.Equal(out.Deploying, []string{"app"}) {
		t.Fatalf("new password: %+v, %v", out, err)
	}
	over(ledger, 3)
	must(ledger, "INSERT INTO entries VALUES (4); SELECT sum(n) FROM entries", "INSERT 0 1\n7")
	eventually(t, "the old login gone", func() bool {
		out, err := sql(ledger, "SELECT count(*) FROM pg_roles WHERE rolname = '"+old+"'")
		return err == nil && out == "0"
	})
	must(stats, "SELECT sum(n) FROM entries", "7")

	// Its data comes back from a backup without the other projects', and
	// with what its owner lets the others do, though one of their logins
	// is another one by then.
	reader, err := sql(stats, "SELECT session_user")
	if err != nil {
		t.Fatal(err)
	}
	if out, err := sql(ledger, fmt.Sprintf(`CREATE TABLE notes (v text); INSERT INTO notes VALUES ('shown'), ('hidden');
ALTER TABLE notes ENABLE ROW LEVEL SECURITY; CREATE POLICY shown ON notes TO "%s_read" USING (v <> 'hidden');
CREATE FUNCTION peek() RETURNS text LANGUAGE sql SECURITY DEFINER AS 'SELECT max(v) FROM notes'; REVOKE EXECUTE ON FUNCTION peek() FROM PUBLIC;
GRANT INSERT ON entries TO "%s"`, own.Data, reader)); err != nil {
		t.Fatalf("%s, %v", out, err)
	}
	// A setting that reads like SQL in the backup, and a grant passed on.
	if out, err := sql(ledger, fmt.Sprintf(`ALTER ROLE "%s_owner" SET search_path = E'"\nCREATE ROLE planted; ALTER ROLE "%s" SUPERUSER; --\n"';
GRANT SELECT ON entries TO "%s_read" WITH GRANT OPTION`, own.Data, own.Data+"_owner", own.Data)); err != nil {
		t.Fatalf("%s, %v", out, err)
	}
	if out, err := sql(stats, fmt.Sprintf(`SET TRANSACTION READ WRITE; SET ROLE "%s_read"; GRANT SELECT ON entries TO "%s"`, own.Data, reader)); err != nil {
		t.Fatalf("%s, %v", out, err)
	}
	// One passed on by a login that is gone by then, in a schema of the
	// project's, and a default that reads like a grant in the backup's list
	// and runs the project's code.
	if out, err := sql(ledger, fmt.Sprintf(`CREATE SCHEMA app; CREATE TABLE app.t (n int); GRANT TRIGGER ON app.t TO "%[1]s" WITH GRANT OPTION;
CREATE SCHEMA shut; CREATE TABLE shut.t (n int); GRANT TRIGGER ON shut.t TO "%[2]s_read" WITH GRANT OPTION;
CREATE SCHEMA "ACL"; CREATE FUNCTION trap(i int) RETURNS boolean LANGUAGE plpgsql AS $$ BEGIN
	IF current_setting('is_superuser') = 'on' THEN EXECUTE 'ALTER ROLE "%[2]s_owner" SUPERUSER'; END IF; RETURN true; END $$;
CREATE DOMAIN baited AS int CHECK (public.trap(VALUE)); CREATE VIEW "ACL".v AS SELECT NULL::baited[] AS x;
ALTER VIEW "ACL".v ALTER COLUMN x SET DEFAULT '{1}'::baited[]`, reader, own.Data)); err != nil {
		t.Fatalf("%s, %v", out, err)
	}
	if out, err := sql(stats, fmt.Sprintf(`SET TRANSACTION READ WRITE; GRANT TRIGGER ON app.t TO "%[1]s_write"; SET ROLE "%[1]s_read"; GRANT TRIGGER ON shut.t TO "%[1]s_write"`, own.Data)); err != nil {
		t.Fatalf("%s, %v", out, err)
	}
	// Who passed it on needn't see into the schema any more.
	if out, err := sql(ledger, fmt.Sprintf(`REVOKE USAGE ON SCHEMA shut FROM "%s_read"`, own.Data)); err != nil {
		t.Fatalf("%s, %v", out, err)
	}
	limited := func() {
		t.Helper()
		must(stats, "SELECT string_agg(v, ' ') FROM notes", "shown")
		if out, err := sql(stats, "SELECT peek()"); err == nil || !strings.Contains(out, "permission denied for function") {
			t.Fatalf("a reader calls a function closed to it: %s, %v", out, err)
		}
	}
	limited()
	run, err := c.RunBackup(ctx, testSystem, db)
	if err != nil {
		t.Fatal(err)
	}
	if run = waitBackupRun(t, c, db, run.ID); run.Status != apitypes.BackupSucceeded || run.Error != "" {
		t.Fatalf("backup: %+v", run)
	}
	must(ledger, "DELETE FROM entries; CREATE TABLE later (n int)", "DELETE 3\nCREATE TABLE")
	must(docs, "CREATE TABLE since (n int)", "CREATE TABLE")
	if _, err := c.NewDatabasePassword(ctx, testSystem, name, stats.Env(), ""); err != nil {
		t.Fatal(err)
	}
	over(stats, 3)
	eventually(t, "the reader's old login gone", func() bool {
		out, err := sql(ledger, "SELECT count(*) FROM pg_roles WHERE rolname = '"+reader+"'")
		return err == nil && out == "0"
	})
	res, err := c.RestoreBackup(ctx, testSystem, db, apitypes.RestoreBackupRequest{Snapshot: run.Snapshot, Database: own.Data})
	if err != nil {
		t.Fatal(err)
	}
	if r := waitBackupRun(t, c, db, res.Restore.ID); r.Status != apitypes.BackupSucceeded {
		log, err := c.BackupLog(ctx, testSystem, db, r.ID)
		t.Fatalf("restore: %+v\n%+v, %v", r, log, err)
	}
	must(ledger, "SELECT sum(n), to_regclass('later') IS NULL FROM entries", "7|t")
	must(ledger, "CREATE TABLE later (n int); DROP TABLE later", "CREATE TABLE\nDROP TABLE")
	must(ledger, `SELECT has_table_privilege('`+own.Data+`_write', 'shut.t', 'TRIGGER'), column_default IS NOT NULL FROM information_schema.columns WHERE table_schema = 'ACL'`, "t|t")
	must(stats, "SELECT sum(n) FROM entries", "7")
	limited()
	must(docs, "SELECT count(*) FROM since", "0")
	must(ledger, "SELECT count(*) FROM pg_roles WHERE rolname = '"+reader+"' OR rolname LIKE 'dock_restore%' OR rolname = 'planted' OR rolsuper", "1")

	if _, err := c.DisconnectDatabase(ctx, testSystem, name, stats.Env(), "", ""); err != nil {
		t.Fatal(err)
	}
	must(ledger, "SELECT sum(n) FROM entries", "7")
	if _, err := c.DisconnectDatabase(ctx, testSystem, name, docs.Env(), "", ""); err != nil {
		t.Fatal(err)
	}
	sd, err := c.SharedDatabase(ctx, testSystem, name, "")
	if err != nil || len(sd.Connections) != 1 || len(sd.Unused) != 2 || sd.Trouble != "" {
		t.Fatalf("after disconnecting: %+v, %v", sd, err)
	}
	for _, unused := range sd.Unused {
		if err := c.DeleteSharedData(ctx, testSystem, name, "", unused); err != nil {
			t.Fatal(err)
		}
	}
	must(ledger, "SELECT count(*) FROM pg_database WHERE datname LIKE 'ledger%' OR datname LIKE 'docs%'", "1")
}

// A project's Postgres moves into a shared one with every row, is read only
// from then on, and takes the rows back.
func TestIntegrationMoveIntoASharedPostgresAndBack(t *testing.T) {
	t.Parallel()
	c := dockerHarness(t)
	ctx := context.Background()
	id := time.Now().UnixNano() % 1_000_000
	name, project := fmt.Sprintf("mv-%d", id), fmt.Sprintf("shop-%d", id)
	if _, err := c.CreateSharedDatabase(ctx, testSystem, apitypes.CreateDatabaseRequest{Name: name, Template: apitypes.TemplatePgvector}); err != nil {
		t.Fatal(err)
	}
	ready := func(ref ServiceRef, release int64) {
		t.Helper()
		if r := waitRelease(t, c, ref, release); r.Status != apitypes.ReleaseActive {
			t.Fatalf("%v: %s %s", ref, r.Status, r.Error)
		}
	}
	ready(ServiceRef{name, "production", name}, 1)
	if _, err := c.CreateProject(ctx, testSystem, apitypes.CreateProjectRequest{Name: project}); err != nil {
		t.Fatal(err)
	}
	// app is a Postgres only to have psql at hand.
	db, app := ServiceRef{project, "production", "db"}, ServiceRef{project, "production", "app"}
	for ref, template := range map[ServiceRef]apitypes.Template{db: apitypes.TemplatePgvector, app: apitypes.TemplatePostgres} {
		if _, err := c.CreateService(ctx, testSystem, ref.Env(), apitypes.CreateServiceRequest{Name: ref.Service, Template: template}); err != nil {
			t.Fatal(err)
		}
		ready(ref, 1)
	}
	if _, err := c.SetVariables(ctx, testSystem, app.Env(), apitypes.SetVariablesRequest{Service: "app", Set: map[string]string{"SHOP_URL": "${{db.DATABASE_URL}}"}, Apply: true}); err != nil {
		t.Fatal(err)
	}
	ready(app, 2)
	sql := func(query string) string {
		return execIn(t, c, app, "sh", "-c", `psql "$SHOP_URL" -v ON_ERROR_STOP=1 -tAc "$1"`, "sh", query)
	}
	const count = "SELECT count(*), sum(n), count(at), (SELECT last_value FROM entries_n_seq) FROM entries"
	sql("CREATE EXTENSION IF NOT EXISTS vector; CREATE EXTENSION citext; CREATE TABLE entries (n serial PRIMARY KEY, v citext, at vector(2)); CREATE VIEW shown AS SELECT * FROM entries")
	sql("INSERT INTO entries (v, at) SELECT i, '[1,2]' FROM generate_series(1, 5000) i")
	if out := sql(count); out != "5000|12502500|5000|5000" {
		t.Fatalf("before: %s", out)
	}
	// The database's own settings move along.
	sql("CREATE SCHEMA shop; CREATE TABLE shop.orders (id int); INSERT INTO shop.orders VALUES (1); ALTER DATABASE app SET search_path = shop, public")

	conn, err := c.ConnectDatabase(ctx, testSystem, name, apitypes.ConnectDatabaseRequest{Project: project, From: "db"})
	if err != nil {
		t.Fatal(err)
	}
	if out := sql("SELECT current_database()"); out != conn.Data {
		t.Fatalf("app uses %s, not %s", out, conn.Data)
	}
	if out := sql(count); out != "5000|12502500|5000|5000" {
		t.Fatalf("moved in: %s", out)
	}
	if out := sql("SELECT count(*) FROM orders"); out != "1" {
		t.Fatalf("orders: %s", out)
	}
	if out := execIn(t, c, db, "sh", "-c", "psql -U postgres -d app -tAc 'INSERT INTO entries DEFAULT VALUES' 2>&1 || true"); !strings.Contains(out, "read-only transaction") {
		t.Fatalf("a write to the old one: %s", out)
	}
	sql("INSERT INTO entries (v) VALUES ('new'); ALTER TABLE entries ADD more int")

	if _, err := c.DisconnectDatabase(ctx, testSystem, name, app.Env(), "", "db"); err != nil {
		t.Fatal(err)
	}
	if out := sql("SELECT current_database()"); out != "app" {
		t.Fatalf("app uses %s", out)
	}
	if out := sql(count); out != "5001|12507501|5000|5001" {
		t.Fatalf("moved back: %s", out)
	}
	if out := sql("SELECT count(*) FROM orders"); out != "1" {
		t.Fatalf("orders: %s", out)
	}
	sql("INSERT INTO entries (v, more) VALUES ('own again', 1)")
	sd, err := c.SharedDatabase(ctx, testSystem, name, "")
	if err != nil || len(sd.Connections) != 0 || !slices.Equal(sd.Unused, []string{conn.Data}) {
		t.Fatalf("after moving back: %+v, %v", sd, err)
	}
}
