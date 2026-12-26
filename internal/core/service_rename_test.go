package core

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/data"
	"github.com/NordTempo/tempoDock/internal/datapanel"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

// renameShop is a database, web that refers to it and worker with its
// address typed in, all live.
func renameShop(t *testing.T) (h *harness, db, web, worker ServiceRef) {
	t.Helper()
	h = newHarness(t)
	db = h.templateDB("db", apitypes.TemplatePostgres)
	web = h.service("web", apitypes.CreateServiceRequest{Port: 3000})
	worker = h.service("worker", apitypes.CreateServiceRequest{})
	h.set(db.Env(), "web", map[string]string{"DATABASE_URL": "${{db.DATABASE_URL}}"}, false)
	h.set(db.Env(), "worker", map[string]string{"DB_HOST": "db"}, false)
	h.deploy(web, "web:1")
	h.deploy(worker, "worker:1")
	return h, db, web, worker
}

func (h *harness) rename(ref ServiceRef, to string) (ServiceRef, apitypes.RenameServiceResult) {
	h.t.Helper()
	res, err := h.c.RenameService(h.ctx, testSystem, ref, apitypes.RenameServiceRequest{Name: to})
	if err != nil {
		h.t.Fatal(err)
	}
	ref.Service = to
	for _, r := range res.Releases {
		h.wait(ServiceRef{ref.Project, ref.Environment, r.Service}, r.Number)
	}
	return ref, res
}

func (h *harness) spec(ref ServiceRef, number int64) node.ContainerSpec {
	h.t.Helper()
	spec, ok := h.rt.Spec(h.ctr(ref, number))
	if !ok {
		h.t.Fatalf("no container of %s release %d", ref.Service, number)
	}
	return spec
}

// minutePasses puts the times in columns ("table.column") a minute back. A
// release's time is in whole seconds, so in a test everything happens at once.
func (h *harness) minutePasses(columns ...string) {
	h.t.Helper()
	for _, column := range columns {
		table, at, _ := strings.Cut(column, ".")
		if _, err := h.store.DB.ExecContext(h.ctx, "UPDATE "+table+" SET "+at+" = strftime('%Y-%m-%d %H:%M:%f', substr("+at+", 1, 19), '-1 minute')"); err != nil {
			h.t.Fatal(err)
		}
	}
}

func (h *harness) redeploy(ref ServiceRef) apitypes.Release {
	h.t.Helper()
	r, err := h.c.Redeploy(h.ctx, testSystem, ref)
	if err != nil {
		h.t.Fatal(err)
	}
	return h.wait(ref, r.Number)
}

func (h *harness) targets(ref ServiceRef) []string {
	h.t.Helper()
	events, err := h.c.ListAudit(h.ctx, testSystem, AuditFilter{Project: ref.Project, Environment: ref.Environment, Service: ref.Service})
	if err != nil {
		h.t.Fatal(err)
	}
	var out []string
	for _, e := range events {
		if !slices.Contains(out, e.Target) {
			out = append(out, e.Target)
		}
	}
	return out
}

// A rename keeps the data and takes the references along. The old name
// answers while someone typed it in, and is free after that.
func TestRenameService(t *testing.T) {
	t.Parallel()
	h, db, web, worker := renameShop(t)
	h.set(db.Env(), "web", map[string]string{"REPLICA_URL": "${{db.DATABASE_URL}}"}, false)
	volume := h.spec(db, 1).Mounts

	dry, err := h.c.RenameService(h.ctx, testSystem, db, apitypes.RenameServiceRequest{Name: "db", DryRun: true})
	if err != nil || !dry.Stops || !slices.Equal(dry.Redeploys, []string{"web"}) || !slices.Equal(dry.ByHand, []string{"worker.DB_HOST"}) || len(dry.Releases) != 0 {
		t.Fatalf("dry run = %+v, %v", dry, err)
	}
	if _, err := h.c.GetService(h.ctx, testSystem, db); err != nil {
		t.Fatalf("the dry run renamed it: %v", err)
	}

	orders, res := h.rename(db, "orders-db")
	if !slices.Equal(res.Releases, []apitypes.ServiceRelease{{Service: "orders-db", Number: 2}, {Service: "web", Number: 2}}) {
		t.Fatalf("releases = %+v", res.Releases)
	}
	if s := h.spec(orders, 2); !slices.Equal(s.Aliases, []string{"orders-db", "db"}) || !slices.Equal(s.Mounts, volume) ||
		s.Env["DOCK_SERVICE"] != "orders-db" || !strings.Contains(s.Env["DATABASE_URL"], "@orders-db:5432") {
		t.Fatalf("renamed database runs with %+v", s)
	}
	if s := h.spec(web, 2); !strings.Contains(s.Env["DATABASE_URL"], "@orders-db:5432") || s.Env["REPLICA_URL"] != "" {
		t.Fatalf("web runs with %v", s.Env)
	}
	changes, err := h.c.GetChanges(h.ctx, testSystem, db.Env(), false)
	if err != nil || changes.Count != 1 {
		t.Fatalf("staged = %+v, %v", changes, err)
	}
	_, err = h.c.GetService(h.ctx, testSystem, db)
	wantCode(t, "the old name", err, apitypes.CodeNotFound)
	if !strings.Contains(err.Error(), "orders-db") {
		t.Errorf("the old name's error doesn't say the new one: %v", err)
	}
	overview, err := h.c.Overview(h.ctx, testSystem, "shop")
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(overview.Environments[0].Services, func(s apitypes.ServiceOverview) bool { return s.Service.Name == "orders-db" })
	if got := overview.Environments[0].Services[i].PreviousNames; !slices.Equal(got, []string{"db"}) {
		t.Errorf("previous names = %v", got)
	}
	if got := h.targets(orders); !slices.Contains(got, "shop/production/db") {
		t.Errorf("its activity lost what it did as db: %v", got)
	}

	// The next deploy still answers to db, for worker.
	h.redeploy(orders)
	if s := h.spec(orders, 3); !slices.Equal(s.Aliases, []string{"orders-db", "db"}) {
		t.Fatalf("aliases while worker uses db: %v", s.Aliases)
	}
	_, err = h.c.CreateService(h.ctx, testSystem, db.Env(), apitypes.CreateServiceRequest{Name: "db"})
	wantCode(t, "a new service with a name in use", err, apitypes.CodeConflict)

	h.set(db.Env(), "worker", map[string]string{"DB_HOST": "orders-db"}, false)
	h.deploy(worker, "worker:2")
	h.redeploy(orders)
	if s := h.spec(orders, 4); !slices.Equal(s.Aliases, []string{"orders-db"}) {
		t.Fatalf("aliases once nobody uses db: %v", s.Aliases)
	}
	again := h.service("db", apitypes.CreateServiceRequest{})
	events, _ := h.c.ListAudit(h.ctx, testSystem, AuditFilter{Project: "shop", Environment: "production", Service: again.Service})
	if len(events) != 1 {
		t.Errorf("a new db shows the old one's activity: %+v", events)
	}
}

