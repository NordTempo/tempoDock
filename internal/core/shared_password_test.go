package core

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/node"
)

func (h *sharedHarness) renew(ref ServiceRef) apitypes.NewDatabasePassword {
	h.t.Helper()
	out, err := h.c.NewDatabasePassword(h.ctx, testSystem, "main", ref.Env(), "")
	if err != nil {
		h.t.Fatal(err)
	}
	return out
}

func (h *sharedHarness) endOld(ref ServiceRef) error {
	return h.c.EndDatabasePassword(h.ctx, testSystem, "main", ref.Env(), "")
}

// runsWith are the variables release number of ref runs with.
func (h *sharedHarness) runsWith(ref ServiceRef, number int64) map[string]string {
	h.t.Helper()
	ss, err := h.c.loadService(h.ctx, testSystem.OrgID, ref)
	if err != nil {
		h.t.Fatal(err)
	}
	rel, err := h.c.releaseByNumber(h.ctx, ss, number)
	if err != nil {
		h.t.Fatal(err)
	}
	cfg, err := h.c.openConfig(rel)
	if err != nil {
		h.t.Fatal(err)
	}
	return cfg.Env
}

// runsAs checks that release number of ref runs with login.
func (h *sharedHarness) runsAs(ref ServiceRef, number int64, login string) {
	h.t.Helper()
	if url := h.runsWith(ref, number)["DATABASE_URL"]; !strings.Contains(url, "//"+login+":") {
		h.t.Errorf("release %d of %s runs with %s, want login %s", number, ref, url, login)
	}
}

func (h *sharedHarness) connection() apitypes.DatabaseConnection {
	h.t.Helper()
	sd, err := h.c.SharedDatabase(h.ctx, testSystem, "main", "")
	if err != nil || len(sd.Connections) != 1 {
		h.t.Fatalf("%+v, %v", sd, err)
	}
	return sd.Connections[0]
}

func TestNewDatabasePasswordReplacesTheOldOnceDeployed(t *testing.T) {
	t.Parallel()
	h := newSharedHarness(t)
	docs := h.app("docs")
	first := h.connect(apitypes.ConnectDatabaseRequest{Project: "docs"})
	h.waitStatus(docs, 2, apitypes.ReleaseActive)

	release := h.rt.HoldHealthChecks()
	if out := h.renew(docs); !slices.Equal(out.Deploying, []string{"web"}) || len(out.Left) != 0 {
		t.Errorf("new password: %+v", out)
	}
	if got := h.engine.logins(h.id); got != "docs: owner owner" {
		t.Errorf("logins during the deploy: %s", got)
	}
	if err := h.c.shared.Sync(h.ctx, h.id); err != nil {
		t.Fatal(err)
	}
	h.engine.mu.Lock()
	for _, l := range h.engine.plan[h.id][0].Logins {
		if l.Password == "" {
			t.Errorf("a server that lost login %s gets it back without its password", l.User)
		}
	}
	h.engine.mu.Unlock()
	conn := h.connection()
	if conn.Login == first.Login || !conn.PasswordSetAt.After(first.CreatedAt) || !slices.Equal(conn.OldPassword, []string{"web"}) {
		t.Errorf("the connection during the deploy: %+v", conn)
	}
	release()
	h.waitStatus(docs, 3, apitypes.ReleaseActive)
	h.runsAs(docs, 3, conn.Login)
	eventually(t, "the old login to end", func() bool { return h.engine.logins(h.id) == "docs: owner" })
	if left := h.connection().OldPassword; left != nil {
		t.Errorf("still on the old password: %q", left)
	}

	// A release from before it comes back with the password there is now.
	if _, err := h.c.Rollback(h.ctx, testSystem, docs, 2); err != nil {
		t.Fatal(err)
	}
	h.waitStatus(docs, 4, apitypes.ReleaseActive)
	h.runsAs(docs, 4, conn.Login)
}

func TestNewDatabasePasswordWaitsForAStoppedService(t *testing.T) {
	t.Parallel()
	h := newSharedHarness(t)
	docs := h.app("docs")
	h.connect(apitypes.ConnectDatabaseRequest{Project: "docs"})
	h.waitStatus(docs, 2, apitypes.ReleaseActive)
	if _, err := h.c.StopService(h.ctx, testSystem, docs); err != nil {
		t.Fatal(err)
	}
	if out := h.renew(docs); !slices.Equal(out.Left, []string{"web"}) || len(out.Deploying) != 0 {
		t.Errorf("new password: %+v", out)
	}
	login := h.connection().Login
	if h.renew(docs); h.connection().Login != login {
		t.Error("asking again made another password before the first was in use")
	}
	if got := h.engine.logins(h.id); got != "docs: owner owner" {
		t.Errorf("logins while it is stopped: %s", got)
	}
	if err := h.endOld(docs); err != nil {
		t.Fatal(err)
	}
	if got := h.engine.logins(h.id); got != "docs: owner" {
		t.Errorf("logins after ending the old one now: %s", got)
	}
	if err := h.endOld(docs); CodeOf(err) != apitypes.CodeConflict || h.connection().Login != login {
		t.Errorf("end an old password there isn't: %v", err)
	}
	if _, err := h.c.StartService(h.ctx, testSystem, docs); err != nil {
		t.Fatal(err)
	}
	h.waitStatus(docs, 3, apitypes.ReleaseActive)
	h.runsAs(docs, 3, login)
}

