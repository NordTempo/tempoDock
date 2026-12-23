package core

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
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
	h := newHarness(t)
	p, err := h.c.store.CreateDatabaseProject(h.ctx, store.CreateDatabaseProjectParams{OrgID: testSystem.OrgID, Name: "main"})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.c.store.Tx(h.ctx, func(q *store.Queries) error {
		_, err := h.c.createEnv(h.ctx, q, p, newEnv{name: "production", kind: apitypes.KindProduction})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	h.sharedDB("main", "")
}

// A backup or restore that misses some databases names them, and keeps what
// has the others.
func TestSharedDatabaseRestoredInPart(t *testing.T) {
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
		if len(unused()) != 0 {
			t.Error("the database being filled is offered as unused")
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
	if run := restore(); run.Status != apitypes.BackupFailed || len(unused()) != 0 || len(h.engine.swapped) != 0 {
		t.Errorf("a load that fails: %+v, unused %q, swapped %q", run, unused(), h.engine.swapped)
	}
	jobErr, h.engine.swapErr = nil, errors.New("too slow")
	if run := restore(); run.Status != apitypes.BackupFailed || len(unused()) != 0 {
		t.Errorf("a swap that fails: %+v, unused %q", run, unused())
	}
	h.engine.swapErr = nil
	if run := restore(); run.Status != apitypes.BackupSucceeded || run.Database != "docs" {
		t.Errorf("restore: %+v", run)
	}
	if loaded["DOCK_DATABASE"] != "docs" || loaded["DOCK_INTO"] != "docs_restoring" || loaded["DOCK_OWNER"] != "docs_restoring_owner" {
		t.Errorf("loaded: %q", loaded)
	}
	kept := unused()
	if len(kept) != 1 || !strings.HasPrefix(kept[0], "docs_2") || !slices.Equal(h.engine.swapped, []string{"docs<-docs_restoring " + kept[0]}) {
		t.Errorf("kept %q, swapped %q", kept, h.engine.swapped)
	}

	req.Database = "nobody"
	if _, err := h.c.RestoreBackup(h.ctx, testSystem, h.db, req); CodeOf(err) != apitypes.CodeNotFound {
		t.Errorf("restore a database that isn't there: %v", err)
	}
}

func TestSharedDatabaseBacksUpEveryDatabase(t *testing.T) {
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
	if script != restic.BackupAllScript() {
		t.Error("the backup dumps one database of the server")
	}
}
