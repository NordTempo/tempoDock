package core

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

func alone(service string) apitypes.MoveServicesRequest {
	return apitypes.MoveServicesRequest{Project: "club", Environment: "production", Services: []apitypes.ServiceToMove{{Service: service}}}
}

// plan is what moving services out of shop's production would do.
func (h *harness) plan(req apitypes.MoveServicesRequest) apitypes.MoveServicesResult {
	h.t.Helper()
	_, _, plan, err := h.c.planServiceMove(h.ctx, testSystem, EnvRef{"shop", "production"}, req)
	if err != nil {
		h.t.Fatal(err)
	}
	return plan.out
}

// blocks are the reasons a move can't start yet.
func (h *harness) blocks(req apitypes.MoveServicesRequest) string {
	h.t.Helper()
	plan := h.plan(req)
	out := make([]string, len(plan.Blocks))
	for i, b := range plan.Blocks {
		out[i] = b.Service + ": " + b.Message
	}
	return strings.Join(out, "\n")
}

// The plan of a move says how each service moves and what changes for it,
// and leaves everything where it is.
func TestPlanServiceMove(t *testing.T) {
	t.Parallel()
	h, db, _, _, _ := moveShop(t)
	h.set(clubProduction, "", map[string]string{"CLUB_KEY": "k"}, true)
	before := h.revealed(db)
	plan := h.plan(allThree)
	how := map[string]apitypes.ServiceMoveHow{}
	for _, s := range plan.Services {
		how[s.Service+" as "+s.Name] = s.How
	}
	if want := map[string]apitypes.ServiceMoveHow{"db as tickets-db": apitypes.MovesStopped, "web as web": apitypes.MovesWaiting, "mailer as mailer": apitypes.MovesBeside}; !reflect.DeepEqual(how, want) {
		t.Errorf("how they move = %v, want %v", how, want)
	}
	if len(plan.Blocks) != 0 || len(plan.Breaks) != 0 || len(plan.ByHand) != 0 || !slices.Equal(plan.Copies, []string{"DB", "MODE", "REGION"}) || !slices.Equal(plan.Gains, []string{"CLUB_KEY"}) {
		t.Errorf("plan = %+v", plan)
	}
	if svcs, err := h.c.ListServices(h.ctx, testSystem, clubProduction); err != nil || len(svcs) != 0 {
		t.Errorf("the plan moved %v, %v", svcs, err)
	}
	if after := h.revealed(db); !reflect.DeepEqual(before, after) {
		t.Errorf("the plan changed the variables of db from %v to %v", before, after)
	}

	h.setVars(in(db.Env(), "mailer"), map[string]string{"DB_HOST": "db"})
	if plan := h.plan(allThree); !slices.Equal(plan.ByHand, []string{"mailer.DB_HOST"}) {
		t.Errorf("an old address typed in = %v", plan.ByHand)
	}
}

// What would lose what it uses is told, with the one to take along, and a
// move may only start once each such use is accepted.
func TestPlanServiceMoveBreaks(t *testing.T) {
	t.Parallel()
	h, db, _, _, _ := moveShop(t)
	h.service("cron", apitypes.CreateServiceRequest{StartCommand: "wait-for db:5432 -- run"})
	mayStart := func(service string, accepted ...apitypes.ServiceUse) error {
		t.Helper()
		_, _, plan, err := h.c.planServiceMove(h.ctx, testSystem, db.Env(), alone(service))
		if err != nil {
			t.Fatal(err)
		}
		return plan.mayStart(accepted)
	}
	err := mayStart("db")
	wantCode(t, "a database without what uses it", err, apitypes.CodeConflict)
	if !strings.Contains(err.Error(), "cron uses db (start_command)") {
		t.Errorf("a command that uses it: %v", err)
	}
	if breaks := h.plan(alone("web")).Breaks; len(breaks) == 0 || breaks[len(breaks)-1].Along != "db" {
		t.Errorf("web alone breaks %+v", breaks)
	}
	use := func(service string) apitypes.ServiceUse { return apitypes.ServiceUse{Service: service, Uses: "db"} }
	wantCode(t, "a use that wasn't accepted", mayStart("web", use("web")), apitypes.CodeConflict)
	if err := mayStart("web", use("web"), use("shared")); err != nil {
		t.Errorf("with every use accepted: %v", err)
	}
	h.set(db.Env(), "worker", map[string]string{"LATE": "${{mailer.DOCK_PRIVATE_DOMAIN}}"}, false)
	if breaks := h.plan(alone("mailer")).Breaks; !slices.ContainsFunc(breaks, func(b apitypes.ServiceMoveBreak) bool {
		return b.Service == "worker" && slices.Equal(b.Variables, []string{"LATE"})
	}) {
		t.Errorf("a reference that is only staged isn't among %+v", breaks)
	}
}