// When the release that answers to both names fails, nothing is renamed and
// the service runs as it did.
func TestRenameServiceFailsBeforeAnythingChanges(t *testing.T) {
	t.Parallel()
	h, db, web, _ := renameShop(t)
	h.rt.FailHealthCheck(func(s node.ContainerSpec) error {
		if slices.Contains(s.Aliases, "orders-db") {
			return errors.New("no")
		}
		return nil
	})
	_, err := h.c.RenameService(h.ctx, testSystem, db, apitypes.RenameServiceRequest{Name: "orders-db"})
	wantCode(t, "a rename whose release fails", err, apitypes.CodeConflict)
	svc, err := h.c.GetService(h.ctx, testSystem, db)
	if err != nil || svc.ActiveRelease == nil || *svc.ActiveRelease != 1 {
		t.Fatalf("db = %+v, %v", svc, err)
	}
	h.waitRunning(h.ctr(db, 1), h.ctr(web, 1), h.ctr(ServiceRef{"shop", "production", "worker"}, 1))
	if v := h.revealed(web)["DATABASE_URL"]; v != "${{db.DATABASE_URL}}" {
		t.Errorf("web's reference changed to %s", v)
	}
	h.rt.FailHealthCheck(nil)
	h.rename(db, "orders-db")
}

// A service that doesn't start with the new address keeps running with the
// old one, which the renamed service answers to until it does.
func TestRenameServiceAnswersToAFailedDependent(t *testing.T) {
	t.Parallel()
	h, db, web, worker := renameShop(t)
	h.set(db.Env(), "worker", map[string]string{"DB_HOST": "elsewhere"}, false)
	h.deploy(worker, "worker:2")
	h.rt.FailHealthCheck(func(s node.ContainerSpec) error {
		if strings.Contains(s.Env["DATABASE_URL"], "@orders-db") && s.Env["DOCK_SERVICE"] == "web" {
			return errors.New("no")
		}
		return nil
	})
	orders, _ := h.rename(db, "orders-db")
	if st := h.status(web, 2); st != apitypes.ReleaseFailed {
		t.Fatalf("web's release is %s", st)
	}
	h.redeploy(orders)
	if s := h.spec(orders, 3); !slices.Contains(s.Aliases, "db") {
		t.Fatalf("web runs with db, which nothing answers to: %v", s.Aliases)
	}
	h.rt.FailHealthCheck(nil)
	r, err := h.c.Restart(h.ctx, testSystem, web)
	if err != nil {
		t.Fatal(err)
	}
	h.wait(web, r.Number)
	if s := h.spec(web, r.Number); !strings.Contains(s.Env["DATABASE_URL"], "@orders-db") {
		t.Errorf("restarted with the old address: %s", s.Env["DATABASE_URL"])
	}
}

// A release from before a rename comes back with its image, and with
// today's name and variables.
func TestRollBackToBeforeARename(t *testing.T) {
	t.Parallel()
	h, db, web, _ := renameShop(t)
	image := h.spec(web, 1).Image
	h.set(db.Env(), "web", map[string]string{"MODE": "new"}, false)
	h.deploy(web, "web:2")
	h.rename(db, "orders-db")
	shop, _ := h.rename(web, "storefront")
	h.deploy(shop, "web:3")

	r, err := h.c.Rollback(h.ctx, testSystem, shop, 1)
	if err != nil {
		t.Fatal(err)
	}
	if got := h.wait(shop, r.Number); got.Status != apitypes.ReleaseActive {
		t.Fatalf("rollback: %s (%s)", got.Status, got.Error)
	}
	s := h.spec(shop, r.Number)
	if s.Image != image || !slices.Equal(s.Aliases, []string{"storefront"}) || !strings.Contains(s.Env["DATABASE_URL"], "@orders-db:5432") || s.Env["MODE"] != "new" {
		t.Errorf("rolled back to %s as %v with %v", s.Image, s.Aliases, s.Env)
	}
}

