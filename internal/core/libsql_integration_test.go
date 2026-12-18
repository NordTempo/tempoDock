//go:build integration

package core

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/restic"
	"github.com/NordTempo/tempoDock/internal/store"
)

// The libSQL template on real Docker: the server takes the template's
// token and refuses requests without it, a backup restores into a new
// service with its own token and the data byte for byte (a trigger over
// several lines and text with newlines and quotes included), a slow dump
// of several requests loads whole, the Data panel reads it, a restore
// drill counts its tables, a preview's
// database starts with a copy of the base's, and an imported SQLite dump
// replaces everything in one transaction.
func TestIntegrationLibSQL(t *testing.T) {
	t.Parallel()
	var install string
	t.Cleanup(func() { removeInstallVolumes(t, install) })
	c := dockerHarness(t)
	install = c.install
	ctx := context.Background()
	project := fmt.Sprintf("it-%d", time.Now().UnixNano()%1_000_000)
	if _, err := c.CreateProject(ctx, testSystem, apitypes.CreateProjectRequest{Name: project}); err != nil {
		t.Fatal(err)
	}
	db := ServiceRef{project, "production", "db"}
	if _, err := c.CreateService(ctx, testSystem, db.Env(), apitypes.CreateServiceRequest{Name: db.Service, Template: apitypes.TemplateLibSQL}); err != nil {
		t.Fatal(err)
	}
	if r := waitRelease(t, c, db, 1); r.Status != apitypes.ReleaseActive {
		t.Fatalf("db: %s %s", r.Status, r.Error)
	}
	// SQL through the HTTP API with the template's token, as an app
	// sends it: perl in the server's own container, with the backups'
	// loader, which fails on any error the server answers.
	run := func(ref ServiceRef, sql string) {
		t.Helper()
		execIn(t, c, ref, "sh", "-c", `printf '%s\n' "$0" | DOCK_DB_HOST=localhost DOCK_DB_PORT=8080 DOCK_LIBSQL_TOKEN="$LIBSQL_AUTH_TOKEN" perl -e "$1"`,
			sql, restic.LibSQLLoad)
	}
	dump := func(ref ServiceRef) string {
		t.Helper()
		return execIn(t, c, ref, "sh", "-c", `DOCK_DB_HOST=localhost DOCK_DB_PORT=8080 DOCK_LIBSQL_TOKEN="$LIBSQL_AUTH_TOKEN" perl -e "$0"`, restic.LibSQLDump)
	}
	run(db, "CREATE TABLE notes(id INTEGER PRIMARY KEY, body TEXT);\n"+
		"INSERT INTO notes(body) VALUES('it''s' || char(10) || 'two lines');\n"+
		"CREATE TABLE log(n INTEGER);\n"+
		"CREATE TRIGGER count_notes AFTER INSERT ON notes BEGIN\nINSERT INTO log VALUES (new.id);\nEND;\n"+
		"INSERT INTO notes(body) VALUES('second');")
	if got := execIn(t, c, db, "sh", "-c", `exec perl -MIO::Socket::INET -e 'my $s = IO::Socket::INET->new("localhost:8080") or die; print $s "GET /dump HTTP/1.0\r\n\r\n"; print scalar <$s>'`); !strings.Contains(got, " 401 ") {
		t.Errorf("a request without the token: %q", got)
	}
	live := dump(db)
	if _, err := c.SetupData(ctx, testSystem, db); err != nil {
		t.Fatal(err)
	}
	page, err := c.DataRows(ctx, testSystem, db, apitypes.DataPageRequest{Table: "main.notes"})
	if err != nil || len(page.Rows) != 2 || !strings.Contains(string(page.Rows[1]), "second") {
		t.Fatalf("the Data panel's notes: %+v, %v", page, err)
	}

	run1, err := c.RunBackup(ctx, testSystem, db)
	if err != nil {
		t.Fatal(err)
	}
	done := waitBackupRun(t, c, db, run1.ID)
	if done.Status != apitypes.BackupSucceeded || done.Kind != apitypes.BackupLibSQL || done.SizeBytes == 0 {
		t.Fatalf("backup: %+v", done)
	}
	res, err := c.RestoreBackup(ctx, testSystem, db, apitypes.RestoreBackupRequest{Snapshot: done.Snapshot})
	if err != nil {
		t.Fatal(err)
	}
	if r := waitBackupRun(t, c, db, res.Restore.ID); r.Status != apitypes.BackupSucceeded {
		t.Fatalf("restore: %+v", r)
	}
	restored := ServiceRef{project, "production", "db-restored"}
	if liveVar(t, c, restored, "LIBSQL_AUTH_TOKEN") == liveVar(t, c, db, "LIBSQL_AUTH_TOKEN") {
		t.Error("the restored libSQL reuses the live token")
	}
	if got := dump(restored); got != live {
		t.Errorf("the restored dump differs:\n%s\nlive:\n%s", got, live)
	}
	// A dump of several requests whose end comes later than the server
	// keeps an idle stream still loads in one transaction.
	execIn(t, c, restored, "sh", "-c", `perl -e '$| = 0; print "BEGIN;\nCREATE TABLE big(v TEXT);\n"; print "INSERT INTO big VALUES(\x27", "x" x 1000, "\x27);\n" for 1..5000; $| = 1; sleep 12; print "COMMIT;\n"' | DOCK_DB_HOST=localhost DOCK_DB_PORT=8080 DOCK_LIBSQL_TOKEN="$LIBSQL_AUTH_TOKEN" perl -e "$0"`, restic.LibSQLLoad)
	if n := strings.Count(dump(restored), "INSERT INTO big"); n != 5000 {
		t.Errorf("%d of 5000 rows loaded", n)
	}

	if _, err := c.RunBackupDrill(ctx, testSystem, db); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Minute); ; time.Sleep(200 * time.Millisecond) {
		b, err := c.ServiceBackups(ctx, testSystem, db)
		if err != nil {
			t.Fatal(err)
		}
		if d := b.Drill; d != nil && d.Status != apitypes.BackupRunning {
			if d.Status != apitypes.BackupSucceeded || !strings.HasPrefix(d.Detail, "2 tables in ") {
				t.Fatalf("drill: %+v", d)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the drill still running")
		}
	}

	if _, err := c.CloneEnvironment(ctx, testSystem, db.Env(), apitypes.CloneEnvironmentRequest{Name: "pr-1"}); err != nil {
		t.Fatal(err)
	}
	from, err := c.serviceFor(ctx, testSystem, db, apitypes.ScopeRead, "testing")
	if err != nil {
		t.Fatal(err)
	}
	dst, err := c.envFor(ctx, testSystem, EnvRef{project, "pr-1"}, apitypes.ScopeRead, "testing")
	if err != nil {
		t.Fatal(err)
	}
	pv, err := c.store.CreatePreview(ctx, store.CreatePreviewParams{
		ProjectID: dst.project.ID, EnvironmentID: dst.env.ID, BaseEnvironmentID: from.env.ID, Repo: "acme/shop", Number: 1,
		HeadBranch: "fix", HeadSha: strings.Repeat("a", 40), PrUpdatedAt: time.Now(), CreatedAt: time.Now(), UpdatedAt: time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	plan := previewDataPlan{from: from, set: previewDataSetting{mode: apitypes.PreviewDataCopy}}
	c.beginPreviewData(ctx, dst, pv.ID, plan, "test")
	c.fillPreviewDB(ctx, testSystem, dst, pv, plan, false)
	got, err := c.GetPreview(ctx, testSystem, EnvRef{project, "pr-1"})
	if err != nil || len(got.Databases) != 1 || got.Databases[0].Status != apitypes.PreviewDataCopied {
		t.Fatalf("preview %+v, %v", got, err)
	}
	if got := dump(ServiceRef{project, "pr-1", "db"}); got != live {
		t.Errorf("the preview's dump differs:\n%s", got)
	}

	sqliteDump := "PRAGMA foreign_keys=OFF;\nBEGIN TRANSACTION;\n" +
		"CREATE TABLE IF NOT EXISTS \"odd name\"(id INTEGER PRIMARY KEY AUTOINCREMENT, v TEXT);\n" +
		"INSERT INTO \"odd name\" VALUES(1,'a');\n" +
		"CREATE VIEW v AS SELECT v FROM \"odd name\";\nCOMMIT;\n"
	if _, err := c.ImportDump(ctx, testSystem, db, "app.sql", strings.NewReader(sqliteDump)); err != nil {
		t.Fatal(err)
	}
	imported := dump(db)
	if strings.Contains(imported, "notes") || !strings.Contains(imported, "INSERT INTO \"odd name\"(rowid,id,v) VALUES(1,1,'a');") || !strings.Contains(imported, "CREATE VIEW v") {
		t.Errorf("after the import:\n%s", imported)
	}
	if _, err := c.ImportDump(ctx, testSystem, db, "bad.sql", strings.NewReader("CREATE TABLE b(n);\nINSERT INTO b VALUES(1);\nNOT SQL;\n")); err == nil || !strings.Contains(err.Error(), "nothing changed") {
		t.Fatalf("a failing import: %v", err)
	}
	cut := sqliteDump[:strings.Index(sqliteDump, "COMMIT;")]
	if _, err := c.ImportDump(ctx, testSystem, db, "cut.sql", strings.NewReader(cut)); err == nil || !strings.Contains(err.Error(), "without its COMMIT") {
		t.Fatalf("a dump cut short: %v", err)
	}
	if got := dump(db); got != imported {
		t.Errorf("a failed import changed the database:\n%s", got)
	}
	if _, err := c.ImportDump(ctx, testSystem, db, "b.sql", strings.NewReader("CREATE TABLE b(n);\nINSERT INTO b VALUES(1);\n")); err != nil {
		t.Fatal(err)
	}
	if got := dump(db); strings.Contains(got, "odd") || strings.Contains(got, "VIEW") || !strings.Contains(got, "INSERT INTO b(rowid,n) VALUES(1,1);") {
		t.Errorf("a dump without BEGIN didn't replace the database:\n%s", got)
	}
}