// A service that is still used by a name it had before is one that would
// break.
func TestPlanServiceMoveUsedByAnEarlierName(t *testing.T) {
	t.Parallel()
	h, first, _, _, worker := moveShop(t)
	first, _ = h.rename(first, "a")
	h.redeploy(first)
	second := h.templateDB("db", apitypes.TemplatePostgres)
	h.setVars(worker, map[string]string{"DB_HOST": "db"})
	h.rename(second, "b")
	if _, err := h.c.CreateService(h.ctx, testSystem, clubProduction, apitypes.CreateServiceRequest{Name: "db"}); err != nil {
		t.Fatal(err)
	}
	want := apitypes.ServiceMoveBreak{Service: "worker", Uses: "b", Variables: []string{"DB_HOST"}, Along: "b", Namesake: true}
	for _, going := range [][]apitypes.ServiceToMove{{{Service: "worker"}}, {{Service: "a"}, {Service: "web"}, {Service: "worker"}}, {{Service: "b"}}} {
		plan := h.plan(apitypes.MoveServicesRequest{Project: "club", Environment: "production", Services: going})
		want := want
		if going[0].Service == "b" {
			want.Along, want.Namesake = "worker", false
		}
		if !slices.ContainsFunc(plan.Breaks, func(b apitypes.ServiceMoveBreak) bool { return reflect.DeepEqual(b, want) }) {
			t.Errorf("moving %v breaks %+v, want %+v too", going, plan.Breaks, want)
		}
	}
}

