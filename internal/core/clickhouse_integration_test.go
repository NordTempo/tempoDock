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

// The ClickHouse template on real Docker: its user and database work, a
// backup (twice, so the folder it writes in is free again) restores
// into a new service with its own password and every database's data,
// the Data panel reads every database, a restore drill counts their
// tables, and neither leaves a copy of the data in a volume.
func TestIntegrationClickHouse(t *testing.T) {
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
	db := ServiceRef{project, "production", "events"}
	if _, err := c.CreateService(ctx, testSystem, db.Env(), apitypes.CreateServiceRequest{Name: db.Service, Template: apitypes.TemplateClickHouse}); err != nil {
		t.Fatal(err)
	}
	if r := waitRelease(t, c, db, 1); r.Status != apitypes.ReleaseActive {
		t.Fatalf("events: %s %s", r.Status, r.Error)
	}
	// clickhouse-client reads CLICKHOUSE_USER and CLICKHOUSE_PASSWORD
	// from the container's environment, as the template sets them.
	query := func(ref ServiceRef, sql string) string {
		t.Helper()
		return execIn(t, c, ref, "sh", "-c", `exec clickhouse-client -d "$CLICKHOUSE_DB" --query "$0"`, sql)
	}
	query(db, "CREATE TABLE hits (at DateTime, path String) ENGINE = MergeTree ORDER BY at")
	query(db, "INSERT INTO hits SELECT now() - number, concat('/p', toString(number % 7)) FROM numbers(1000)")
	query(db, "CREATE DATABASE other")
	query(db, "CREATE TABLE other.kv (k String, v String) ENGINE = MergeTree ORDER BY k")
	query(db, "INSERT INTO other.kv VALUES ('a', 'b')")
	if _, err := c.SetupData(ctx, testSystem, db); err != nil {
		t.Fatal(err)
	}
	page, err := c.DataRows(ctx, testSystem, db, apitypes.DataPageRequest{Table: "other.kv"})
	if err != nil || len(page.Rows) != 1 || string(page.Rows[0]) != `["a","b"]` {
		t.Fatalf("the Data panel's other.kv: %+v, %v", page, err)
	}

	var done apitypes.BackupRun
	for range 2 {
		run, err := c.RunBackup(ctx, testSystem, db)
		if err != nil {
			t.Fatal(err)
		}
		done = waitBackupRun(t, c, db, run.ID)
		if done.Status != apitypes.BackupSucceeded || done.Kind != apitypes.BackupClickHouse || done.SizeBytes == 0 {
			t.Fatalf("backup: %+v", done)
		}
	}
	if left := execIn(t, c, db, "ls", "-A", "/var/lib/clickhouse/dock-backups"); left != "" {
		t.Errorf("the backup left %q in the volume", left)
	}

	res, err := c.RestoreBackup(ctx, testSystem, db, apitypes.RestoreBackupRequest{Snapshot: done.Snapshot})
	if err != nil {
		t.Fatal(err)
	}
	if r := waitBackupRun(t, c, db, res.Restore.ID); r.Status != apitypes.BackupSucceeded {
		t.Fatalf("restore: %+v", r)
	}
	restored := ServiceRef{project, "production", "events-restored"}
	if liveVar(t, c, restored, "CLICKHOUSE_PASSWORD") == liveVar(t, c, db, "CLICKHOUSE_PASSWORD") {
		t.Error("the restored ClickHouse reuses the live password")
	}
	if got := query(restored, "SELECT (SELECT count() FROM hits) || ' ' || (SELECT v FROM other.kv)"); got != "1000 b" {
		t.Errorf("the restored ClickHouse holds %q", got)
	}
	if left := execIn(t, c, restored, "ls", "-A", "/var/lib/clickhouse/dock-backups"); left != "" {
		t.Errorf("the restore left %q in the volume", left)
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
}
