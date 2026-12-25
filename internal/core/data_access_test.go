package core

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/perms"
)

// fresh is the actor with its grants read again, as its next request
// would: an Actor carries what it held when it authenticated.
func (h *harness) fresh(a Actor) Actor {
	h.t.Helper()
	a.grants, a.hasGrants, a.watchGrants, a.agent = nil, false, false, nil
	var err error
	if a.Kind == "token" {
		t, terr := h.c.store.GetToken(h.ctx, a.TokenID)
		if terr != nil {
			h.t.Fatal(terr)
		}
		reach := uint8(perms.AllKinds)
		if t.EnvironmentID != nil {
			e, eerr := h.c.store.GetEnvironment(h.ctx, *t.EnvironmentID)
			if eerr != nil {
				h.t.Fatal(eerr)
			}
			reach = perms.EnvKind(e)
		}
		a, err = h.c.loadTokenAccess(h.ctx, a, t, reach)
	} else {
		a, err = h.c.loadAccess(h.ctx, a)
	}
	if err != nil {
		h.t.Fatal(err)
	}
	return a
}

// dataAt is the actor's data permission in project/env, as its next
// request would have it.
func (h *harness) dataAt(a Actor, project, env string) apitypes.DataPermission {
	h.t.Helper()
	es, err := h.c.loadEnv(h.ctx, 1, EnvRef{project, env})
	if err != nil {
		h.t.Fatal(err)
	}
	perm, err := h.c.dataPermission(h.ctx, h.fresh(a), es)
	if err != nil {
		h.t.Fatal(err)
	}
	return perm
}

// accessAt is a permission as "level/sensitive", "read/masked".
func accessAt(p apitypes.DataPermission) string {
	return string(p.Level) + "/" + string(p.Sensitive)
}

// Data access is what the Data panel roles of someone's groups and grants
// give in the environment: Developers read outside production from the
// start, Viewers nothing, Full access everything; a grant on a project or
// an environment gives more there; Sensitive columns shows them; Approver
// approves; Data panel full manages. The status names the grants.
func TestDataAccessFromGrants(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.service("web", apitypes.CreateServiceRequest{Image: "app:1"})
	if _, err := h.c.CreateEnvironment(h.ctx, testSystem, "shop", apitypes.CreateEnvironmentRequest{Name: "staging"}); err != nil {
		t.Fatal(err)
	}
	admin := h.user("admin@x", apitypes.ScopeAdmin)
	dev := h.user("dev@x", apitypes.ScopeDeploy)
	viewer := h.user("viewer@x", apitypes.ScopeRead)

	for _, c := range []struct {
		name string
		a    Actor
		env  string
		want string
	}{
		{"a developer outside production", dev, "staging", "read/masked"},
		{"a developer in production", dev, "production", "none/masked"},
		{"a viewer", viewer, "staging", "none/masked"},
		{"an admin in production", admin, "production", "write/visible"},
	} {
		if got := accessAt(h.dataAt(c.a, "shop", c.env)); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
	if p := h.dataAt(admin, "shop", "production"); !p.Approve || !p.Manage {
		t.Errorf("an admin doesn't approve or manage: %+v", p)
	}
	if p := h.dataAt(dev, "shop", "staging"); p.Why[0].Source != apitypes.PermissionGrants || !strings.Contains(p.Why[0].Detail, "your groups and grants give read, sensitive columns masked in shop/staging") {
		t.Errorf("the explanation: %+v", p.Why)
	}

	// More where it is granted: Viewers read the shop's staging, and see
	// its sensitive columns.
	h.grantGroup("Viewers", apitypes.GrantRequest{Role: "data:read", Project: "shop", Environment: "staging"})
	h.grantGroup("Viewers", apitypes.GrantRequest{Role: "sensitive", Project: "shop"})
	if got := accessAt(h.dataAt(viewer, "shop", "staging")); got != "read/visible" {
		t.Errorf("a viewer with grants on staging: %s", got)
	}
	if p := h.dataAt(viewer, "shop", "production"); p.Level != apitypes.LevelNone {
		t.Errorf("a viewer's grant on staging reached production: %+v", p)
	}
	// Approvers approve, and only Data panel full manages.
	if _, err := h.c.AddGroupMember(h.ctx, testSystem, "Approvers", "viewer@x"); err != nil {
		t.Fatal(err)
	}
	if p := h.dataAt(viewer, "shop", "staging"); !p.Approve || p.Manage {
		t.Errorf("an approver who reads: %+v", p)
	}
	h.grantGroup("Developers", apitypes.GrantRequest{Role: "data:full", Kinds: []string{"other"}})
	if p := h.dataAt(dev, "shop", "staging"); p.Level != apitypes.LevelWrite || !p.Manage {
		t.Errorf("a developer with Data panel full: %+v", p)
	}

	es, _ := h.c.loadEnv(h.ctx, 1, EnvRef{"shop", "staging"})
	from, err := h.c.dataSources(h.ctx, viewer, es)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"Approvers: approver on the org", "Viewers: data:read on shop/staging", "Viewers: sensitive on shop"}
	if !slices.Equal(from, want) {
		t.Errorf("sources = %q, want %q", from, want)
	}

	// Settings › Data access lists every grant that gives data access,
	// groups first: not Viewers' deploy:view, which gives none.
	grants, err := h.c.DataGrants(h.ctx, testSystem)
	if err != nil {
		t.Fatal(err)
	}
	var rows []string
	for _, g := range grants {
		rows = append(rows, fmt.Sprintf("%s %s %s %s sensitive=%v approve=%v", g.HolderKind, g.Holder, g.Grant.Role, g.Level, g.Sensitive, g.Approve))
	}
	for _, want := range []string{
		"group Admins full write sensitive=true approve=true",
		"group Developers data:read read sensitive=false approve=false",
		"group Viewers sensitive none sensitive=true approve=false",
		"group Approvers approver none sensitive=false approve=true",
	} {
		if !slices.Contains(rows, want) {
			t.Errorf("data grants lack %q: %q", want, rows)
		}
	}
	if slices.ContainsFunc(rows, func(r string) bool { return strings.Contains(r, "deploy:") }) {
		t.Errorf("a grant without data access is listed: %q", rows)
	}
	if _, err := h.c.DataGrants(h.ctx, dev); CodeOf(err) != apitypes.CodeForbidden {
		t.Errorf("a developer listed the data grants: %v", err)
	}
	limited := h.token(testSystem, apitypes.CreateTokenRequest{Name: "shop-admin", Scope: apitypes.ScopeAdmin, Project: "shop"})
	if _, err := h.c.DataGrants(h.ctx, limited); CodeOf(err) != apitypes.CodeForbidden {
		t.Errorf("a token limited to one project listed the org's data grants: %v", err)
	}
}