// What is going on with a service, or needs it where it is, holds the move
// off, with the reason.
func TestPlanServiceMoveBlocks(t *testing.T) {
	t.Parallel()
	h, db, _, mailer, worker := moveShop(t)
	ss, err := h.c.loadService(h.ctx, 1, mailer)
	if err != nil {
		t.Fatal(err)
	}
	done, err := h.c.beginUpload(ss)
	if err != nil {
		t.Fatal(err)
	}
	if got := h.blocks(alone("mailer")); !strings.Contains(got, "is being uploaded") {
		t.Errorf("during an upload: %q", got)
	}
	done()

	release := h.rt.HoldHealthChecks()
	defer release()
	r, err := h.c.DeployImage(h.ctx, testSystem, mailer, apitypes.DeployImageRequest{Image: "mailer:2"})
	if err != nil {
		t.Fatal(err)
	}
	if got := h.blocks(alone("mailer")); !strings.Contains(got, "is deploying") {
		t.Errorf("during a deploy: %q", got)
	}
	release()
	h.wait(mailer, r.Number)

	h.setVars(worker, map[string]string{"MAILER": "${{mailer.DOCK_PRIVATE_DOMAIN}}"})
	h.wait(worker, 2)
	release = h.rt.HoldHealthChecks()
	defer release()
	h.set(db.Env(), "worker", map[string]string{"MAILER": "none"}, true)
	if got := h.blocks(alone("mailer")); !strings.Contains(got, "a deploy of worker runs") {
		t.Errorf("during a deploy that may put a reference back: %q", got)
	}
	release()
	h.wait(worker, 3)

	if _, err := h.c.UpdateDatabaseSettings(h.ctx, testSystem, db, apitypes.UpdateDatabaseSettingsRequest{DatabaseURLVariable: new("web.DATABASE_URL")}); err != nil {
		t.Fatal(err)
	}
	if got := h.blocks(alone("web")); !strings.Contains(got, "database_url_variable") {
		t.Errorf("web without the database that is opened with its variable: %q", got)
	}
	if _, err := h.c.CreateService(h.ctx, testSystem, clubProduction, apitypes.CreateServiceRequest{Name: "mailer"}); err != nil {
		t.Fatal(err)
	}
	if got := h.blocks(alone("mailer")); !strings.Contains(got, "another name") {
		t.Errorf("a name that is taken: %q", got)
	}
	h.set(db.Env(), "mailer", map[string]string{"STAGED": "1"}, false)
	if got := h.blocks(alone("mailer")); !strings.Contains(got, "staged changes") {
		t.Errorf("with staged changes: %q", got)
	}

	if _, err := h.c.CreateEnvironment(h.ctx, testSystem, "shop", apitypes.CreateEnvironmentRequest{Name: "staging"}); err != nil {
		t.Fatal(err)
	}
	same := alone("mailer")
	same.Project, same.Environment = "shop", "staging"
	_, _, _, err = h.c.planServiceMove(h.ctx, testSystem, db.Env(), same)
	wantCode(t, "a move within the project", err, apitypes.CodeValidation)
}

// Who takes services away is an admin there who may deploy where they go.
func TestWhoMayMoveServices(t *testing.T) {
	t.Parallel()
	h, db, _, _, _ := moveShop(t)
	shop, err := h.c.loadEnv(h.ctx, 1, db.Env())
	if err != nil {
		t.Fatal(err)
	}
	try := func(a Actor) error {
		_, _, _, err := h.c.planServiceMove(h.ctx, a, db.Env(), alone("mailer"))
		return err
	}
	wantCode(t, "a deployer", try(Actor{Kind: "token", OrgID: 1, Scope: apitypes.ScopeDeploy}), apitypes.CodeForbidden)
	wantCode(t, "an admin of only the project they leave", try(Actor{Kind: "token", OrgID: 1, ProjectID: shop.project.ID, Scope: apitypes.ScopeAdmin}), apitypes.CodeForbidden)
	if err := try(Actor{Kind: "token", OrgID: 1, Scope: apitypes.ScopeAdmin, ExpectedProjectID: shop.project.ID}); err != nil {
		t.Errorf("from a directory linked to the project they leave: %v", err)
	}
	if _, err := h.c.LockEnvironment(h.ctx, testSystem, clubProduction, apitypes.LockEnvironmentRequest{}); err != nil {
		t.Fatal(err)
	}
	wantCode(t, "into a locked environment", try(Actor{Kind: "token", TokenID: 1, OrgID: 1, Scope: apitypes.ScopeAdmin}), apitypes.CodeEnvironmentLocked)
}

// The values go along, so moving services doesn't show them to who may not
// read them where they are.
func TestMovingServicesShowsNobodyNewValues(t *testing.T) {
	t.Parallel()
	h, db, _, _, _ := moveShop(t)
	h.enforce()
	admin := h.user("ada@example.com", apitypes.ScopeAdmin)
	if _, err := h.c.CreateRole(h.ctx, admin, apitypes.RoleRequest{Name: "Mover", Permissions: []string{"env.manage"}}); err != nil {
		t.Fatal(err)
	}
	mover := grantedPerson(h, admin, "dev@example.com",
		apitypes.GrantRequest{Role: "deploy:view"}, apitypes.GrantRequest{Role: "Mover", Project: "shop"}, apitypes.GrantRequest{Role: "full", Project: "club"})
	if _, _, _, err := h.c.planServiceMove(h.ctx, mover, db.Env(), alone("mailer")); CodeOf(err) != apitypes.CodeForbidden || !strings.Contains(err.Error(), "secret values") {
		t.Errorf("someone who may read secret values only where they go: %v", err)
	}
	if _, _, _, err := h.c.planServiceMove(h.ctx, admin, db.Env(), alone("mailer")); err != nil {
		t.Errorf("someone who may read them in both: %v", err)
	}
}

