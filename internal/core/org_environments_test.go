package core

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/store"
)

// runsOn names the servers an environment runs on, or any.
func (p *pool) runsOn(name string, servers ...string) {
	p.t.Helper()
	delete(p.byKind, name)
	req := apitypes.SetOrgEnvironmentRequest{Servers: servers, AnyServer: len(servers) == 0}
	if _, err := p.c.SetOrgEnvironment(p.ctx, testSystem, name, req); err != nil {
		p.t.Fatal(err)
	}
}

func (p *pool) limitTo(server string, orgs ...string) {
	p.t.Helper()
	if _, err := p.c.UpdateServer(p.ctx, testSystem, server, apitypes.UpdateServerRequest{Orgs: &orgs}); err != nil {
		p.t.Fatal(err)
	}
}

// An environment the org gave servers goes to one of them: where the
// project already runs if that is one, otherwise where there is most room.
func TestEnvironmentRunsOnItsServers(t *testing.T) {
	t.Parallel()
	p := newPool(t,
		poolServer{"cp", true, true, 64},
		poolServer{"tools", true, true, 8},
		poolServer{"lab1", false, true, 16},
		poolServer{"lab2", false, true, 32},
	)
	p.runsOn("production", "tools")
	p.runsOn("staging", "lab1", "lab2")

	p.project("shop")
	if got := p.server("shop", "production"); got != "tools" {
		t.Fatalf("production on %s, want tools", got)
	}
	p.mustEnv("shop", "staging", "", "lab2")
	// dev runs on any server: it follows the project's others.
	p.mustEnv("shop", "dev", "", "lab2")

	// Where the project's other environments are, over the most room.
	p.runsOn("qa", "tools", "lab1")
	p.mustEnv("shop", "qa", "", "tools")

	// Where it runs is where its environments are, not only where the
	// first of the kind went.
	p.runsOn("one", "lab1")
	p.project("wiki")
	p.mustEnv("wiki", "dev", "", "tools")
	p.setOffline("lab1", false)
	p.mustEnv("wiki", "one", "", "lab1")
	p.runsOn("two", "lab1", "lab2")
	p.mustEnv("wiki", "two", "", "lab1")

	// None of its servers can take it: refused, never placed elsewhere.
	p.runsOn("demo", "lab1")
	p.setOffline("lab1", true)
	_, err := p.env("shop", "demo", "")
	if CodeOf(err) != apitypes.CodeServerOffline || !strings.Contains(err.Error(), "no server of environment demo is online") {
		t.Fatalf("demo with its server offline: %v", err)
	}

	if _, err := p.c.GetProject(p.ctx, testSystem, "blog"); CodeOf(err) != apitypes.CodeNotFound {
		t.Fatalf("the refused project exists: %v", err)
	}
}

// A preview goes by the org's previews line, whatever it is called itself:
// with no server on that line, the pull request gets none.
func TestPreviewsRunOnTheirServers(t *testing.T) {
	t.Parallel()
	h, _, _, appHook := previewHarness(t)
	if err := h.store.UpsertOrgEnvironment(h.ctx, store.UpsertOrgEnvironmentParams{OrgID: testSystem.OrgID, Name: previewsName}); err != nil {
		t.Fatal(err)
	}
	opened := prEvent{action: "opened", number: 7, sha: shaA, updated: time.Date(2026, 11, 3, 10, 0, 0, 0, time.UTC)}
	if msg, _ := h.deliver(appHook, "d1", opened); !strings.Contains(msg, "environment previews has no server") {
		t.Fatalf("preview without a server for it: %q", msg)
	}
	if _, err := h.c.GetEnvironment(h.ctx, testSystem, EnvRef{"shop", "pr-7"}); CodeOf(err) != apitypes.CodeNotFound {
		t.Fatalf("the refused preview exists: %v", err)
	}
}

