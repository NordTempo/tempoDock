package core

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/store"
)

// A rename keeps the environment's runtime, kind, tokens, history and open
// alerts, and frees the old name.
func TestRenameEnvironmentPreservesIdentityAndHistory(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.define("live")
	web := h.service("web", apitypes.CreateServiceRequest{Image: "app:1"})
	h.deploy(web, "app:1")
	h.rt.FailPull(errors.New("missing image"))
	h.deploy(web, "app:bad")
	alert := h.openAlert("deploy:service:1", true)
	h.rt.FailPull(nil)
	ref := web.Env()
	before, err := h.c.GetEnvironment(h.ctx, testSystem, ref)
	if err != nil {
		t.Fatal(err)
	}
	token, err := h.c.CreateToken(h.ctx, testSystem, apitypes.CreateTokenRequest{Name: "scoped", Scope: apitypes.ScopeDeploy, Project: "shop", Environment: "production"})
	if err != nil {
		t.Fatal(err)
	}
	<-h.c.stats.firstTick // its retention pass prunes log history on the runtime
	ops := h.rt.Ops()
	oldAudit, _ := h.c.ListAudit(h.ctx, testSystem, AuditFilter{Project: "shop", Environment: "production", Service: "web"})

	got, err := h.c.RenameEnvironment(h.ctx, testSystem, ref, apitypes.RenameEnvironmentRequest{ID: before.ID, Name: "live"})
	if err != nil || got.ID != before.ID || got.Name != "live" || got.Kind != before.Kind {
		t.Fatalf("rename = %+v, %v", got, err)
	}
	if !reflect.DeepEqual(ops, h.rt.Ops()) {
		t.Fatalf("rename touched the runtime: %v -> %v", ops, h.rt.Ops())
	}
	if _, err := h.c.GetEnvironment(h.ctx, testSystem, ref); CodeOf(err) != apitypes.CodeNotFound {
		t.Fatalf("old name: %v", err)
	}
	actor, err := h.c.AuthenticateToken(h.ctx, token.Secret, "")
	if err != nil || actor.EnvironmentID != before.ID || actor.EnvironmentName != "live" {
		t.Fatalf("token = %+v, %v", actor, err)
	}
	audit, err := h.c.ListAudit(h.ctx, actor, AuditFilter{Project: "shop", Environment: "live", Service: "web"})
	if err != nil || len(audit) != len(oldAudit) || len(audit) == 0 {
		t.Fatalf("service history = %d -> %d, %v", len(oldAudit), len(audit), err)
	}
	if audit[0].Target != "shop/production/web" {
		t.Fatalf("historical target was rewritten: %q", audit[0].Target)
	}
	after := h.openAlert("deploy:service:1", true)
	if after.ID != alert.ID || after.Environment != "live" || !strings.Contains(after.Title, "shop/live/web") || strings.Contains(after.Command, "production") {
		t.Fatalf("alert after rename: %+v", after)
	}
	renames, _ := h.c.ListAudit(h.ctx, testSystem, AuditFilter{Project: "shop", Action: "environment.rename"})
	if len(renames) != 1 || !strings.Contains(renames[0].Summary, "production to live") {
		t.Fatalf("rename audit: %+v", renames)
	}

	if _, err := h.c.CreateEnvironment(h.ctx, testSystem, "shop", apitypes.CreateEnvironmentRequest{Name: "production"}); err != nil {
		t.Fatalf("the old name isn't free: %v", err)
	}
	web.Environment = "live"
	if r := h.deploy(web, "app:2"); r.Status != apitypes.ReleaseActive {
		t.Fatalf("deploy after rename: %+v", r)
	}
	h.openAlert("deploy:service:1", false)
}

// A rename validates the name like creation does, takes an admin of the
// whole project, and is refused for a preview, in a locked environment for a
// token, and while a service deploys.
func TestRenameEnvironmentRefusals(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	ref := web.Env()
	p, _ := h.c.GetProject(h.ctx, testSystem, "shop")
	e, _ := h.c.GetEnvironment(h.ctx, testSystem, ref)
	if _, err := h.c.CreateEnvironment(h.ctx, testSystem, "shop", apitypes.CreateEnvironmentRequest{Name: "staging"}); err != nil {
		t.Fatal(err)
	}
	rename := func(a Actor, ref EnvRef, req apitypes.RenameEnvironmentRequest) apitypes.ErrorCode {
		_, err := h.c.RenameEnvironment(h.ctx, a, ref, req)
		return CodeOf(err)
	}
	for _, name := range []string{"", "Upper", "-bad", "settings"} {
		if code := rename(testSystem, ref, apitypes.RenameEnvironmentRequest{Name: name}); code != apitypes.CodeValidation {
			t.Errorf("name %q: %s", name, code)
		}
	}
	live := apitypes.RenameEnvironmentRequest{Name: "live"}
	for _, a := range []Actor{
		{Kind: "token", OrgID: 1, Scope: apitypes.ScopeDeploy},
		{Kind: "token", OrgID: 1, Scope: apitypes.ScopeAdmin, ProjectID: p.ID, EnvironmentID: e.ID},
	} {
		if code := rename(a, ref, live); code != apitypes.CodeForbidden {
			t.Errorf("actor %+v: %s", a, code)
		}
	}
	if code := rename(testSystem, ref, apitypes.RenameEnvironmentRequest{Name: "staging"}); code != apitypes.CodeConflict {
		t.Errorf("taken name: %s", code)
	}
	if code := rename(testSystem, ref, apitypes.RenameEnvironmentRequest{Name: "live", ID: e.ID + 99}); code != apitypes.CodeConflict {
		t.Errorf("wrong identity: %s", code)
	}

	release := h.rt.HoldHealthChecks()
	defer release()
	r, err := h.c.DeployImage(h.ctx, testSystem, web, apitypes.DeployImageRequest{Image: "app:1"})
	if err != nil {
		t.Fatal(err)
	}
	h.waitStatus(web, r.Number, apitypes.ReleaseHealthChecking)
	if code := rename(testSystem, ref, live); code != apitypes.CodeConflict {
		t.Errorf("while deploying: %s", code)
	}
	release()
	h.wait(web, r.Number)

	if _, err := h.c.LockEnvironment(h.ctx, testSystem, ref, apitypes.LockEnvironmentRequest{}); err != nil {
		t.Fatal(err)
	}
	if code := rename(Actor{Kind: "token", OrgID: 1, Scope: apitypes.ScopeAdmin}, ref, live); code != apitypes.CodeEnvironmentLocked {
		t.Errorf("locked, by a token: %s", code)
	}
}