func TestNewDatabasePasswordThatFailsKeepsTheOld(t *testing.T) {
	t.Parallel()
	h := newSharedHarness(t)
	docs := h.app("docs")
	first := h.connect(apitypes.ConnectDatabaseRequest{Project: "docs"})
	h.waitStatus(docs, 2, apitypes.ReleaseActive)
	h.engine.fail(errors.New("too slow"))
	if _, err := h.c.NewDatabasePassword(h.ctx, testSystem, "main", docs.Env(), ""); err == nil {
		t.Fatal("a new password the server doesn't know")
	}
	h.engine.fail(nil)
	if conn := h.connection(); conn.Login != first.Login || conn.OldPassword != nil {
		t.Errorf("the connection: %+v", conn)
	}
	h.runsAs(docs, 2, first.Login)
}

func TestDeleteSharedData(t *testing.T) {
	t.Parallel()
	h := newSharedHarness(t)
	docs := h.app("docs")
	h.connect(apitypes.ConnectDatabaseRequest{Project: "docs"})
	h.waitStatus(docs, 2, apitypes.ReleaseActive)
	remove := func() error { return h.c.DeleteSharedData(h.ctx, testSystem, "main", "", "docs") }
	if err := remove(); CodeOf(err) != apitypes.CodeConflict {
		t.Errorf("delete a project's data: %v", err)
	}
	if _, err := h.c.DisconnectDatabase(h.ctx, testSystem, "main", docs.Env(), "", ""); err != nil {
		t.Fatal(err)
	}
	h.engine.fail(errors.New("too slow"))
	if err := remove(); err == nil {
		t.Error("deleted what the server kept")
	}
	h.engine.fail(nil)
	if sd, err := h.c.SharedDatabase(h.ctx, testSystem, "main", ""); err != nil || !slices.Equal(sd.Unused, []string{"docs"}) {
		t.Errorf("after a delete that failed: %+v, %v", sd, err)
	}
	if err := remove(); err != nil || !slices.Equal(h.engine.dropped, []string{"docs"}) {
		t.Errorf("delete: %v, dropped %q", err, h.engine.dropped)
	}
	if err := remove(); CodeOf(err) != apitypes.CodeNotFound {
		t.Errorf("delete again: %v", err)
	}
}

// The old password works for as long as something runs with it: a command,
// or the release before the live one until it has stopped.
func TestOldDatabasePasswordOutlivesWhatRunsWithIt(t *testing.T) {
	t.Parallel()
	h := newSharedHarness(t)
	docs := h.app("docs")
	h.connect(apitypes.ConnectDatabaseRequest{Project: "docs"})
	h.waitStatus(docs, 2, apitypes.ReleaseActive)
	running, end := make(chan struct{}), make(chan struct{})
	h.rt.OnJob(func(node.JobSpec) (node.JobResult, error) {
		close(running)
		<-end
		return node.JobResult{}, nil
	})
	ran := make(chan error, 1)
	go func() {
		_, err := h.c.RunCommand(h.ctx, testSystem, docs, apitypes.RunCommandRequest{Command: "bin/export"})
		ran <- err
	}()
	<-running
	stopped := h.rt.HoldStops()
	h.renew(docs)
	h.waitStatus(docs, 3, apitypes.ReleaseActive)
	h.c.endOldPasswords(h.ctx)
	if got := h.connection().OldPassword; !slices.Equal(got, []string{"web"}) {
		t.Errorf("on the old password while a command and a container run with it: %q", got)
	}
	close(end)
	if err := <-ran; err != nil {
		t.Fatal(err)
	}
	if got := h.engine.logins(h.id); got != "docs: owner owner" {
		t.Errorf("logins while the old container stops: %s", got)
	}
	h.deploy(docs, "app:2")
	h.waitStatus(docs, 4, apitypes.ReleaseActive)
	h.c.endOldPasswords(h.ctx)
	if got := h.engine.logins(h.id); got != "docs: owner owner" {
		t.Errorf("logins while the old container stops, after another deploy: %s", got)
	}
	stopped()
	eventually(t, "the old login to end", func() bool { return h.engine.logins(h.id) == "docs: owner" })
	eventually(t, "the audit log to say so", func() bool {
		evs, err := h.c.ListAudit(h.ctx, testSystem, AuditFilter{Action: "database.end_password"})
		return err == nil && len(evs) == 1
	})
}