// An org agent holds what its grants give, no more than its creator holds
// there now, and only proposes on production.
func TestOrgAgentDataAccess(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.service("web", apitypes.CreateServiceRequest{Image: "app:1"})
	if _, err := h.c.CreateEnvironment(h.ctx, testSystem, "shop", apitypes.CreateEnvironmentRequest{Name: "staging"}); err != nil {
		t.Fatal(err)
	}
	admin := h.user("admin@x", apitypes.ScopeAdmin)
	dev := h.user("dev@x", apitypes.ScopeDeploy)
	ci := h.token(dev, apitypes.CreateTokenRequest{Name: "ci", Scope: apitypes.ScopeDeploy})
	if p := h.dataAt(ci, "shop", "staging"); p.Level != apitypes.LevelNone {
		t.Fatalf("a deploy token holds data access of its own: %+v", p)
	}
	if _, err := h.c.GrantAgent(h.ctx, admin, "ci", apitypes.GrantRequest{Role: "data:write"}); err != nil {
		t.Fatal(err)
	}
	// Its creator, a developer, reads staging and nothing in production.
	p := h.dataAt(ci, "shop", "staging")
	if p.Level != apitypes.LevelRead || p.Why[len(p.Why)-1].Source != apitypes.PermissionCap || !strings.Contains(p.Why[len(p.Why)-1].Detail, "its creator dev@x") {
		t.Errorf("capped by its creator: %+v", p)
	}
	if p := h.dataAt(ci, "shop", "production"); p.Level != apitypes.LevelNone {
		t.Errorf("in production, where its creator has nothing: %+v", p)
	}

	// An admin's token writes outside production and proposes in it.
	bot := h.token(admin, apitypes.CreateTokenRequest{Name: "bot", Scope: apitypes.ScopeDeploy})
	if _, err := h.c.GrantAgent(h.ctx, admin, "bot", apitypes.GrantRequest{Role: "data:write"}); err != nil {
		t.Fatal(err)
	}
	if p := h.dataAt(bot, "shop", "staging"); p.Level != apitypes.LevelWrite {
		t.Errorf("an admin's token outside production: %+v", p)
	}
	if p := h.dataAt(bot, "shop", "production"); p.Level != apitypes.LevelPropose || p.Why[len(p.Why)-1].Source != apitypes.PermissionProduction {
		t.Errorf("an admin's token in production: %+v", p)
	}
}

