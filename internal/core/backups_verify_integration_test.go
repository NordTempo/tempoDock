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

// Checked backups on the real Docker runtime (ADR 0096): a Postgres, a
// Redis (its volume is filled before it starts) and a MySQL (restored as
// root into a new server) are backed up to the local restic repository;
// the repository check reads it back with restic, and each restore drill
// restores its snapshot into a throwaway service, counts what is in it
// through the Data panel and leaves nothing behind.
func TestIntegrationCheckedBackups(t *testing.T) {
	t.Parallel()
	c := dockerHarness(t)
	ctx := context.Background()
	env := EnvRef{fmt.Sprintf("it-%d", time.Now().UnixNano()%1_000_000), "production"}
	if _, err := c.CreateProject(ctx, testSystem, apitypes.CreateProjectRequest{Name: env.Project}); err != nil {
		t.Fatal(err)
	}
	pg, redis, mysql := ServiceRef{env.Project, env.Environment, "db"}, ServiceRef{env.Project, env.Environment, "cache"}, ServiceRef{env.Project, env.Environment, "my"}
	detail := map[ServiceRef]string{pg: "1 table in ", redis: "1 key in ", mysql: "2 tables in "}
	for ref, template := range map[ServiceRef]apitypes.Template{pg: apitypes.TemplatePostgres, redis: apitypes.TemplateRedis, mysql: apitypes.TemplateMySQL} {
		if _, err := c.CreateService(ctx, testSystem, env, apitypes.CreateServiceRequest{Name: ref.Service, Template: template}); err != nil {
			t.Fatal(err)
		}
	}
	for ref := range detail {
		if r := waitRelease(t, c, ref, 1); r.Status != apitypes.ReleaseActive {
			t.Fatalf("%s: %s %s", ref.Service, r.Status, r.Error)
		}
	}
	execIn(t, c, pg, "psql", "-U", "postgres", "-d", "app", "-v", "ON_ERROR_STOP=1", "-c",
		"CREATE TABLE notes (id serial PRIMARY KEY, body text); INSERT INTO notes (body) VALUES ('hello')")
	execIn(t, c, redis, "redis-cli", "-a", liveVar(t, c, redis, "REDIS_PASSWORD"), "--no-auth-warning", "SET", "greeting", "hello")
	execIn(t, c, mysql, "mysql", "-uroot", "-p"+liveVar(t, c, mysql, "MYSQL_ROOT_PASSWORD"), "app", "-e",
		"CREATE TABLE notes (id int PRIMARY KEY); CREATE TABLE tags (id int PRIMARY KEY); INSERT INTO notes VALUES (1)")

	runs := map[ServiceRef]int64{}
	for ref := range detail {
		run, err := c.RunBackup(ctx, testSystem, ref)
		if err != nil {
			t.Fatal(err)
		}
		runs[ref] = run.ID
	}
	for ref, id := range runs {
		if done := waitBackupRun(t, c, ref, id); done.Status != apitypes.BackupSucceeded {
			t.Fatalf("%s backup: %+v", ref.Service, done)
		}
	}

	if _, err := c.RunBackupChecks(ctx, testSystem); err != nil {
		t.Fatal(err)
	}
	for ref := range detail {
		if _, err := c.RunBackupDrill(ctx, testSystem, ref); err != nil {
			t.Fatal(err)
		}
	}
	wait := func(what string, ref ServiceRef, read func(apitypes.ServiceBackups) *apitypes.BackupCheck) apitypes.BackupCheck {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Minute); ; time.Sleep(200 * time.Millisecond) {
			b, err := c.ServiceBackups(ctx, testSystem, ref)
			if err != nil {
				t.Fatal(err)
			}
			if got := read(b); got != nil && got.Status != apitypes.BackupRunning {
				return *got
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s still running", what)
			}
		}
	}
	if check := wait("the repository check", pg, func(b apitypes.ServiceBackups) *apitypes.BackupCheck { return b.Check }); check.Status != apitypes.BackupSucceeded {
		t.Errorf("repository check: %+v", check)
	}
	for ref, want := range detail {
		drill := wait("the drill of "+ref.Service, ref, func(b apitypes.ServiceBackups) *apitypes.BackupCheck { return b.Drill })
		if drill.Status != apitypes.BackupSucceeded || !strings.HasPrefix(drill.Detail, want) {
			t.Errorf("%s drill: %+v", ref.Service, drill)
		}
	}
	svcs, err := c.ListServices(ctx, testSystem, env)
	if err != nil || len(svcs) != 3 {
		t.Fatalf("services after the drills: %+v, %v", svcs, err)
	}
}
