package core

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/data/demo"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/restic"
	"github.com/NordTempo/tempoDock/internal/store"
)

func (h *harness) sharedDB(name, env string) ServiceRef {
	h.t.Helper()
	svc, err := h.c.CreateSharedDatabase(h.ctx, testSystem, apitypes.CreateDatabaseRequest{Name: name, Environment: env})
	if err != nil {
		h.t.Fatal(err)
	}
	ref := ServiceRef{svc.Project, svc.Environment, svc.Name}
	h.waitStatus(ref, 1, apitypes.ReleaseActive)
	return ref
}

func TestSharedDatabaseIsAProjectOfItsOwn(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.service("web", apitypes.CreateServiceRequest{Image: "app:1"})
	db := h.sharedDB("main", "")
	if db != (ServiceRef{"main", "production", "main"}) {
		t.Fatalf("created %+v", db)
	}
	h.sharedDB("main", "staging")

	list, err := h.c.ListDatabases(h.ctx, testSystem)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, d := range list {
		if d.Shared {
			got = append(got, d.Service+" "+d.Environment+" "+string(d.EnvironmentKind))
		}
	}
	if s := strings.Join(got, ", "); s != "main production production, main staging non_production" {
		t.Errorf("shared databases: %s", s)
	}
	projects, err := h.c.ListProjects(h.ctx, testSystem, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(projects) != 1 || projects[0].Name == "main" {
		t.Errorf("the shared database is listed as a project: %+v", projects)
	}

	for name, call := range map[string]func() error{
		"a second one for production": func() error {
			_, err := h.c.CreateSharedDatabase(h.ctx, testSystem, apitypes.CreateDatabaseRequest{Name: "main"})
			return err
		},
		"a project's name": func() error {
			_, err := h.c.CreateSharedDatabase(h.ctx, testSystem, apitypes.CreateDatabaseRequest{Name: projects[0].Name})
			return err
		},
		"another engine": func() error {
			_, err := h.c.CreateSharedDatabase(h.ctx, testSystem, apitypes.CreateDatabaseRequest{Name: "cache", Template: apitypes.TemplateRedis})
			return err
		},
		"a service beside it": func() error {
			_, err := h.c.CreateService(h.ctx, testSystem, db.Env(), apitypes.CreateServiceRequest{Name: "web", Image: "app:1"})
			return err
		},
		"a clone of it": func() error {
			_, err := h.c.CloneEnvironment(h.ctx, testSystem, db.Env(), apitypes.CloneEnvironmentRequest{Name: "dev"})
			return err
		},
		"another name": func() error {
			_, err := h.c.RenameProject(h.ctx, testSystem, "main", apitypes.RenameProjectRequest{Name: "core"})
			return err
		},
		"sleep": func() error {
			_, err := h.c.SetEnvironmentSleep(h.ctx, testSystem, EnvRef{"main", "staging"}, apitypes.SetSleepRequest{AfterMinutes: 30})
			return err
		},
		"a developer making one": func() error {
			_, err := h.c.CreateSharedDatabase(h.ctx, h.user("dev@example.com", apitypes.ScopeDeploy), apitypes.CreateDatabaseRequest{Name: "other"})
			return err
		},
	} {
		if call() == nil {
			t.Errorf("%s is allowed", name)
		}
	}

	if _, err := h.c.ArchiveProject(h.ctx, testSystem, "main"); err != nil {
		t.Fatal(err)
	}
	if all, err := h.c.ListProjects(h.ctx, testSystem, true); err != nil || !slices.ContainsFunc(all, func(p apitypes.Project) bool { return p.Name == "main" }) {
		t.Errorf("an archived shared database is listed nowhere: %+v, %v", all, err)
	}
}

// A create that was cut short after its environment is finished by the
// next one.
func TestSharedDatabaseCreatedAgain(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	p, err := h.c.store.CreateDatabaseProject(h.ctx, store.CreateDatabaseProjectParams{OrgID: testSystem.OrgID, Name: "main"})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.c.store.Tx(h.ctx, func(q *store.Queries) error {
		_, err := h.c.createEnv(h.ctx, q, nil, p, newEnv{name: "production", kind: apitypes.KindProduction})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	h.sharedDB("main", "")
}

// A backup or restore that misses some databases names them, and keeps what
// has the others.
func TestSharedDatabaseRestoredInPart(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	db := h.sharedDB("main", "")
	h.rt.OnJob(func(spec node.JobSpec) (node.JobResult, error) {
		if strings.Contains(spec.Name, "_restore") {
			return node.JobResult{Output: restic.NotRestored + "\npg_restore: error: no function\n" + restic.NotRestored + " docs my-app\n"}, nil
		}
		return node.JobResult{Output: restic.NotBackedUp + "\n" + restic.NotBackedUp + " inbox\n" + strings.Repeat("a snapshot\n", 4<<10) + resticOutput("aaaa1111aaaa", 4096, "aaaa1111aaaa")}, nil
	})
	run := h.runBackup(db)
	if run.Status != apitypes.BackupSucceeded || !strings.HasPrefix(run.Error, "inbox could not be backed up") {
		t.Errorf("backup: %+v", run)
	}
	res, err := h.c.RestoreBackup(h.ctx, testSystem, db, apitypes.RestoreBackupRequest{Snapshot: run.Snapshot})
	if err != nil {
		t.Fatal(err)
	}
	if done := h.waitRun(db, res.Restore.ID); done.Status != apitypes.BackupFailed || !strings.Contains(done.Error, "docs, my-app") {
		t.Errorf("restore: %+v", done)
	}
	ss, err := h.c.loadService(h.ctx, testSystem.OrgID, ServiceRef{"main", "production", "main-restored"})
	if err != nil || ss.svc.ArchivedAt != nil {
		t.Errorf("the restored service is gone: %v", err)
	}
}

// One project's data comes back while the others go on: loaded beside what
// there is, which stays, and is as it was when anything fails.
func TestRestoreOneProjectsData(t *testing.T) {
	t.Parallel()
	h := newSharedHarness(t)
	for _, project := range []string{"docs", "blog"} {
		ref := h.app(project)
		h.connect(apitypes.ConnectDatabaseRequest{Project: project})
		h.waitStatus(ref, 2, apitypes.ReleaseActive)
	}
	unused := func() []string {
		t.Helper()
		sd, err := h.c.SharedDatabase(h.ctx, testSystem, "main", "")
		if err != nil || len(sd.Connections) != 2 {
			t.Errorf("%+v, %v", sd, err)
		}
		return sd.Unused
	}
	var loaded map[string]string
	jobErr := errors.New("the disk is full")
	h.rt.OnJob(func(spec node.JobSpec) (node.JobResult, error) {
		if !strings.Contains(spec.Name, "_restore") {
			return node.JobResult{Output: resticOutput("aaaa1111aaaa", 4096, "aaaa1111aaaa")}, nil
		}
		loaded = spec.Env
		// The others go on, and nobody gets in the way of the restore.
		if err := h.c.shared.Sync(h.ctx, h.id); err != nil || !h.engine.loading(h.id) {
			t.Errorf("the database being filled is gone: %v", err)
		}
		if _, err := h.c.ConnectDatabase(h.ctx, testSystem, "main", apitypes.ConnectDatabaseRequest{Project: "blog", Data: "docs"}); CodeOf(err) != apitypes.CodeConflict {
			t.Errorf("connect to data that is being restored: %v", err)
		}
		return node.JobResult{}, jobErr
	})
	snapshot := h.runBackup(h.db).Snapshot
	req := apitypes.RestoreBackupRequest{Snapshot: snapshot, Database: "docs"}
	restore := func() apitypes.BackupRun {
		t.Helper()
		res, err := h.c.RestoreBackup(h.ctx, testSystem, h.db, req)
		if err != nil {
			t.Fatal(err)
		}
		return h.waitRun(h.db, res.Restore.ID)
	}
	fails := func(what string) {
		t.Helper()
		if run := restore(); run.Status != apitypes.BackupFailed || len(unused()) != 0 || h.engine.loading(h.id) {
			t.Errorf("%s: %+v, unused %q", what, run, unused())
		}
	}
	fails("a load that fails")
	jobErr = nil
	h.engine.finish = func(func()) error { return errors.New("too slow") }
	fails("a last step that fails")
	h.engine.finish = nil
	if run := restore(); run.Status != apitypes.BackupSucceeded || run.Database != "docs" {
		t.Errorf("restore: %+v", run)
	}
	if loaded["DOCK_DATABASE"] != "docs" || loaded["DOCK_INTO"] != "docs~restoring" || loaded["DOCK_OWNER"] != "docs_owner" {
		t.Errorf("loaded: %q", loaded)
	}
	h.engine.finish = func(done func()) error {
		done()
		return errors.New("the connection was lost")
	}
	if run := restore(); run.Status != apitypes.BackupSucceeded {
		t.Errorf("a restore whose answer was lost: %+v", run)
	}
	kept := unused()
	if len(kept) != 2 || !strings.HasPrefix(kept[0], "docs_2") || !strings.HasPrefix(kept[1], "docs_2") {
		t.Errorf("kept %q", kept)
	}
	if _, err := h.store.DB.ExecContext(h.ctx, "UPDATE backups SET started_at = datetime('now', '-1 hour') WHERE operation = 'backup'"); err != nil {
		t.Fatal(err)
	}
	req.Database = kept[0]
	if _, err := h.c.RestoreBackup(h.ctx, testSystem, h.db, req); CodeOf(err) != apitypes.CodeValidation {
		t.Errorf("restore a database the backup is too old for: %v", err)
	}

	req.Database = "nobody"
	if _, err := h.c.RestoreBackup(h.ctx, testSystem, h.db, req); CodeOf(err) != apitypes.CodeNotFound {
		t.Errorf("restore a database that isn't there: %v", err)
	}
}

func TestSharedDatabaseBacksUpEveryDatabase(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	db := h.sharedDB("main", "")
	var script string
	h.rt.OnJob(func(spec node.JobSpec) (node.JobResult, error) {
		if !strings.Contains(spec.Name, "_backup") {
			return node.JobResult{}, nil
		}
		script = spec.Script
		return node.JobResult{Output: resticOutput("aaaa1111aaaa", 4096, "aaaa1111aaaa")}, nil
	})
	if run := h.runBackup(db); run.Status != apitypes.BackupSucceeded {
		t.Fatalf("backup: %+v", run)
	}
	if script != restic.BackupAllScript(apitypes.BackupPostgres) {
		t.Error("the backup dumps one database of the server")
	}
}

// A MySQL is shared as a Postgres is, and refuses what only one of those
// can do.
func TestSharedMySQL(t *testing.T) {
	t.Parallel()
	h := &sharedHarness{harness: newHarness(t)}
	h.opts.DataEngines = DataEngines(demo.New())
	h.restart()
	name := "customer-orders-archive"
	app := h.app(name)
	svc, err := h.c.CreateSharedDatabase(h.ctx, testSystem, apitypes.CreateDatabaseRequest{Name: "main", Template: apitypes.TemplateMySQL})
	if err != nil {
		t.Fatal(err)
	}
	db := ServiceRef{svc.Project, svc.Environment, svc.Name}
	h.waitStatus(db, 1, apitypes.ReleaseActive)

	own := h.connect(apitypes.ConnectDatabaseRequest{Project: name})
	if own.Data != name || own.Access != apitypes.DatabaseOwner || len(own.Login) > 32 {
		t.Errorf("connected: %+v", own)
	}
	h.waitStatus(app, 2, apitypes.ReleaseActive)
	spec, _ := h.rt.Spec(h.ctr(app, 2))
	if url := spec.Env["DATABASE_URL"]; !strings.HasPrefix(url, "mysql://"+own.Login+":") || !strings.HasSuffix(url, "@main:3306/"+name) {
		t.Errorf("DATABASE_URL = %s", url)
	}

	if _, err := h.c.ImportDump(h.ctx, testSystem, db, "shop.sql", strings.NewReader("-- MySQL dump 10.13\nCREATE TABLE t (n int);\n")); CodeOf(err) != apitypes.CodeValidation || !strings.Contains(err.Error(), "shared database") {
		t.Errorf("an import, which would replace every project's data: %v", err)
	}
	for what, call := range map[string]func() error{
		"move in": func() error {
			_, err := h.c.ConnectDatabase(h.ctx, testSystem, "main", apitypes.ConnectDatabaseRequest{Project: name, From: "web"})
			return err
		},
		"restore one project's data": func() error {
			_, err := h.c.RestoreBackup(h.ctx, testSystem, db, apitypes.RestoreBackupRequest{Snapshot: "aaaa1111", Database: name})
			return err
		},
	} {
		if err := call(); CodeOf(err) != apitypes.CodeValidation || !strings.Contains(err.Error(), "only a shared Postgres can") {
			t.Errorf("%s: %v", what, err)
		}
	}
}