// A server an operator limits to other orgs drops off this org's
// environments, takes nothing new of theirs, and keeps what it runs.
func TestServerLimitedToOrgs(t *testing.T) {
	t.Parallel()
	p := newPool(t, poolServer{"cp", true, true, 8}, poolServer{"big", true, true, 64})
	cp := p.c.localName()
	p.runsOn("staging", "big")
	p.project("shop")
	p.mustEnv("shop", "staging", "", "big")
	p.project("pinned")
	p.pin("pinned", "staging", "big")
	other, err := createOrgTx(p.ctx, p.store.Queries, "other", "Other")
	if err != nil {
		t.Fatal(err)
	}
	p.limitTo("big", other.Slug)

	pins, err := p.c.ListPlacements(p.ctx, testSystem, "pinned")
	if err != nil || len(pins) != 0 {
		t.Fatalf("pins to a server the org lost: %+v, %v", pins, err)
	}
	if got := p.server("shop", "production"); got != "big" {
		t.Fatalf("what runs there moved to %s", got)
	}
	// The project's placement there no longer counts.
	p.mustEnv("shop", "dev", "", cp)
	p.project("blog")
	if got := p.server("blog", "production"); got != cp {
		t.Fatalf("blog on %s, want %s", got, cp)
	}
	if _, err := p.env("blog", "staging", ""); CodeOf(err) != apitypes.CodeConflict || !strings.Contains(err.Error(), "has no server") {
		t.Fatalf("staging with no server left: %v", err)
	}
	for what, err := range map[string]error{
		"naming it": func() error {
			_, err := p.c.SetOrgEnvironment(p.ctx, testSystem, "staging", apitypes.SetOrgEnvironmentRequest{Servers: []string{"big"}})
			return err
		}(),
		"choosing it": func() error {
			_, err := p.c.CreateEnvironment(p.ctx, testSystem, "blog", apitypes.CreateEnvironmentRequest{Name: "x", Server: "big"})
			return err
		}(),
		"moving there": func() error {
			_, err := p.c.MoveEnvironment(p.ctx, testSystem, EnvRef{"blog", "production"}, apitypes.MoveEnvironmentRequest{To: "big"})
			return err
		}(),
	} {
		if err == nil {
			t.Errorf("%s worked on a server the org may not use", what)
		}
	}

	srv, err := p.c.UpdateServer(p.ctx, testSystem, "big", apitypes.UpdateServerRequest{AllOrgs: new(true)})
	if err != nil || !srv.AllOrgs || len(srv.Orgs) != 0 {
		t.Fatalf("opened again: %+v, %v", srv, err)
	}
	p.runsOn("staging", "big")
	p.mustEnv("blog", "staging", "", "big")
}

// A drain moves nothing to a server the environment's org may not use.
func TestDrainSkipsServersTheOrgMayNotUse(t *testing.T) {
	t.Parallel()
	p := newPool(t, poolServer{"cp", false, false, 8}, poolServer{"old", true, false, 8}, poolServer{"theirs", true, false, 64})
	p.limitTo("theirs")
	p.project("shop")
	for _, to := range [][]apitypes.DrainTarget{nil, {{Project: "shop", To: "theirs"}}} {
		plan, err := p.c.DrainServer(p.ctx, testSystem, "old", apitypes.DrainServerRequest{DryRun: true, Targets: to})
		if err != nil || len(plan.Problems) != 1 {
			t.Errorf("drain to %v: problems %v, %v; want one", to, plan.Problems, err)
		}
	}
}

