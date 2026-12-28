package core

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/store"
)

// TestGroupsDecide: a person's groups and grants decide what they may do
// (ADR 0080). The contractor of the plan: in a group with Deploy edit on
// shop's staging only, they restart there, can't touch or see production,
// and their effective access says so. Kinds narrow a grant; Approvers
// approve without being admins; the org keeps someone with Full access.
func TestGroupsDecide(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.enforce()
	web := h.service("web", apitypes.CreateServiceRequest{Image: "app:1"})
	h.deploy(web, "app:1")
	if _, err := h.c.CreateEnvironment(h.ctx, testSystem, web.Project, apitypes.CreateEnvironmentRequest{Name: "staging"}); err != nil {
		t.Fatal(err)
	}
	stagingWeb := h.service2("web", "staging")
	h.deploy(stagingWeb, "app:1")
	admin := h.user("ada@example.com", apitypes.ScopeAdmin)
	ola := h.user("ola@example.com", apitypes.ScopeRead)

	groups, err := h.c.ListGroups(h.ctx, admin)
	if err != nil || len(groups) != 4 {
		t.Fatalf("seeded groups = %+v, %v", groups, err)
	}

	// Ola leaves Viewers for a Contractors group on shop/staging.
	if _, err := h.c.RemoveGroupMember(h.ctx, admin, "Viewers", ola.Email); err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.CreateGroup(h.ctx, admin, apitypes.CreateGroupRequest{Name: "Contractors"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.GrantGroup(h.ctx, admin, "Contractors", apitypes.GrantRequest{Role: "deploy:edit", Project: web.Project, Environment: "staging"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.AddGroupMember(h.ctx, admin, "Contractors", ola.Email); err != nil {
		t.Fatal(err)
	}
	ola = h.in(userActor(h.userRow(ola.UserID)), "")
	if _, err := h.c.Restart(h.ctx, ola, stagingWeb); err != nil {
		t.Fatalf("contractor restarts staging: %v", err)
	}
	_, err = h.c.Restart(h.ctx, ola, web)
	if r := refusalOf(t, err); r.DecidedBy != apitypes.RefusedGrants || r.Need != "service.operate" {
		t.Fatalf("contractor restarts production: %+v", r)
	}
	if _, err := h.c.GetService(h.ctx, ola, web); CodeOf(err) != apitypes.CodeForbidden {
		t.Fatalf("contractor reads production: %v", err)
	}
	acc, err := h.c.EffectiveAccess(h.ctx, admin, ola.Email)
	if err != nil || len(acc.Environments) != 1 || acc.Environments[0].Environment != "staging" || acc.Groups[0] != "Contractors" {
		t.Fatalf("effective access = %+v, %v", acc, err)
	}

	// Kinds: Deploy edit on the org outside production only.
	if _, err := h.c.GrantMember(h.ctx, admin, ola.Email, apitypes.GrantRequest{Role: "deploy:edit", Kinds: []string{"other"}}); err != nil {
		t.Fatal(err)
	}
	ola = h.in(userActor(h.userRow(ola.UserID)), "")
	if _, err := h.c.Restart(h.ctx, ola, web); CodeOf(err) != apitypes.CodeForbidden {
		t.Fatalf("an Other-only grant restarts production: %v", err)
	}

	// Approvers approve without being admins.
	bo := h.user("bo@example.com", apitypes.ScopeRead)
	if _, err := h.c.AddGroupMember(h.ctx, admin, "Approvers", bo.Email); err != nil {
		t.Fatal(err)
	}
	bo = h.in(userActor(h.userRow(bo.UserID)), "")
	if !bo.approves(0, 0, 0) || bo.Scope != apitypes.ScopeRead {
		t.Fatalf("an approver: approves %v, summary %s", bo.approves(0, 0, 0), bo.Scope)
	}

	// Somebody keeps Full access.
	if _, err := h.c.RemoveGroupMember(h.ctx, admin, "Admins", admin.Email); CodeOf(err) != apitypes.CodeConflict {
		t.Fatalf("removing the last admin from Admins: %v", err)
	}
	if err := h.c.DeleteGroup(h.ctx, admin, "Admins"); CodeOf(err) != apitypes.CodeConflict {
		t.Fatalf("deleting Admins with the only admin in it: %v", err)
	}
}

// An org from before groups gets them at start, its members in them by
// their role.
func TestSeedAccessForOlderOrgs(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.enforce()
	o, err := h.store.CreateOrg(h.ctx, store.CreateOrgParams{Slug: "older", Name: "Older"})
	if err != nil {
		t.Fatal(err)
	}
	u, err := h.store.CreateUser(h.ctx, store.CreateUserParams{Email: "dev@older", Name: "dev", PasswordHash: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.AddOrgMember(h.ctx, store.AddOrgMemberParams{OrgID: o.ID, UserID: u.ID, Role: "deploy"}); err != nil {
		t.Fatal(err)
	}
	if a := h.in(userActor(u), "older"); a.hasGrants {
		t.Fatal("an org without groups decided by grants")
	}
	h.restart()
	a := h.in(userActor(u), "older")
	if !a.hasGrants || a.Scope != apitypes.ScopeDeploy {
		t.Fatalf("after seeding: grants %v, summary %s", a.hasGrants, a.Scope)
	}
	acc, err := h.c.EffectiveAccess(h.ctx, a, "")
	if err != nil || len(acc.Groups) != 1 || !strings.EqualFold(acc.Groups[0], "Developers") {
		t.Fatalf("effective access = %+v, %v", acc, err)
	}
}

// service2 creates a service in another environment of shop.
func (h *harness) service2(name, env string) ServiceRef {
	h.t.Helper()
	if _, err := h.c.CreateService(h.ctx, testSystem, EnvRef{"shop", env}, apitypes.CreateServiceRequest{Name: name, Image: "app:1"}); err != nil {
		h.t.Fatal(err)
	}
	return ServiceRef{"shop", env, name}
}

// userRow loads a user's row.
func (h *harness) userRow(id int64) store.User {
	h.t.Helper()
	u, err := h.store.GetUser(h.ctx, id)
	if err != nil {
		h.t.Fatal(err)
	}
	return u
}

// A site's reads follow the person's grants (ADR 0080): a Viewer watches
// it live, checks its tracking, reads its replays and its public
// dashboard, as read could before groups; someone whose Analytics grant
// leaves production out can't, there. These checks once named no
// permission, and people fell back to their role, wherever it held.
func TestSiteReadsFollowGrants(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.enforce()
	countingSite(h)
	admin := h.user("ada@example.com", apitypes.ScopeAdmin)
	viewer := h.user("vi@example.com", apitypes.ScopeRead)
	ola := h.user("ola@example.com", apitypes.ScopeRead)
	if _, err := h.c.RemoveGroupMember(h.ctx, admin, "Viewers", ola.Email); err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.CreateGroup(h.ctx, admin, apitypes.CreateGroupRequest{Name: "Testers"}); err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{"deploy:view", "analytics:view"} {
		if _, err := h.c.GrantGroup(h.ctx, admin, "Testers", apitypes.GrantRequest{Role: role, Kinds: []string{"other", "previews"}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.c.AddGroupMember(h.ctx, admin, "Testers", ola.Email); err != nil {
		t.Fatal(err)
	}
	ola = h.in(userActor(h.userRow(ola.UserID)), "")
	for _, action := range []string{"watching a site live", "checking a site's tracking", "reading a site's replays", "watching a site's replays", "reading a site's public dashboard"} {
		if _, err := h.c.loadSite(h.ctx, viewer, "shop", "shop.example.com", apitypes.ScopeRead, action); err != nil {
			t.Errorf("a viewer %s: %v", action, err)
		}
		if _, err := h.c.loadSite(h.ctx, ola, "shop", "shop.example.com", apitypes.ScopeRead, action); CodeOf(err) != apitypes.CodeForbidden {
			t.Errorf("analytics outside production, %s in production: %v", action, err)
		}
	}
}

// A check that names no permission refuses people, whatever their role:
// it can't say where they would hold it.
func TestUnmappedCheckRefusesPeople(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.enforce()
	admin := h.user("ada@example.com", apitypes.ScopeAdmin)
	const action = "doing something no permission names"
	defer forgetShadow(action)
	if admin.grantAllows(apitypes.ScopeRead, action, 0, 0, 0) || admin.holdsAnywhere(apitypes.ScopeRead, action) {
		t.Fatal("full access passed a check that names no permission")
	}
	r := refusalOf(t, admin.require(apitypes.ScopeRead, action))
	if !strings.Contains(r.Reason, "names no permission") {
		t.Fatalf("refusal = %+v", r)
	}
	if !slices.ContainsFunc(ShadowReport(), func(d apitypes.AccessDisagreement) bool { return strings.Contains(d.Check, action) }) {
		t.Fatal("the unmapped check isn't reported")
	}
}

// forgetShadow drops what a test recorded on purpose about action, so
// TestMain's gate only sees the rest.
func forgetShadow(action string) {
	shadowRecord.mu.Lock()
	defer shadowRecord.mu.Unlock()
	for k := range shadowRecord.counts {
		if strings.Contains(k, strconv.Quote(action)) {
			delete(shadowRecord.counts, k)
		}
	}
}

// enforce makes groups and grants decide people's checks (ADR 0080's
// enforce mode), for tests of what they decide; it lasts across restarts.
func (h *harness) enforce() {
	h.t.Helper()
	if _, err := h.c.SetAccessModel(h.ctx, System, apitypes.AccessModel{Mode: apitypes.AccessModelEnforce}); err != nil {
		h.t.Fatal(err)
	}
}

// In shadow mode (an install from before the model, as the test database is) a person's role decides and the model
// answers beside it from their real groups and grants: a deploy member
// moved to a group that only views still restarts, and the disagreement
// is counted for the operator. Switching to enforce lets the grants
// decide from the next request.
func TestAccessModelShadowsThenEnforces(t *testing.T) {
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{Image: "app:1"})
	h.deploy(web, "app:1")
	admin := h.user("ada@example.com", apitypes.ScopeAdmin)
	ola := h.user("ola@example.com", apitypes.ScopeDeploy)
	if ola.Me().AccessModel != apitypes.AccessModelShadow {
		t.Fatalf("Me = %+v", ola.Me())
	}
	if _, err := h.c.RemoveGroupMember(h.ctx, admin, "Developers", ola.Email); err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.AddGroupMember(h.ctx, admin, "Viewers", ola.Email); err != nil {
		t.Fatal(err)
	}
	defer forgetShadow("restarting")
	ola = h.in(userActor(h.userRow(ola.UserID)), "")
	if _, err := h.c.Restart(h.ctx, ola, web); err != nil {
		t.Fatalf("shadow: the deploy role didn't decide: %v", err)
	}
	if !slices.ContainsFunc(ShadowReport(), func(d apitypes.AccessDisagreement) bool {
		return strings.Contains(d.Check, `"restarting"`) && strings.Contains(d.Check, "today allows, the model refuses")
	}) {
		t.Fatalf("the disagreement isn't counted: %+v", ShadowReport())
	}

	if _, err := h.c.SetAccessModel(h.ctx, admin, apitypes.AccessModel{Mode: apitypes.AccessModelEnforce}); CodeOf(err) != apitypes.CodeForbidden {
		t.Fatalf("an org admin switched the platform's model: %v", err)
	}
	if _, err := h.c.SetAccessModel(h.ctx, System, apitypes.AccessModel{Mode: "both"}); CodeOf(err) != apitypes.CodeValidation {
		t.Fatalf("mode both: %v", err)
	}
	h.enforce()
	ola = h.in(userActor(h.userRow(ola.UserID)), "")
	if _, err := h.c.Restart(h.ctx, ola, web); CodeOf(err) != apitypes.CodeForbidden {
		t.Fatalf("enforce: Viewers restarted: %v", err)
	}
	if ola.Me().AccessModel != apitypes.AccessModelEnforce {
		t.Fatalf("Me = %+v", ola.Me())
	}
}

// grantGroup gives one of the test org's groups a role, as the system.
func (h *harness) grantGroup(group string, req apitypes.GrantRequest) {
	h.t.Helper()
	if _, err := h.c.GrantGroup(h.ctx, testSystem, group, req); err != nil {
		h.t.Fatal(err)
	}
}

// Someone who reads one project gets its newest errors and events, however
// many newer ones the rest of the org has.
func TestListsReachPastWhatAPersonCantSee(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.enforce()
	admin := h.user("ada@example.com", apitypes.ScopeAdmin)
	shop := h.scope(h.service("web", apitypes.CreateServiceRequest{}))
	if _, err := h.c.CreateProject(h.ctx, testSystem, apitypes.CreateProjectRequest{Name: "blog"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.CreateService(h.ctx, testSystem, EnvRef{"blog", "production"}, apitypes.CreateServiceRequest{Name: "api"}); err != nil {
		t.Fatal(err)
	}
	blog := h.scope(ServiceRef{"blog", "production", "api"})
	reader := grantedPerson(h, admin, "bo@example.com",
		apitypes.GrantRequest{Role: "deploy:view", Project: "blog"}, apitypes.GrantRequest{Role: "logs:view", Project: "blog"},
		apitypes.GrantRequest{Role: "activity:view", Project: "blog"})

	issue := func(ss svcScope, title string, seen time.Time) {
		t.Helper()
		if _, err := h.store.CreateErrorIssue(h.ctx, store.CreateErrorIssueParams{OrgID: 1, ProjectID: ss.project.ID, EnvironmentID: ss.env.ID, ServiceID: ss.svc.ID,
			Fingerprint: title, Title: title, FirstSeen: seen, LastSeen: seen}); err != nil {
			t.Fatal(err)
		}
	}
	t0 := now()
	issue(blog, "theirs", t0.Add(-time.Hour))
	h.c.audit(h.ctx, testSystem, "test.theirs", &blog.project, &blog.env, "blog", "theirs")
	for i := range 5 {
		issue(shop, fmt.Sprint("other ", i), t0)
	}
	h.exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 1200)
		INSERT INTO audit_events (org_id, project_id, environment_id, actor, actor_kind, action, target, summary, created_at)
		SELECT 1, ?, ?, 'ada', 'user', 'test.other', 'shop', 'other', ? FROM n`, shop.project.ID, shop.env.ID, t0)

	for _, state := range []string{"", "all"} {
		list, err := h.c.ListErrors(h.ctx, reader, ErrorFilter{State: state, Limit: 3})
		if err != nil {
			t.Fatal(err)
		}
		if len(list.Issues) != 1 || list.Issues[0].Title != "theirs" || list.Truncated {
			t.Errorf("state %q: %d issues, truncated %t; want theirs", state, len(list.Issues), list.Truncated)
		}
	}
	for _, action := range []string{"", "test."} {
		evs, err := h.c.ListAudit(h.ctx, reader, AuditFilter{Action: action, Limit: 1})
		if err != nil {
			t.Fatal(err)
		}
		if len(evs) != 1 || evs[0].Action != "test.theirs" {
			t.Errorf("action %q: events = %+v, want theirs", action, evs)
		}
	}

	// Also within one project, for someone who reads one environment of it.
	if _, err := h.c.CreateEnvironment(h.ctx, testSystem, "shop", apitypes.CreateEnvironmentRequest{Name: "staging"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.CreateService(h.ctx, testSystem, EnvRef{"shop", "staging"}, apitypes.CreateServiceRequest{Name: "web"}); err != nil {
		t.Fatal(err)
	}
	issue(h.scope(ServiceRef{"shop", "staging", "web"}), "staging's", t0.Add(-time.Hour))
	tester := grantedPerson(h, admin, "cy@example.com",
		apitypes.GrantRequest{Role: "deploy:view", Project: "shop", Environment: "staging"}, apitypes.GrantRequest{Role: "logs:view", Project: "shop", Environment: "staging"})
	list, err := h.c.ListErrors(h.ctx, tester, ErrorFilter{Project: "shop", Limit: 3})
	if err != nil || len(list.Issues) != 1 || list.Issues[0].Title != "staging's" || list.Truncated {
		t.Errorf("staging's reader: %+v, %v", list.Issues, err)
	}
}