func TestRenameServiceRefusals(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	old := h.service("old", apitypes.CreateServiceRequest{})
	if _, err := h.c.ArchiveService(h.ctx, testSystem, old); err != nil {
		t.Fatal(err)
	}
	h.deploy(web, "app:1")
	rename := func(a Actor, ref ServiceRef, req apitypes.RenameServiceRequest) error {
		_, err := h.c.RenameService(h.ctx, a, ref, req)
		return err
	}
	for _, name := range []string{"", "Upper", "shared", "org", "web"} {
		wantCode(t, "name "+name, rename(testSystem, web, apitypes.RenameServiceRequest{Name: name}), apitypes.CodeValidation)
	}
	wantCode(t, "an archived service's name", rename(testSystem, web, apitypes.RenameServiceRequest{Name: "old"}), apitypes.CodeConflict)
	wantCode(t, "another identity", rename(testSystem, web, apitypes.RenameServiceRequest{Name: "app", ID: 99}), apitypes.CodeConflict)
	wantCode(t, "a deployer", rename(Actor{Kind: "token", OrgID: 1, Scope: apitypes.ScopeDeploy}, web, apitypes.RenameServiceRequest{Name: "app"}), apitypes.CodeForbidden)

	release := h.rt.HoldHealthChecks()
	defer release()
	r, err := h.c.DeployImage(h.ctx, testSystem, web, apitypes.DeployImageRequest{Image: "app:2"})
	if err != nil {
		t.Fatal(err)
	}
	wantCode(t, "while it deploys", rename(testSystem, web, apitypes.RenameServiceRequest{Name: "app"}), apitypes.CodeDeployInProgress)
	release()
	h.wait(web, r.Number)

	// An archived one frees its name.
	h.rename(old, "older")
	web, _ = h.rename(web, "old")

	h.lock("production")
	agent := Actor{Kind: "token", TokenID: 1, OrgID: 1, Scope: apitypes.ScopeAdmin}
	wantCode(t, "a locked environment", rename(agent, web, apitypes.RenameServiceRequest{Name: "app"}), apitypes.CodeEnvironmentLocked)
	if err := rename(agent, web, apitypes.RenameServiceRequest{Name: "app", DryRun: true}); err != nil {
		t.Errorf("a dry run in a locked environment: %v", err)
	}
}

// A service that is renamed twice still answers to its first name, and a
// name it answers to is nobody else's.
func TestRenameServiceTwice(t *testing.T) {
	t.Parallel()
	h, db, web, _ := renameShop(t)
	orders, _ := h.rename(db, "orders-db")
	sales, res := h.rename(orders, "sales-db")
	if s := h.spec(sales, res.Releases[0].Number); !slices.Equal(s.Aliases, []string{"sales-db", "orders-db", "db"}) {
		t.Fatalf("aliases after two renames: %v", s.Aliases)
	}
	_, err := h.c.RenameService(h.ctx, testSystem, web, apitypes.RenameServiceRequest{Name: "db"})
	wantCode(t, "another service's earlier name, in use", err, apitypes.CodeConflict)
	h.sharedDB("db", "")
	_, err = h.c.ConnectDatabase(h.ctx, testSystem, "db", apitypes.ConnectDatabaseRequest{Project: "shop", Service: "web"})
	wantCode(t, "a shared database under a name in use", err, apitypes.CodeConflict)

	back, res := h.rename(sales, "db")
	if s := h.spec(back, res.Releases[0].Number); s.Aliases[0] != "db" {
		t.Errorf("aliases with its first name back: %v", s.Aliases)
	}
}

// Dock itself reaches a renamed database, by the variable it was told to
// use and by an address someone typed.
func TestRenamedDatabaseIsReachedByDock(t *testing.T) {
	t.Parallel()
	h, db, _, _ := renameShop(t)
	h.setVars(db, map[string]string{"OWNER_URL": "postgres://owner:pw@db:5432/typed"})
	if _, err := h.c.UpdateDatabaseSettings(h.ctx, testSystem, db, apitypes.UpdateDatabaseSettingsRequest{DatabaseURLVariable: new("db.OWNER_URL")}); err != nil {
		t.Fatal(err)
	}
	orders, _ := h.rename(db, "orders-db")
	ss, err := h.c.loadService(h.ctx, 1, orders)
	if err != nil {
		t.Fatal(err)
	}
	if ss.svc.DatabaseUrlVariable != "orders-db.OWNER_URL" {
		t.Errorf("database_url_variable = %s", ss.svc.DatabaseUrlVariable)
	}
	eventually(t, "the database to run", func() bool { _, err := h.c.dbConnection(h.ctx, ss); return !errors.Is(err, errNotRunning) })
	if conn, err := h.c.dbConnection(h.ctx, ss); err != nil || conn.database != "typed" {
		t.Errorf("connects to %q, %v", conn.database, err)
	}
}

// A database that kept its name after its release for both names started is
// deployed as it was, and reached all along.
func TestRenameServiceThatStopsHalfway(t *testing.T) {
	t.Parallel()
	h, db, _, _ := renameShop(t)
	ss, err := h.c.loadService(h.ctx, 1, db)
	if err != nil {
		t.Fatal(err)
	}
	release := h.rt.HoldHealthChecks()
	defer release()
	done := make(chan error, 1)
	go func() {
		_, err := h.c.RenameService(h.ctx, testSystem, db, apitypes.RenameServiceRequest{Name: "orders-db"})
		done <- err
	}()
	both := h.waitReleases(db, 2)[0]
	sealed, err := h.c.box.Seal([]byte("late"), variableAAD(ss.env.ID, &ss.svc.ID, "LATE"))
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.InsertLiveVariable(h.ctx, store.InsertLiveVariableParams{EnvironmentID: ss.env.ID, ServiceID: &ss.svc.ID, Key: "LATE", Value: sealed, UpdatedAt: now()}); err != nil {
		t.Fatal(err)
	}
	release()
	wantCode(t, "a rename of what changed meanwhile", <-done, apitypes.CodeConflict)
	if _, err := h.c.dbConnection(h.ctx, ss); err != nil {
		t.Errorf("the database that answers to both names: %v", err)
	}
	h.wait(db, both.Number+1)
	if s := h.spec(db, both.Number+1); !slices.Equal(s.Aliases, []string{"db"}) || !strings.Contains(s.Env["DATABASE_URL"], "@db:") {
		t.Errorf("it runs with %v and %s", s.Aliases, s.Env["DATABASE_URL"])
	}
}