// The data access policy of an org from before groups decided data access
// becomes grants on the next start, giving every environment what the
// policy gave it: raising and lowering rules, the platform's default and
// ceiling, a token's own override capped by its scope. Grants that named a
// Data panel role gave nothing before and are removed rather than start
// giving access. A second start changes nothing.
func TestConvertDataPolicies(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.define("qa")
	for _, p := range []string{"shop", "blog"} {
		if _, err := h.c.CreateProject(h.ctx, testSystem, apitypes.CreateProjectRequest{Name: p}); err != nil {
			t.Fatal(err)
		}
		if _, err := h.c.CreateEnvironment(h.ctx, testSystem, p, apitypes.CreateEnvironmentRequest{Name: "staging"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.c.CreateEnvironment(h.ctx, testSystem, "shop", apitypes.CreateEnvironmentRequest{Name: "qa"}); err != nil {
		t.Fatal(err)
	}
	admin := h.user("admin@x", apitypes.ScopeAdmin)
	dev := h.user("dev@x", apitypes.ScopeDeploy)
	viewer := h.user("viewer@x", apitypes.ScopeRead)
	ci := h.token(admin, apitypes.CreateTokenRequest{Name: "ci", Scope: apitypes.ScopeDeploy})
	ro := h.token(admin, apitypes.CreateTokenRequest{Name: "ro", Scope: apitypes.ScopeRead, Project: "blog"})
	// The org as it was before: a policy instead of data grants, and
	// grants and roles naming the Data panel that gave nothing.
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := h.store.DB.ExecContext(h.ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("DELETE FROM grants WHERE role LIKE 'data:%'")
	h.grantGroup("Viewers", apitypes.GrantRequest{Role: "data:write"})
	if _, err := h.c.CreateRole(h.ctx, testSystem, apitypes.RoleRequest{Name: "DBA", Includes: []string{"data:write", "logs:view"}}); err != nil {
		t.Fatal(err)
	}
	ids := map[string]int64{}
	for _, ref := range []EnvRef{{"shop", "production"}, {"shop", "staging"}, {"shop", "qa"}, {"blog", "production"}, {"blog", "staging"}} {
		es, err := h.c.loadEnv(h.ctx, 1, ref)
		if err != nil {
			t.Fatal(err)
		}
		ids[ref.Project] = es.project.ID
		ids[ref.Project+"/"+ref.Environment] = es.env.ID
	}
	rule := func(project, env any, subject, kind, level, sensitive string) {
		exec("INSERT INTO data_policy_rules (org_id, project_id, environment_id, subject, kind, level, sensitive) VALUES (1, ?, ?, ?, ?, ?, ?)",
			project, env, subject, kind, level, sensitive)
	}
	rule(nil, nil, "role:deploy", "non_production", "write", "masked") // raises the built-in read
	rule(nil, nil, "role:deploy", "production", "read", "visible")
	rule(ids["blog"], nil, "role:deploy", "non_production", "schema", "masked")          // lowers a project
	rule(ids["shop"], ids["shop/qa"], "role:deploy", "non_production", "none", "masked") // lowers an environment
	rule(ids["shop"], nil, "role:read", "production", "read", "masked")
	exec("INSERT INTO platform_data_policy (rule, subject, kind, level, sensitive) VALUES ('default', 'role:read', 'non_production', 'schema', 'masked')")
	exec("INSERT INTO platform_data_policy (rule, subject, kind, level, sensitive) VALUES ('ceiling', 'tokens', 'non_production', 'read', 'visible')")
	exec("UPDATE tokens SET data_production = 'read', data_non_production = 'write', data_sensitive = 'visible' WHERE name = 'ci'")
	exec("UPDATE orgs SET data_policy_pending = 1")

	h.restart()
	h.restart() // a second start converts nothing again
	for _, c := range []struct {
		who  string
		a    Actor
		want map[string]string
	}{
		{"a developer", dev, map[string]string{
			"shop/production": "read/visible", "shop/staging": "write/masked", "shop/qa": "none/masked",
			"blog/production": "read/visible", "blog/staging": "schema/masked",
		}},
		{"a viewer", viewer, map[string]string{
			"shop/production": "read/masked", "shop/staging": "schema/masked", "shop/qa": "schema/masked",
			"blog/production": "none/masked", "blog/staging": "schema/masked",
		}},
		// Its override, no more than deploy users get, under the ceiling.
		{"token ci", ci, map[string]string{
			"shop/production": "read/visible", "shop/staging": "read/masked", "shop/qa": "none/masked",
			"blog/production": "read/visible", "blog/staging": "schema/masked",
		}},
		{"token ro", ro, map[string]string{"blog/production": "none/masked", "blog/staging": "none/masked"}},
	} {
		for place, want := range c.want {
			project, env, _ := strings.Cut(place, "/")
			if got := accessAt(h.dataAt(c.a, project, env)); got != want {
				t.Errorf("%s in %s: %s, want %s", c.who, place, got, want)
			}
		}
	}

	evs, err := h.c.ListAudit(h.ctx, testSystem, AuditFilter{Action: apitypes.AuditDataPolicy})
	if err != nil {
		t.Fatal(err)
	}
	evs = slices.DeleteFunc(evs, func(e apitypes.AuditEvent) bool { return !strings.Contains(e.Summary, "DBA") })
	if len(evs) != 1 {
		t.Fatalf("one audit event for the conversion: %+v", evs)
	}
	for _, want := range []string{
		"Developers: data:write on shop/staging (other, previews)",
		"Developers: data:read on the org (production)",
		"Developers: sensitive on the org (production)",
		"projects made later get none in non-production environments, not write",
		"took data:write out of role DBA",
		"data:write on the org, which gave nothing before",
	} {
		if !strings.Contains(evs[0].Summary, want) {
			t.Errorf("the summary doesn't say %q: %s", want, evs[0].Summary)
		}
	}
	roles, _ := h.c.Roles(h.ctx, testSystem)
	if len(roles) != 1 || !slices.Equal(roles[0].Includes, []string{"logs:view"}) {
		t.Errorf("role DBA after: %+v", roles)
	}
}