// Moves and drains take an environment only to a server its org runs it
// on: a drain picks another of those for each, near what else the project
// runs, and a server named for one follows the same rule.
func TestMovesFollowTheOrgsServers(t *testing.T) {
	t.Parallel()
	p := newPool(t, poolServer{"cp", true, true, 64}, poolServer{"old", true, true, 16},
		poolServer{"prod", true, true, 16}, poolServer{"test", true, true, 16}, poolServer{"spare", true, true, 32})
	p.runsOn("production", "old", "prod")
	p.runsOn("staging", "old", "test", "spare")
	p.runsOn("qa", "test")
	p.runsOn("demo", "old")
	p.project("shop")
	if p.server("shop", "production") != "old" {
		p.setServer("shop", "production", "old")
	}
	p.mustEnv("shop", "qa", "", "test")
	p.mustEnv("shop", "staging", "", "test")
	p.setServer("shop", "staging", "old")

	plan := func(to ...apitypes.DrainTarget) map[string]apitypes.DrainItem {
		t.Helper()
		d, err := p.c.DrainServer(p.ctx, testSystem, "old", apitypes.DrainServerRequest{DryRun: true, Targets: to})
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]apitypes.DrainItem{}
		for _, it := range d.Items {
			out[it.Environment] = it
		}
		return out
	}
	got := plan()
	if it := got["production"]; it.To != "prod" || it.Problem != "" || !slices.Equal(it.Servers, []string{"prod"}) {
		t.Errorf("production = %+v, want prod, its only other server", it)
	}
	if it := got["staging"]; it.To != "test" || it.Problem != "" || !slices.Equal(it.Servers, []string{"test", "spare"}) {
		t.Errorf("staging = %+v, want test, where qa runs", it)
	}
	got = plan(apitypes.DrainTarget{Project: "shop/staging", To: "spare"}, apitypes.DrainTarget{Project: "shop", To: "prod"})
	if got["staging"].To != "spare" || got["production"].To != "prod" || got["staging"].Problem+got["production"].Problem != "" {
		t.Errorf("with servers named: %+v", got)
	}
	if it := plan(apitypes.DrainTarget{Project: "shop/production", To: "spare"})["production"]; !strings.Contains(it.Problem, "doesn't run production on server spare") {
		t.Errorf("production to a server not its own: %+v", it)
	}

	p.mustEnv("shop", "demo", "", "old")
	if it := plan()["demo"]; it.To != "" || !strings.Contains(it.Problem, "dock org environment set demo") {
		t.Errorf("demo has no other server: %+v", it)
	}
	if _, err := p.c.MoveEnvironment(p.ctx, testSystem, EnvRef{"shop", "demo"}, apitypes.MoveEnvironmentRequest{To: "spare"}); CodeOf(err) != apitypes.CodeConflict || !strings.Contains(err.Error(), "doesn't run demo on server spare") {
		t.Errorf("moved by hand to a server not its own: %v", err)
	}
	// Off the org's list it runs nowhere else until an admin puts it back.
	if err := p.c.RemoveOrgEnvironment(p.ctx, testSystem, "demo"); err != nil {
		t.Fatal(err)
	}
	if it := plan()["demo"]; it.To != "" || !strings.Contains(it.Problem, "took demo off its environments") {
		t.Errorf("demo off the list: %+v", it)
	}
	if _, err := p.c.MoveEnvironment(p.ctx, testSystem, EnvRef{"shop", "demo"}, apitypes.MoveEnvironmentRequest{To: "spare"}); CodeOf(err) != apitypes.CodeConflict {
		t.Errorf("moved by hand off the list: %v", err)
	}
}