// A preview is named after its pull request, which finds it by that name.
func TestRenameEnvironmentRefusesPreview(t *testing.T) {
	t.Parallel()
	h, _, _, appHook := previewHarness(t)
	h.openPreview(appHook, 7)
	h.previewLive("pr-7")
	_, err := h.c.RenameEnvironment(h.ctx, testSystem, EnvRef{"shop", "pr-7"}, apitypes.RenameEnvironmentRequest{Name: "live"})
	wantCode(t, "a preview", err, apitypes.CodeValidation)
}

// A waiting request names the environment as it was, so a rename ends it:
// approving it later must not reach an environment that took the old name.
func TestRenameEnvironmentEndsWaitingRequests(t *testing.T) {
	t.Parallel()
	h := newRequestHarness(t)
	h.define("live")
	r := h.ask("1", "")
	if _, err := h.c.RenameEnvironment(h.ctx, h.admin, EnvRef{"shop", "production"}, apitypes.RenameEnvironmentRequest{Name: "live"}); err != nil {
		t.Fatal(err)
	}
	got, err := h.c.GetRequest(h.ctx, h.admin, r.Request)
	if err != nil || got.Status != apitypes.RequestExpired || got.Comment != renamedComment {
		t.Fatalf("request after rename: %+v, %v", got, err)
	}
	h.openAlert(requestAlertKey(r.Request), false)
	_, err = h.c.DecideRequest(h.ctx, h.admin, r.Request, true, apitypes.DecideAccessRequest{})
	wantCode(t, "approving it", err, apitypes.CodeConflict)
}

// Work that loaded the environment before a rename (a backup, the stats
// collector) reports under its new name, so an environment that takes the
// old one never gets its alerts or events.
func TestRenameEnvironmentWithWorkRunning(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.define("live")
	web := h.service("web", apitypes.CreateServiceRequest{})
	ss, err := h.c.serviceFor(h.ctx, testSystem, web, apitypes.ScopeRead, "testing")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.RenameEnvironment(h.ctx, testSystem, web.Env(), apitypes.RenameEnvironmentRequest{Name: "live"}); err != nil {
		t.Fatal(err)
	}
	sub := h.c.bus.subscribe(func(e busEvent) bool { return e.ev.Type == apitypes.EventUsage && e.envID == ss.env.ID })
	defer sub.close()
	h.c.bus.publish(busEvent{orgID: 1, projectID: ss.project.ID, envID: ss.env.ID, ev: apitypes.Event{Type: apitypes.EventUsage, Project: "shop", Environment: "production"}})
	if ev := <-sub.ch; ev.Environment != "live" {
		t.Errorf("event names %q, want live", ev.Environment)
	}
	signal := deployFailed("shop", "production", "web", 1, "failure", "", ss.svc.ID, true)
	signal.ProjectID = ss.project.ID
	h.c.alerting.Raise(h.ctx, signal, now())
	if a := h.openAlert(signal.Key, true); a.Environment != "live" || !strings.Contains(a.Title, "shop/live/web") {
		t.Errorf("alert = %+v, want it in live", a)
	}
}

// A rename waits for a delete in the project, and a delete or move that
// loaded the environment under its old name stops before it changes anything.
func TestRenameEnvironmentAndDelete(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.define("live")
	web := h.service("web", apitypes.CreateServiceRequest{})
	es, err := h.c.envFor(h.ctx, testSystem, web.Env(), apitypes.ScopeRead, "testing")
	if err != nil {
		t.Fatal(err)
	}
	live := apitypes.RenameEnvironmentRequest{Name: "live"}
	h.c.envDeletes.Store(es.project.ID, true)
	if _, err := h.c.RenameEnvironment(h.ctx, testSystem, web.Env(), live); err == nil {
		t.Fatal("renamed while an environment of the project is being deleted")
	}
	h.c.envDeletes.Delete(es.project.ID)
	if _, err := h.c.RenameEnvironment(h.ctx, testSystem, web.Env(), live); err != nil {
		t.Fatal(err)
	}
	err = h.store.Tx(h.ctx, func(q *store.Queries) error { return unchangedSince(h.ctx, q, es, nil) })
	wantCode(t, "a move by the old name", err, apitypes.CodeConflict)
	wantCode(t, "a delete by the old name", h.c.holdEnvDelete(h.ctx, es), apitypes.CodeConflict)
	if _, held := h.c.envDeletes.Load(es.project.ID); held {
		t.Fatal("the refused delete still holds the project")
	}
}
