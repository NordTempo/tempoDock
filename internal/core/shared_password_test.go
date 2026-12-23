package core

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

func (h *sharedHarness) renew(ref ServiceRef, now bool) apitypes.NewDatabasePassword {
	h.t.Helper()
	out, err := h.c.NewDatabasePassword(h.ctx, testSystem, "main", ref.Env(), "", apitypes.NewDatabasePasswordRequest{Now: now})
	if err != nil {
		h.t.Fatal(err)
	}
	return out
}

// runsAs checks that release number of ref runs with the login its
// project has now.
func (h *sharedHarness) runsAs(ref ServiceRef, number int64, login string) {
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
	if !strings.Contains(cfg.Env["DATABASE_URL"], "//"+login+":") {
		h.t.Errorf("release %d of %s runs with %s, want login %s", number, ref, cfg.Env["DATABASE_URL"], login)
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
	h := newSharedHarness(t)
	docs := h.app("docs")
	first := h.connect(apitypes.ConnectDatabaseRequest{Project: "docs"})
	h.waitStatus(docs, 2, apitypes.ReleaseActive)

	release := h.rt.HoldHealthChecks()
	if out := h.renew(docs, false); !slices.Equal(out.Deploying, []string{"web"}) || len(out.Left) != 0 {
		t.Errorf("new password: %+v", out)
	}
	if got := h.engine.logins(h.id); got != "docs: owner owner" {
		t.Errorf("logins during the deploy: %s", got)
	}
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
	h := newSharedHarness(t)
	docs := h.app("docs")
	h.connect(apitypes.ConnectDatabaseRequest{Project: "docs"})
	h.waitStatus(docs, 2, apitypes.ReleaseActive)
	if _, err := h.c.StopService(h.ctx, testSystem, docs); err != nil {
		t.Fatal(err)
	}
	if out := h.renew(docs, false); !slices.Equal(out.Left, []string{"web"}) || len(out.Deploying) != 0 {
		t.Errorf("new password: %+v", out)
	}
	login := h.connection().Login
	if h.renew(docs, false); h.connection().Login != login {
		t.Error("asking again made another password before the first was in use")
	}
	if got := h.engine.logins(h.id); got != "docs: owner owner" {
		t.Errorf("logins while it is stopped: %s", got)
	}
	h.renew(docs, true)
	if got := h.engine.logins(h.id); got != "docs: owner" {
		t.Errorf("logins after ending the old one now: %s", got)
	}
	if _, err := h.c.StartService(h.ctx, testSystem, docs); err != nil {
		t.Fatal(err)
	}
	h.waitStatus(docs, 3, apitypes.ReleaseActive)
	h.runsAs(docs, 3, login)
}

func TestNewDatabasePasswordThatFailsKeepsTheOld(t *testing.T) {
	h := newSharedHarness(t)
	docs := h.app("docs")
	first := h.connect(apitypes.ConnectDatabaseRequest{Project: "docs"})
	h.waitStatus(docs, 2, apitypes.ReleaseActive)
	h.engine.fail(errors.New("too slow"))
	if _, err := h.c.NewDatabasePassword(h.ctx, testSystem, "main", docs.Env(), "", apitypes.NewDatabasePasswordRequest{}); err == nil {
		t.Fatal("a new password the server doesn't know")
	}
	h.engine.fail(nil)
	if conn := h.connection(); conn.Login != first.Login || conn.OldPassword != nil {
		t.Errorf("the connection: %+v", conn)
	}
	h.runsAs(docs, 2, first.Login)
}

func TestDeleteSharedData(t *testing.T) {
	h := newSharedHarness(t)
	docs := h.app("docs")
	h.connect(apitypes.ConnectDatabaseRequest{Project: "docs"})
	h.waitStatus(docs, 2, apitypes.ReleaseActive)
	remove := func() error { return h.c.DeleteSharedData(h.ctx, testSystem, "main", "", "docs") }
	if err := remove(); CodeOf(err) != apitypes.CodeConflict {
		t.Errorf("delete a project's data: %v", err)
	}
	if _, err := h.c.DisconnectDatabase(h.ctx, testSystem, "main", docs.Env(), ""); err != nil {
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