// Admins of the org see its environments' servers; other members see the
// environments and no server.
func TestOrgEnvironmentsShowServersToAdmins(t *testing.T) {
	t.Parallel()
	p := newPool(t, poolServer{"cp", true, true, 8}, poolServer{"lab", false, true, 8}, poolServer{"hidden", true, true, 8})
	p.project("shop")
	p.runsOn("production")
	p.runsOn("staging", "lab")
	p.limitTo("hidden")
	admin := Actor{Kind: "user", Name: "admin", OrgID: testSystem.OrgID, Scope: apitypes.ScopeAdmin}
	envs, err := p.c.ListOrgEnvironments(p.ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	cp := apitypes.OrgServer{Name: p.c.localName(), Online: true}
	lab := apitypes.OrgServer{Name: "lab", Online: true}
	want := []apitypes.OrgEnvironment{
		{Name: "production", AnyServer: true, Servers: []apitypes.OrgServer{cp, lab}, Projects: 1},
		{Name: "staging", Servers: []apitypes.OrgServer{lab}},
		{Name: previewsName, AnyServer: true, Servers: []apitypes.OrgServer{cp, lab}},
	}
	if !slices.EqualFunc(envs, want, func(a, b apitypes.OrgEnvironment) bool {
		return a.Name == b.Name && a.AnyServer == b.AnyServer && a.Projects == b.Projects && slices.Equal(a.Servers, b.Servers)
	}) {
		t.Fatalf("admin sees %+v, want %+v", envs, want)
	}

	servers, err := p.c.ListOrgServers(p.ctx, admin)
	if err != nil || !slices.Equal(servers, []apitypes.OrgServer{cp, lab}) {
		t.Fatalf("admin may use %+v, %v; want %+v", servers, err, []apitypes.OrgServer{cp, lab})
	}

	p.project("blog")
	blog, err := p.store.GetProjectByName(p.ctx, store.GetProjectByNameParams{OrgID: testSystem.OrgID, Name: "blog"})
	if err != nil {
		t.Fatal(err)
	}
	envs, err = p.c.ListOrgEnvironments(p.ctx, Actor{Kind: "token", Name: "blog", OrgID: testSystem.OrgID, ProjectID: blog.ID, Scope: apitypes.ScopeRead})
	if err != nil || envs[0].Projects != 1 {
		t.Fatalf("a token for one project sees %+v, %v; want only its own counted", envs, err)
	}

	deployer := Actor{Kind: "user", Name: "dev", OrgID: testSystem.OrgID, Scope: apitypes.ScopeDeploy}
	envs, err = p.c.ListOrgEnvironments(p.ctx, deployer)
	if err != nil || len(envs) != 3 || slices.ContainsFunc(envs, func(e apitypes.OrgEnvironment) bool { return e.Servers != nil }) {
		t.Fatalf("a deployer sees %+v, %v", envs, err)
	}
	if _, err := p.c.ListOrgServers(p.ctx, deployer); CodeOf(err) != apitypes.CodeForbidden {
		t.Fatalf("a deployer listed servers: %v", err)
	}
	if _, err := p.c.SetOrgEnvironment(p.ctx, deployer, "staging", apitypes.SetOrgEnvironmentRequest{AnyServer: true}); CodeOf(err) != apitypes.CodeForbidden {
		t.Fatalf("a deployer changed an environment: %v", err)
	}
}

// A server that was revoked doesn't stop its environments' lists from
// changing.
func TestChangeEnvironmentWithClosedServers(t *testing.T) {
	t.Parallel()
	p := newPool(t, poolServer{"cp", true, true, 8}, poolServer{"web1", true, true, 8}, poolServer{"web2", true, true, 8})
	p.runsOn("production", "web1", "web2")
	p.runsOn("production", "web1", "web2", p.c.localName())
	if _, err := p.c.RevokeServer(p.ctx, testSystem, "web2"); err != nil {
		t.Fatal(err)
	}
	envs, err := p.c.ListOrgEnvironments(p.ctx, testSystem)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, s := range envs[0].Servers {
		names = append(names, s.Name)
	}
	if want := []string{p.c.localName(), "web1"}; !slices.Equal(names, want) {
		t.Fatalf("production lists %v, want %v without the revoked server", names, want)
	}
	p.runsOn("production", names...)
}

// Emptying a server keeps it on the lists, also when an admin, who no
// longer sees it, changes one before it opens again.
func TestClosedServerStaysOnTheLists(t *testing.T) {
	t.Parallel()
	p := newPool(t, poolServer{"cp", true, true, 8}, poolServer{"web1", true, true, 8}, poolServer{"web2", true, true, 8})
	p.runsOn("production", "web1", "web2")
	p.runsOn("staging", "web1")
	if err := closeServer(p.ctx, p.store.Queries, p.ids["web1"]); err != nil {
		t.Fatal(err)
	}
	p.runsOn("production", p.c.localName())
	if _, err := p.c.SetOrgEnvironment(p.ctx, testSystem, "staging", apitypes.SetOrgEnvironmentRequest{AnyServer: true}); err != nil {
		t.Fatal(err)
	}
	p.runsOn("staging", "web2")
	if _, err := p.c.UpdateServer(p.ctx, testSystem, "web1", apitypes.UpdateServerRequest{AllOrgs: new(true)}); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string][]string{"production": {p.c.localName(), "web1"}, "staging": {"web2"}} {
		envs, err := p.c.ListOrgEnvironments(p.ctx, testSystem)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, s := range envs[slices.IndexFunc(envs, func(e apitypes.OrgEnvironment) bool { return e.Name == name })].Servers {
			got = append(got, s.Name)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s lists %v, want %v", name, got, want)
		}
	}
}