// A deploy with the new password that is canceled leaves the service on
// the old one, and asking again finishes the change.
func TestNewDatabasePasswordAfterACanceledDeploy(t *testing.T) {
	t.Parallel()
	h := newSharedHarness(t)
	docs := h.app("docs")
	h.connect(apitypes.ConnectDatabaseRequest{Project: "docs"})
	h.waitStatus(docs, 2, apitypes.ReleaseActive)
	release := h.rt.HoldHealthChecks()
	defer release()
	h.renew(docs)
	h.waitStatus(docs, 3, apitypes.ReleaseHealthChecking)
	if out := h.renew(docs); out.Made || !slices.Equal(out.Deploying, []string{"web"}) || len(out.Left) != 0 {
		t.Errorf("asked again during the deploy: %+v", out)
	}
	if _, err := h.c.CancelRelease(h.ctx, testSystem, docs, 3); err != nil {
		t.Fatal(err)
	}
	if got := h.connection().OldPassword; !slices.Equal(got, []string{"web"}) {
		t.Errorf("on the old password after the cancel: %q", got)
	}
	if out := h.renew(docs); out.Made || !slices.Equal(out.Deploying, []string{"web"}) {
		t.Errorf("asked again: %+v", out)
	}
	h.waitStatus(docs, 4, apitypes.ReleaseHealthChecking)
	if _, err := h.c.CancelRelease(h.ctx, testSystem, docs, 4); err != nil {
		t.Fatal(err)
	}
	// Ending the old one now cuts it off, and the next new one is for it too.
	if err := h.endOld(docs); err != nil {
		t.Fatal(err)
	}
	release()
	if out := h.renew(docs); !out.Made || !slices.Equal(out.Deploying, []string{"web"}) {
		t.Errorf("asked after ending the old one: %+v", out)
	}
	h.waitStatus(docs, 5, apitypes.ReleaseActive)
	h.runsAs(docs, 5, h.connection().Login)
	eventually(t, "the old login to end", func() bool { return h.engine.logins(h.id) == "docs: owner" })
}

// A rollback changes the logins that were replaced, wherever the release
// has them, and nothing that only looks like one.
func TestRollbackChangesOnlyReplacedLogins(t *testing.T) {
	t.Parallel()
	h := newSharedHarness(t)
	docs := h.app("docs")
	h.set(docs.Env(), "web", map[string]string{"BUCKET": "docs_backup"}, true)
	h.waitStatus(docs, 2, apitypes.ReleaseActive)
	h.connect(apitypes.ConnectDatabaseRequest{Project: "docs"})
	h.waitStatus(docs, 3, apitypes.ReleaseActive)
	if _, err := h.c.SetVariables(h.ctx, testSystem, docs.Env(), apitypes.SetVariablesRequest{
		Service: "web", Set: map[string]string{"DB": "${{main.DATABASE_URL}}"}, Unset: []string{"DATABASE_URL"}, Apply: true,
	}); err != nil {
		t.Fatal(err)
	}
	h.waitStatus(docs, 4, apitypes.ReleaseActive)
	for number := int64(5); number < 7; number++ {
		h.renew(docs)
		h.waitStatus(docs, number, apitypes.ReleaseActive)
		eventually(t, "the old login to end", func() bool { return h.engine.logins(h.id) == "docs: owner" })
	}
	if _, err := h.c.Rollback(h.ctx, testSystem, docs, 3); err != nil {
		t.Fatal(err)
	}
	h.waitStatus(docs, 7, apitypes.ReleaseActive)
	h.runsAs(docs, 7, h.connection().Login)
	if got := h.runsWith(docs, 7)["BUCKET"]; got != "docs_backup" {
		t.Errorf("a variable that looks like a login became %q", got)
	}
}

// Archiving a stopped service with the environment's staged changes ends
// the old password that only it had.
func TestOldDatabasePasswordEndsWithItsLastService(t *testing.T) {
	t.Parallel()
	h := newSharedHarness(t)
	docs := h.app("docs")
	h.connect(apitypes.ConnectDatabaseRequest{Project: "docs"})
	h.waitStatus(docs, 2, apitypes.ReleaseActive)
	if _, err := h.c.StopService(h.ctx, testSystem, docs); err != nil {
		t.Fatal(err)
	}
	h.renew(docs)
	file := "version = 1\nproject = \"docs\"\n[[environments]]\nname = \"production\"\n"
	if _, err := h.c.ApplyProject(h.ctx, testSystem, "docs", apitypes.ApplyRequest{File: file, Prune: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.ApplyChanges(h.ctx, testSystem, docs.Env()); err != nil {
		t.Fatal(err)
	}
	if got := h.engine.logins(h.id); got != "docs: owner" {
		t.Errorf("logins once nothing has the old password: %s", got)
	}
}
