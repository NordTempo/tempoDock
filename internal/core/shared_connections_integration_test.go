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
	sql := func(ref ServiceRef, query string) (string, error) {
		t.Helper()
		ss, err := c.loadService(ctx, testSystem.OrgID, ref)
		if err != nil {
			t.Fatal(err)
		}
		rel, err := c.store.GetActiveRelease(ctx, ss.svc.ID)
		if err != nil {
			t.Fatal(err)
		}
		out, err := exec.Command("docker", "exec", rel.ContainerID, "sh", "-c", `psql "$SHARED_URL" -v ON_ERROR_STOP=1 -tAc "$1"`, "sh", query).CombinedOutput()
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
	if out, err := c.NewDatabasePassword(ctx, testSystem, name, ledger.Env(), "", apitypes.NewDatabasePasswordRequest{}); err != nil || !slices.Equal(out.Deploying, []string{"app"}) {
		t.Fatalf("new password: %+v, %v", out, err)
	}
	ready(ledger, 3)
	must(ledger, "INSERT INTO entries VALUES (4); SELECT sum(n) FROM entries", "INSERT 0 1\n7")
	eventually(t, "the old login gone", func() bool {
		out, err := sql(ledger, "SELECT count(*) FROM pg_roles WHERE rolname = '"+old+"'")
		return err == nil && out == "0"
	})
	must(stats, "SELECT sum(n) FROM entries", "7")

	if _, err := c.DisconnectDatabase(ctx, testSystem, name, stats.Env(), ""); err != nil {
		t.Fatal(err)
	}
	must(ledger, "SELECT sum(n) FROM entries", "7")
	if _, err := c.DisconnectDatabase(ctx, testSystem, name, docs.Env(), ""); err != nil {
		t.Fatal(err)
	}
	sd, err := c.SharedDatabase(ctx, testSystem, name, "")
	if err != nil || len(sd.Connections) != 1 || len(sd.Unused) != 1 || sd.Trouble != "" {
		t.Fatalf("after disconnecting: %+v, %v", sd, err)
	}
	if err := c.DeleteSharedData(ctx, testSystem, name, "", sd.Unused[0]); err != nil {
		t.Fatal(err)
	}
	must(ledger, "SELECT count(*) FROM pg_database WHERE datname = '"+sd.Unused[0]+"'", "0")
}