func TestSetAndRemoveOrgEnvironment(t *testing.T) {
	t.Parallel()
	p := newPool(t, poolServer{"cp", true, true, 8}, poolServer{"lab", true, true, 8})
	for _, tc := range []struct {
		name string
		req  apitypes.SetOrgEnvironmentRequest
		code apitypes.ErrorCode
	}{
		{"staging", apitypes.SetOrgEnvironmentRequest{}, apitypes.CodeValidation},
		{"staging", apitypes.SetOrgEnvironmentRequest{AnyServer: true, Servers: []string{"lab"}}, apitypes.CodeValidation},
		{"Not a name", apitypes.SetOrgEnvironmentRequest{AnyServer: true}, apitypes.CodeValidation},
		{"staging", apitypes.SetOrgEnvironmentRequest{Servers: []string{"nowhere"}}, apitypes.CodeNotFound},
	} {
		if _, err := p.c.SetOrgEnvironment(p.ctx, testSystem, tc.name, tc.req); CodeOf(err) != tc.code {
			t.Errorf("set %q %+v: %v, want %s", tc.name, tc.req, err, tc.code)
		}
	}

	p.runsOn("staging", "lab")
	if err := p.c.RemoveOrgEnvironment(p.ctx, testSystem, "staging"); err != nil {
		t.Fatal(err)
	}
	for name, code := range map[string]apitypes.ErrorCode{
		"staging": apitypes.CodeNotFound, "production": apitypes.CodeValidation, previewsName: apitypes.CodeValidation,
	} {
		if err := p.c.RemoveOrgEnvironment(p.ctx, testSystem, name); CodeOf(err) != code {
			t.Errorf("remove %s: %v, want %s", name, err, code)
		}
	}
}

// Projects have only the environments their organization defined, however
// one is made: with the project, on its own, as a clone, by a rename or
// from a project file.
func TestProjectsPickFromTheOrgsEnvironments(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	names := func(project string) []string {
		t.Helper()
		envs, err := h.c.ListEnvironments(h.ctx, testSystem, project)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, e := range envs {
			out = append(out, e.Name)
		}
		slices.Sort(out)
		return out
	}
	create := func(name string, envs ...string) error {
		_, err := h.c.CreateProject(h.ctx, testSystem, apitypes.CreateProjectRequest{Name: name, Environments: envs})
		return err
	}
	if err := create("shop"); err != nil {
		t.Fatal(err)
	}
	if got := names("shop"); !slices.Equal(got, []string{"production"}) {
		t.Fatalf("a project without a choice has %v", got)
	}
	if err := create("tool", "staging", "production"); err != nil {
		t.Fatal(err)
	}
	if got := names("tool"); !slices.Equal(got, []string{"production", "staging"}) {
		t.Fatalf("tool has %v", got)
	}

	const file = "version = 1\nproject = %q\n[[environments]]\nname = %q\n"
	prod := EnvRef{"shop", "production"}
	for what, err := range map[string]error{
		"with a project": create("blog", "production", "qa"),
		"twice":          create("blog", "staging", "staging"),
		"on its own": func() error {
			_, err := h.c.CreateEnvironment(h.ctx, testSystem, "shop", apitypes.CreateEnvironmentRequest{Name: "qa"})
			return err
		}(),
		"as a clone": func() error {
			_, err := h.c.CloneEnvironment(h.ctx, testSystem, prod, apitypes.CloneEnvironmentRequest{Name: "qa"})
			return err
		}(),
		"by a rename": func() error {
			_, err := h.c.RenameEnvironment(h.ctx, testSystem, prod, apitypes.RenameEnvironmentRequest{Name: "qa"})
			return err
		}(),
		"in a plan": func() error {
			_, err := h.c.PlanProject(h.ctx, testSystem, "shop", apitypes.ApplyRequest{File: fmt.Sprintf(file, "shop", "qa")})
			return err
		}(),
		"in a new project's file": func() error {
			_, err := h.c.ApplyProject(h.ctx, testSystem, "blog", apitypes.ApplyRequest{File: fmt.Sprintf(file, "blog", "qa")})
			return err
		}(),
	} {
		if CodeOf(err) != apitypes.CodeValidation {
			t.Errorf("%s: %v, want it refused", what, err)
		}
	}
	if _, err := h.c.GetProject(h.ctx, testSystem, "blog"); CodeOf(err) != apitypes.CodeNotFound {
		t.Fatalf("a refused project exists: %v", err)
	}

	// A file creates the environments it lists, no others.
	if _, err := h.c.ApplyProject(h.ctx, testSystem, "blog", apitypes.ApplyRequest{File: fmt.Sprintf(file, "blog", "staging")}); err != nil {
		t.Fatal(err)
	}
	if got := names("blog"); !slices.Equal(got, []string{"staging"}) {
		t.Fatalf("a file listing staging made %v", got)
	}

	h.define("qa")
	if _, err := h.c.RenameEnvironment(h.ctx, testSystem, prod, apitypes.RenameEnvironmentRequest{Name: "qa"}); err != nil {
		t.Fatal(err)
	}
}