// Access that ended doesn't count as access to where the services go.
func TestAMoveSaysWhoLosesSight(t *testing.T) {
	t.Parallel()
	h, _, _, _, _ := moveShop(t)
	h.enforce()
	admin := h.user("ada@example.com", apitypes.ScopeAdmin)
	grantedPerson(h, admin, "lee@example.com", apitypes.GrantRequest{Role: "deploy:view", Project: "shop"}, apitypes.GrantRequest{Role: "deploy:view", Project: "club"})
	for _, want := range [][]string{nil, {"lee@example.com"}} {
		if got := h.plan(alone("mailer")).LoseSight; !slices.Equal(got, want) {
			t.Errorf("who loses sight = %v, want %v", got, want)
		}
		h.exec("UPDATE grants SET expires_at = 1 WHERE project_id = ?", h.clubEnv().project.ID)
	}
}

// A move closes the previews that build what moves, and no other of the
// same repository.
func TestPreviewsLeft(t *testing.T) {
	t.Parallel()
	h, gh, _, appHook := previewHarness(t)
	gh.branches = []string{"next"}
	staging := EnvRef{"shop", "staging"}
	if _, err := h.c.GitConnect(h.ctx, testSystem, in(staging, "api"), apitypes.GitConnectRequest{Repo: "acme/shop", Branch: "next", Dir: "apps/api"}); err != nil {
		t.Fatal(err)
	}
	h.openPreview(appHook, 7)
	h.previewLive("pr-7")
	for service, want := range map[string]int{"api": 0, "web": 1} {
		ss, err := h.c.loadService(h.ctx, 1, in(staging, service))
		if err != nil {
			t.Fatal(err)
		}
		previews, err := previewsLeft(h.ctx, h.store.Queries, ss.envScope, []int64{ss.svc.ID})
		if err != nil || len(previews) != want {
			t.Errorf("moving %s closes %d previews, want %d: %v", service, len(previews), want, err)
		}
	}
}

// A shared database has to be connected where a service goes, to the same
// data and with the access it needs.
func TestPlanServiceMoveWithASharedDatabase(t *testing.T) {
	t.Parallel()
	h := newSharedHarness(t)
	web := h.app("shop")
	own := h.connect(apitypes.ConnectDatabaseRequest{Project: "shop", Service: "web", Variable: "MAIN_URL"})
	h.waitStatus(web, 2, apitypes.ReleaseActive)
	h.club()
	if got := h.blocks(alone("web")); !strings.Contains(got, "--data "+own.Data+" --write") {
		t.Fatalf("without a connection: %q", got)
	}
	for _, name := range []string{"site", "main"} {
		if _, err := h.c.CreateService(h.ctx, testSystem, clubProduction, apitypes.CreateServiceRequest{Name: name}); err != nil {
			t.Fatal(err)
		}
	}
	h.connect(apitypes.ConnectDatabaseRequest{Project: "club", Service: "site", Data: own.Data, Access: apitypes.DatabaseWrite})
	if got := h.blocks(alone("web")); got != "" {
		t.Errorf("connected: %q", got)
	}
	h.setVars(web, map[string]string{"MAIN_HOST": "main"})
	if got := h.blocks(alone("web")); !strings.Contains(got, "MAIN_HOST has the address of the shared database main typed in") {
		t.Errorf("a typed address that is something else there: %q", got)
	}
}