// A deploy of another service is waited for, and gets the new address after
// it.
func TestRenameServiceWaitsForDeploys(t *testing.T) {
	t.Parallel()
	h, db, web, _ := renameShop(t)
	h.rt.FailHealthCheck(func(s node.ContainerSpec) error {
		if slices.Equal(s.Aliases, []string{"orders-db", "db"}) {
			_, err := h.c.DeployImage(h.ctx, testSystem, web, apitypes.DeployImageRequest{Image: "web:2"})
			return err
		}
		return nil
	})
	h.rename(db, "orders-db")
	if s := h.spec(web, 3); h.wait(web, 3).ImageRef != h.wait(web, 2).ImageRef || !strings.Contains(s.Env["DATABASE_URL"], "@orders-db") {
		t.Fatalf("web runs %s with %v", s.Image, s.Env)
	}

	release := h.rt.HoldHealthChecks()
	defer release()
	r, err := h.c.DeployImage(h.ctx, testSystem, web, apitypes.DeployImageRequest{Image: "web:3"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = h.c.RenameService(h.ctx, testSystem, ServiceRef{"shop", "production", "orders-db"}, apitypes.RenameServiceRequest{Name: "db"})
	wantCode(t, "a rename while another service deploys", err, apitypes.CodeDeployInProgress)
	release()
	h.wait(web, r.Number)
}

// Commands name services too: they keep the old name answered, and are
// listed as something to change by hand.
// A backup reaches its database by name for as long as it runs, so a rename
// waits for it, and one that was asked for before a rename doesn't start.
func TestRenameServiceBesideABackup(t *testing.T) {
	t.Parallel()
	h, db, _, _ := renameShop(t)
	before, err := h.c.loadService(h.ctx, 1, db)
	if err != nil {
		t.Fatal(err)
	}
	running, done := make(chan struct{}), make(chan struct{})
	end := sync.OnceFunc(func() { close(done) })
	defer end()
	h.rt.OnJob(func(node.JobSpec) (node.JobResult, error) {
		close(running)
		<-done
		return node.JobResult{Output: resticOutput("aaaa1111aaaa", 10, "aaaa1111aaaa")}, nil
	})
	run, err := h.c.RunBackup(h.ctx, testSystem, db)
	if err != nil {
		t.Fatal(err)
	}
	<-running
	h.rt.OnJob(func(node.JobSpec) (node.JobResult, error) {
		return node.JobResult{Output: resticOutput("aaaa1111aaaa", 10, "aaaa1111aaaa")}, nil
	})
	for _, dry := range []bool{true, false} {
		_, err := h.c.RenameService(h.ctx, testSystem, db, apitypes.RenameServiceRequest{Name: "orders-db", DryRun: dry})
		wantCode(t, "a rename beside a backup", err, apitypes.CodeConflict)
	}
	end()
	if got := h.waitRun(db, run.ID); got.Status != apitypes.BackupSucceeded {
		t.Fatalf("backup: %+v", got)
	}

	renamed, _ := h.rename(db, "orders-db")
	wantCode(t, "a job with the old name", h.c.claimWhere(h.ctx, before, 0, nil, "back it up"), apitypes.CodeConflict)
	if h.c.claims.Busy(before.svc.ID) {
		t.Error("the refused job keeps the service")
	}
	if got := h.runBackup(renamed); got.Status != apitypes.BackupSucceeded {
		t.Errorf("backup after the rename: %+v", got)
	}
}

// renamedAndReplaced renames ref to to, gives its old name to the service
// again makes, and returns ref as it was looked up before that.
func (h *harness) renamedAndReplaced(ref ServiceRef, to string, again func()) (stale svcScope, renamed ServiceRef) {
	h.t.Helper()
	stale, err := h.c.loadService(h.ctx, 1, ref)
	if err != nil {
		h.t.Fatal(err)
	}
	renamed, _ = h.rename(ref, to)
	h.redeploy(renamed)
	again()
	return stale, renamed
}

// Recovery builds the image of the service it brings back, whatever that is
// called by then, and nothing of the one that took its name.
func TestRecoveryRebuildsARenamedService(t *testing.T) {
	t.Parallel()
	h, _ := gitHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	git := func() { h.connect(web, apitypes.GitConnectRequest{Repo: "acme/shop", Branch: "main"}) }
	git()
	if _, err := h.c.GitDeploy(h.ctx, testSystem, web, apitypes.GitDeployRequest{}); err != nil {
		t.Fatal(err)
	}
	h.gitSettled(web)
	h.wait(web, 1)
	stale, renamed := h.renamedAndReplaced(web, "storefront", func() {
		h.service("web", apitypes.CreateServiceRequest{})
		git()
	})
	lost, err := h.store.GetActiveRelease(h.ctx, stale.svc.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := h.c.rebuildLost(h.ctx, stale, lost, lost); !strings.Contains(got, "acme/shop") {
		t.Fatalf("rebuild = %q", got)
	}
	h.gitSettled(renamed)
	h.gitSettled(web)
	if rels, err := h.c.ListReleases(h.ctx, testSystem, renamed, 1); err != nil || rels[0].Number != lost.Number+1 || rels[0].Commit == nil {
		t.Errorf("the lost service's newest release = %+v, %v", rels, err)
	}
	if rels, err := h.c.ListReleases(h.ctx, testSystem, web, 1); err != nil || len(rels) != 0 {
		t.Errorf("the one that took its name was built: %+v, %v", rels, err)
	}
}

// Dock makes its logins in the database it set out to, not in the one that
// took its name while it waited to try again.
func TestDataAccessOfARenamedDatabase(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.opts.DataEngines = []data.Engine{drillEngine{}}
	h.restart()
	db := h.templateDB("db", apitypes.TemplatePostgres)
	stale, _ := h.renamedAndReplaced(db, "orders-db", func() { h.templateDB("db", apitypes.TemplatePostgres) })
	eventually(t, "the setup by their own deploys", func() bool {
		var n int
		err := h.store.DB.QueryRowContext(h.ctx, "SELECT count(*) FROM data_access").Scan(&n)
		return err == nil && n == 2
	})
	if _, err := h.store.DB.ExecContext(h.ctx, "DELETE FROM data_access"); err != nil {
		t.Fatal(err)
	}
	h.c.afterActive(h.ctx, stale)
	var ids []int64
	rows, err := h.store.DB.QueryContext(h.ctx, "SELECT service_id FROM data_access")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil || !slices.Equal(ids, []int64{stale.svc.ID}) {
		t.Errorf("logins were made in %v, want only %d: %v", ids, stale.svc.ID, err)
	}
}

func TestRenameServiceInACommand(t *testing.T) {
	t.Parallel()
	h, db, _, worker := renameShop(t)
	h.set(db.Env(), "worker", map[string]string{"DB_HOST": "elsewhere"}, false)
	if _, err := h.c.UpdateService(h.ctx, testSystem, worker, apitypes.UpdateServiceRequest{StartCommand: new("wait-for db:5432 && work"), Apply: true}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "worker to deploy", func() bool {
		svc, err := h.c.GetService(h.ctx, testSystem, worker)
		return err == nil && svc.ActiveRelease != nil && *svc.ActiveRelease == 2
	})
	orders, res := h.rename(db, "orders-db")
	if !slices.Equal(res.ByHand, []string{"worker.start_command"}) {
		t.Errorf("by hand = %v", res.ByHand)
	}
	r := h.redeploy(orders)
	if s := h.spec(orders, r.Number); !slices.Contains(s.Aliases, "db") {
		t.Errorf("worker's command uses db, which nothing answers to: %v", s.Aliases)
	}
}

// A rollback brings back a reference with the name its service has now, and
// today's variables once nothing answers to an address the release has.
func TestRollBackAcrossARename(t *testing.T) {
	t.Parallel()
	h, db, web, worker := renameShop(t)
	h.setVars(web, map[string]string{"DATABASE_URL": "none", "DB_USER": "${{db.POSTGRES_USER}}"})
	named := h.deploy(web, "web:2")
	h.setVars(web, map[string]string{"DB_USER": "someone"})
	orders, _ := h.rename(db, "orders-db")
	r, err := h.c.Rollback(h.ctx, testSystem, web, named.Number)
	if err != nil {
		t.Fatal(err)
	}
	if got := h.wait(web, r.Number); got.Status != apitypes.ReleaseActive {
		t.Fatalf("rollback: %s (%s)", got.Status, got.Error)
	}
	if v := h.revealed(web)["DB_USER"]; v != "${{orders-db.POSTGRES_USER}}" {
		t.Errorf("rolled back to a reference to %s", v)
	}

	typed := h.redeploy(worker)
	h.set(db.Env(), "worker", map[string]string{"DB_HOST": "orders-db"}, false)
	h.deploy(worker, "worker:2")
	h.redeploy(orders)
	if r, err = h.c.Rollback(h.ctx, testSystem, worker, typed.Number); err != nil {
		t.Fatal(err)
	}
	h.wait(worker, r.Number)
	if s := h.spec(worker, r.Number); s.Env["DB_HOST"] != "orders-db" {
		t.Errorf("rolled back to %s, which nothing answers to", s.Env["DB_HOST"])
	}

	// The release that runs answers to db, the one that starts doesn't.
	ss, err := h.c.loadService(h.ctx, 1, orders)
	if err != nil {
		t.Fatal(err)
	}
	active, err := h.store.GetActiveRelease(h.ctx, ss.svc.ID)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := h.c.openConfig(active)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Aliases = []string{"orders-db", "db"}
	if _, err := h.c.answerToBoth(h.ctx, testSystem, ss, "db", &cfg); err != nil {
		t.Fatal(err)
	}
	release := h.rt.HoldHealthChecks()
	defer release()
	last, err := h.c.startRelease(h.ctx, testSystem, ss, releaseSpec{source: apitypes.SourceConfig})
	if err != nil {
		t.Fatal(err)
	}
	if now, next, err := h.c.answersTo(h.ctx, h.store.Queries, ss.svc.ID, "db"); !now || next || err != nil {
		t.Errorf("answers to db now: %v, next: %v, %v", now, next, err)
	}
	release()
	h.wait(orders, last.Number)
}

// A copy of an environment answers to the earlier names in use there.
func TestCloneAnswersToEarlierNames(t *testing.T) {
	t.Parallel()
	h, db, _, _ := renameShop(t)
	h.rename(db, "orders-db")
	if _, err := h.c.CloneEnvironment(h.ctx, testSystem, db.Env(), apitypes.CloneEnvironmentRequest{Name: "staging"}); err != nil {
		t.Fatal(err)
	}
	h.set(EnvRef{"shop", "staging"}, "worker", map[string]string{"DB_HOST": "db"}, false)
	h.deploy(ServiceRef{"shop", "staging", "worker"}, "worker:1")
	orders := ServiceRef{"shop", "staging", "orders-db"}
	r := h.deploy(orders, "postgres:17")
	if s := h.spec(orders, r.Number); !slices.Equal(s.Aliases, []string{"orders-db", "db"}) {
		t.Errorf("the copy answers to %v", s.Aliases)
	}

	if _, err := h.c.SetOrgEnvironment(h.ctx, testSystem, "qa", apitypes.SetOrgEnvironmentRequest{AnyServer: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.CloneEnvironment(h.ctx, testSystem, db.Env(), apitypes.CloneEnvironmentRequest{Name: "qa", CopyValues: true}); err != nil {
		t.Fatal(err)
	}
	orders = ServiceRef{"shop", "qa", "orders-db"}
	r = h.deploy(orders, "postgres:17")
	if s := h.spec(orders, r.Number); !slices.Equal(s.Aliases, []string{"orders-db", "db"}) {
		t.Errorf("the copy that starts before worker answers to %v", s.Aliases)
	}
}

// The detail of a query is masked by the columns of the database it ran on,
// whatever that is called now and whatever has its name.
func TestRenamedDatabaseKeepsItsMask(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.grantGroup("Developers", apitypes.GrantRequest{Role: "data:read", Kinds: []string{"production"}})
	admin, dev := h.user("admin@x", apitypes.ScopeAdmin), h.user("dev@x", apitypes.ScopeDeploy)
	cache := h.service("cache", apitypes.CreateServiceRequest{Image: "redis:7"})
	ss, err := h.c.loadService(h.ctx, 1, cache)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.AddSensitiveKey(h.ctx, store.AddSensitiveKeyParams{ServiceID: ss.svc.ID, Pattern: "session:*"}); err != nil {
		t.Fatal(err)
	}
	dataHost{h.c}.Audit(h.ctx, panelActor(admin), &svcData{ss}, datapanel.AuditEntry{
		Action: apitypes.AuditDataCommit, Summary: "committed changeset 1",
		Detail: &datapanel.AuditDetail{SQL: "SET session:1 s3cret-token KEEPTTL", Outcome: apitypes.OutcomeOK},
	})
	h.rename(cache, "sessions")
	h.service("cache", apitypes.CreateServiceRequest{Image: "redis:7"})
	evs, err := h.c.ListAudit(h.ctx, admin, AuditFilter{Action: apitypes.AuditDataCommit})
	if err != nil || len(evs) != 1 || evs[0].DetailID == nil {
		t.Fatalf("events: %+v %v", evs, err)
	}
	if d, err := h.c.GetAuditDetail(h.ctx, dev, *evs[0].DetailID); err != nil || strings.Contains(d.SQL, "s3cret") {
		t.Errorf("a masked caller read %q %v", d.SQL, err)
	}
}

// Every template's own variables follow its name.
func TestRenameTemplates(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	for _, tpl := range []apitypes.Template{apitypes.TemplatePostgres, apitypes.TemplateRedis, apitypes.TemplateLibSQL} {
		name := string(tpl)
		is, _ := h.rename(h.templateDB(name, tpl), "my-"+name)
		for k, v := range h.revealed(is) {
			if strings.Contains(v, "@"+name+":") || strings.Contains(v, "//"+name+":") {
				t.Errorf("%s: %s = %s", tpl, k, v)
			}
		}
	}
}

// Of two services that were called the same, only the one that had the name
// last answers to it, whichever deploys first.
func TestAnEarlierNameHasOneService(t *testing.T) {
	t.Parallel()
	for name, deployed := range map[string]bool{"both deployed": true, "the later one never deployed": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, db, _, worker := renameShop(t)
			h.set(db.Env(), "worker", map[string]string{"DB_HOST": "none"}, false)
			h.deploy(worker, "worker:2")
			first, _ := h.rename(db, "first-db")
			h.redeploy(first)

			if _, err := h.c.CreateService(h.ctx, testSystem, db.Env(), apitypes.CreateServiceRequest{Name: "db"}); err != nil {
				t.Fatal(err)
			}
			if deployed {
				h.deploy(db, "db:1")
			}
			h.set(db.Env(), "worker", map[string]string{"DB_HOST": "db"}, false)
			h.deploy(worker, "worker:3")
			second, _ := h.rename(db, "second-db")
			for i := range 2 {
				if s := h.spec(first, h.redeploy(first).Number); !slices.Equal(s.Aliases, []string{"first-db"}) {
					t.Errorf("the one that was called db first answers to %v", s.Aliases)
				}
				if s := h.spec(second, h.deploy(second, fmt.Sprintf("db:%d", i+2)).Number); !slices.Equal(s.Aliases, []string{"second-db", "db"}) {
					t.Errorf("the one worker uses answers to %v", s.Aliases)
				}
			}

			ss, err := h.c.loadService(h.ctx, 1, worker)
			if err != nil {
				t.Fatal(err)
			}
			_, err = h.c.copyVolumeService(h.ctx, ss, "db")
			wantCode(t, "restoring a backup as db", err, apitypes.CodeConflict)

			// A release's time is in whole seconds.
			if _, err := h.store.DB.ExecContext(h.ctx, "UPDATE service_places SET left_at = ?", now().Add(-time.Minute)); err != nil {
				t.Fatal(err)
			}
			h.set(db.Env(), "worker", map[string]string{"MODE": "old"}, false)
			old := h.deploy(worker, "worker:4")
			h.set(db.Env(), "worker", map[string]string{"MODE": "new"}, false)
			h.deploy(worker, "worker:5")
			back, err := h.c.Rollback(h.ctx, testSystem, worker, old.Number)
			if err != nil {
				t.Fatal(err)
			}
			h.wait(worker, back.Number)
			if mode := h.spec(worker, back.Number).Env["MODE"]; mode != "old" {
				t.Errorf("worker rolled back to MODE=%s", mode)
			}

			if _, err := h.c.ArchiveService(h.ctx, testSystem, second); err != nil {
				t.Fatal(err)
			}
			if _, err := h.c.CloneEnvironment(h.ctx, testSystem, db.Env(), apitypes.CloneEnvironmentRequest{Name: "staging", CopyValues: true}); err != nil {
				t.Fatal(err)
			}
			copied := ServiceRef{"shop", "staging", "first-db"}
			if s := h.spec(copied, h.deploy(copied, "postgres:17").Number); !slices.Equal(s.Aliases, []string{"first-db"}) {
				t.Errorf("without the one worker uses, a clone's answers to %v", s.Aliases)
			}
		})
	}
}

// A clone leaves out an archived service, and its name stays unused there.
func TestCloneWithoutTheServiceThatHasAnEarlierName(t *testing.T) {
	t.Parallel()
	h, db, _, worker := renameShop(t)
	h.set(db.Env(), "worker", map[string]string{"DB_HOST": "none"}, false)
	h.deploy(worker, "worker:2")
	first, _ := h.rename(db, "first-db")
	h.redeploy(first)
	h.service("db", apitypes.CreateServiceRequest{})
	h.set(db.Env(), "worker", map[string]string{"DB_HOST": "db"}, true)
	if _, err := h.c.ArchiveService(h.ctx, testSystem, db); err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.CloneEnvironment(h.ctx, testSystem, db.Env(), apitypes.CloneEnvironmentRequest{Name: "staging", CopyValues: true}); err != nil {
		t.Fatal(err)
	}
	copied := ServiceRef{"shop", "staging", "first-db"}
	if s := h.spec(copied, h.deploy(copied, "postgres:17").Number); !slices.Equal(s.Aliases, []string{"first-db"}) {
		t.Errorf("the copy answers to %v", s.Aliases)
	}
}

// An earlier name that is another's now stays that one's, a shared
// database's too, whatever the renamed service runs again.
func TestAnEarlierNameIsAnothers(t *testing.T) {
	t.Parallel()
	h, db, _, worker := renameShop(t)
	orders, res := h.rename(db, "orders-db")
	h.setVars(worker, map[string]string{"DB_HOST": "orders-db"})
	h.redeploy(orders)
	h.service("db", apitypes.CreateServiceRequest{})
	r, err := h.c.Rollback(h.ctx, testSystem, orders, res.Releases[0].Number)
	if err != nil {
		t.Fatal(err)
	}
	h.wait(orders, r.Number)
	if s := h.spec(orders, r.Number); !slices.Equal(s.Aliases, []string{"orders-db"}) {
		t.Errorf("rolled back, it answers to %v", s.Aliases)
	}
}

func TestAnEarlierNameIsASharedDatabases(t *testing.T) {
	t.Parallel()
	h := newSharedHarness(t)
	h.app("shop")
	was := h.service("main", apitypes.CreateServiceRequest{})
	h.deploy(was, "app:1")
	helper, _ := h.rename(was, "helper")
	h.redeploy(helper)
	h.connect(apitypes.ConnectDatabaseRequest{Project: "shop", Service: "web"})
	h.waitStatus(ServiceRef{"shop", "production", "web"}, 2, apitypes.ReleaseActive)
	r := h.redeploy(helper)
	if s := h.spec(helper, r.Number); !slices.Equal(s.Aliases, []string{"helper"}) {
		t.Errorf("it answers to %v, of which main is the shared database", s.Aliases)
	}
}

// A release keeps an address only while it means the service it did when the
// release was made, its own earlier name too.
func TestRollBackWhenAnEarlierNameIsAnothers(t *testing.T) {
	t.Parallel()
	h, db, _, worker := renameShop(t)
	env := db.Env()
	back := func(ref ServiceRef, to int64, key, want string) {
		t.Helper()
		r, err := h.c.Rollback(h.ctx, testSystem, ref, to)
		if err != nil {
			t.Fatal(err)
		}
		h.wait(ref, r.Number)
		if got := h.spec(ref, r.Number).Env[key]; got != want {
			t.Errorf("%s rolled back to %s=%s, want %s", ref.Service, key, got, want)
		}
	}
	h.set(env, "db", map[string]string{"SELF": "db"}, false)
	orders, _ := h.rename(db, "orders-db")
	h.minutePasses("services.created_at", "releases.created_at", "service_places.since", "service_places.left_at")
	own, typed := h.deploy(orders, "postgres:17"), h.redeploy(worker)
	h.set(env, "worker", map[string]string{"DB_HOST": "orders-db"}, false)
	h.deploy(worker, "worker:2")
	h.set(env, "orders-db", map[string]string{"SELF": "orders-db"}, false)
	h.deploy(orders, "postgres:17")
	h.redeploy(orders)

	h.minutePasses("services.created_at", "releases.created_at", "service_places.since", "service_places.left_at")
	another := h.service("db", apitypes.CreateServiceRequest{})
	h.deploy(another, "db:1")
	back(worker, typed.Number, "DB_HOST", "orders-db")
	back(orders, own.Number, "SELF", "orders-db")
	h.set(env, "worker", map[string]string{"DB_HOST": "db"}, false)
	means := h.deploy(worker, "worker:3")
	h.set(env, "worker", map[string]string{"DB_HOST": "none"}, false)
	h.deploy(worker, "worker:4")
	back(worker, means.Number, "DB_HOST", "db")

	// It leaves the name and gets it back.
	h.set(env, "worker", map[string]string{"DB_HOST": "none"}, false)
	h.deploy(worker, "worker:5")
	h.minutePasses("services.created_at", "releases.created_at", "service_places.since", "service_places.left_at")
	another, _ = h.rename(another, "b2")
	h.rename(another, "db")
	back(worker, typed.Number, "DB_HOST", "none")
	h.set(env, "worker", map[string]string{"DB_HOST": "none"}, false)
	back(worker, means.Number, "DB_HOST", "db")
}

// The release that a rename makes of a service that refers to it runs again
// as it did, also when the new name was another's.
func TestRollBackToTheReleaseOfARename(t *testing.T) {
	t.Parallel()
	h, db, web, worker := renameShop(t)
	h.set(db.Env(), "worker", map[string]string{"DB_HOST": "none"}, false)
	h.deploy(worker, "worker:2")
	orders, _ := h.rename(db, "orders-db")
	h.redeploy(orders)
	h.setVars(web, map[string]string{"DATABASE_URL": "http://${{worker.DOCK_SERVICE}}", "MODE": "old"})
	h.setVars(worker, map[string]string{"SELF": "http://${{worker.DOCK_SERVICE}}", "MODE": "old"})
	worker, res := h.rename(worker, "db")
	made := map[string]int64{}
	for _, r := range res.Releases {
		made[r.Service] = r.Number
	}
	h.setVars(web, map[string]string{"MODE": "new"})
	r, err := h.c.Rollback(h.ctx, testSystem, web, made["web"])
	if err != nil {
		t.Fatal(err)
	}
	h.wait(web, r.Number)
	if s := h.spec(web, r.Number); s.Env["MODE"] != "old" || s.Env["DATABASE_URL"] != "http://db" {
		t.Errorf("rolled back to %v", s.Env)
	}

	// Its own release is made first, and its name is new once that runs.
	h.minutePasses("releases.created_at")
	h.setVars(worker, map[string]string{"MODE": "new"})
	r, err = h.c.Rollback(h.ctx, testSystem, worker, made["db"])
	if err != nil {
		t.Fatal(err)
	}
	h.wait(worker, r.Number)
	if s := h.spec(worker, r.Number); s.Env["MODE"] != "old" || s.Env["SELF"] != "http://db" {
		t.Errorf("the renamed service rolled back to %v", s.Env)
	}
}

// Nobody gets the new name while the service that will have it starts.
func TestTheNewNameIsReserved(t *testing.T) {
	t.Parallel()
	h, db, _, _ := renameShop(t)
	var taken error
	h.rt.FailHealthCheck(func(s node.ContainerSpec) error {
		if slices.Equal(s.Aliases, []string{"orders-db", "db"}) {
			_, taken = h.c.CreateService(h.ctx, testSystem, db.Env(), apitypes.CreateServiceRequest{Name: "orders-db"})
		}
		return nil
	})
	h.rename(db, "orders-db")
	wantCode(t, "a new service with the name", taken, apitypes.CodeConflict)
}

// Renamed there and back, a service's old releases run as they did, and one
// named like its project frees its name.
func TestRollBackToTheSameName(t *testing.T) {
	t.Parallel()
	h, db, web, _ := renameShop(t)
	h.setVars(web, map[string]string{"MODE": "new"})
	orders, _ := h.rename(db, "orders-db")
	h.rename(orders, "db")
	r, err := h.c.Rollback(h.ctx, testSystem, web, 1)
	if err != nil {
		t.Fatal(err)
	}
	h.wait(web, r.Number)
	if s := h.spec(web, r.Number); s.Env["MODE"] != "" {
		t.Errorf("rolled back to release 1 with today's variables: %v", s.Env)
	}

	shop := h.service("shop", apitypes.CreateServiceRequest{})
	h.deploy(shop, "shop:1")
	site, _ := h.rename(shop, "site")
	n := h.redeploy(site)
	if s := h.spec(site, n.Number); !slices.Equal(s.Aliases, []string{"site"}) {
		t.Errorf("nobody uses shop, but it answers to %v", s.Aliases)
	}
}

func TestCalledLater(t *testing.T) {
	t.Parallel()
	at := func(minute int) time.Time { return time.Date(2026, 1, 1, 0, minute, 0, 0, time.UTC) }
	env := new(int64(7))
	svcs := []store.Service{{ID: 1, Name: "b"}, {ID: 2, Name: "a"}}
	places := []store.ServicePlace{
		{ServiceID: 1, EnvironmentID: env, Name: "a", Since: at(0), LeftAt: at(10)},
		{ServiceID: 2, EnvironmentID: env, Name: "b", Since: at(0), LeftAt: at(11)},
		{ServiceID: 1, EnvironmentID: env, Name: "tmp", Since: at(10), LeftAt: at(12)},
		{ServiceID: 3, EnvironmentID: env, Name: "moved", Since: at(0), LeftAt: at(12)},
		{ServiceID: 1, EnvironmentID: new(int64(8)), Name: "c", Since: at(0), LeftAt: at(9)},
	}
	if got, gone := calledLater(*env, places, svcs, at(5), "${{a.PW}} ${{b.PW}} ${{c.PW}}"); got != "${{b.PW}} ${{a.PW}} ${{c.PW}}" || gone {
		t.Errorf("after they swapped names: %s", got)
	}
	if got, _ := calledLater(*env, places, svcs, at(20), "${{a.PW}}"); got != "${{a.PW}}" {
		t.Errorf("a value from after the renames: %s", got)
	}
	if _, gone := calledLater(*env, places, svcs, at(5), "${{moved.PW}}"); !gone {
		t.Error("a service that moved away isn't missed")
	}
}