// Where an org runs production under another name, new environments of
// that name are production too, however they are made.
func TestNewEnvironmentsKeepTheirNamesKind(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.define("prod")
	if _, err := h.c.CreateProject(h.ctx, testSystem, apitypes.CreateProjectRequest{Name: "shop"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.CreateEnvironment(h.ctx, testSystem, "shop", apitypes.CreateEnvironmentRequest{Name: "prod", Kind: apitypes.KindProduction}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.CreateProject(h.ctx, testSystem, apitypes.CreateProjectRequest{Name: "blog", Environments: []string{"prod", "staging"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.ApplyProject(h.ctx, testSystem, "wiki", apitypes.ApplyRequest{File: "version = 1\nproject = \"wiki\"\n[[environments]]\nname = \"prod\"\n"}); err != nil {
		t.Fatal(err)
	}
	for ref, want := range map[EnvRef]apitypes.EnvironmentKind{
		{"blog", "prod"}: apitypes.KindProduction, {"wiki", "prod"}: apitypes.KindProduction,
		{"blog", "staging"}: apitypes.KindNonProduction,
	} {
		e, err := h.c.GetEnvironment(h.ctx, testSystem, ref)
		if err != nil || e.Kind != want {
			t.Errorf("%s is %s (%v), want %s", ref, e.Kind, err, want)
		}
	}
}

// A new org can start with its environments and where they run, and one
// it can't have leaves no org behind.
func TestNewOrgChoosesServers(t *testing.T) {
	t.Parallel()
	p := newPool(t, poolServer{"cp", true, true, 64}, poolServer{"tools", true, true, 8}, poolServer{"lab", false, true, 16})
	p.limitTo("lab")
	on := func(name string, servers ...string) apitypes.NewOrgEnvironment {
		return apitypes.NewOrgEnvironment{Name: name, Servers: servers, AnyServer: len(servers) == 0}
	}
	ada := p.user("ada@example.com", apitypes.ScopeAdmin)
	for _, c := range []struct {
		code apitypes.ErrorCode
		envs []apitypes.NewOrgEnvironment
	}{
		{apitypes.CodeNotFound, []apitypes.NewOrgEnvironment{on("production", "nope")}},
		{apitypes.CodeNotFound, []apitypes.NewOrgEnvironment{on("staging", "lab")}}, // not open to it
		{apitypes.CodeValidation, []apitypes.NewOrgEnvironment{on("qa"), on("qa", "tools")}},
		{apitypes.CodeValidation, []apitypes.NewOrgEnvironment{on("Not a name")}},
	} {
		if _, err := p.c.CreateOrg(p.ctx, ada, apitypes.CreateOrgRequest{Slug: "acme", Environments: c.envs}); CodeOf(err) != c.code {
			t.Fatalf("%+v: %v, want %s", c.envs, err, c.code)
		}
	}
	if _, err := p.c.CreateOrg(p.ctx, ada, apitypes.CreateOrgRequest{Slug: "acme", Environments: []apitypes.NewOrgEnvironment{on("production", "tools"), on("qa")}}); err != nil {
		t.Fatal(err)
	}
	org, err := p.store.GetOrgBySlug(p.ctx, "acme")
	if err != nil {
		t.Fatal(err)
	}
	envs, err := p.c.ListOrgEnvironments(p.ctx, Actor{Kind: "system", OrgID: org.ID, Scope: apitypes.ScopeAdmin})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range envs {
		s := e.Name
		if !e.AnyServer {
			s += " on " + e.Servers[0].Name
		}
		got = append(got, s)
	}
	if s := strings.Join(got, ", "); s != "production on tools, qa, previews" {
		t.Fatal(s)
	}
}
