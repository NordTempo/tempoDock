package core

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// Using a template creates its services live and deploys them, with the
// domain in the first release, without applying other staged changes in
// the environment; planning creates nothing, and a detached use doesn't
// wait for the deploys.
func TestUseAppTemplate(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{Image: "web:1", Port: 3000})
	h.set(web.Env(), "web", map[string]string{"UNRELATED": "1"}, false)
	env := web.Env()

	plan, err := h.c.UseAppTemplate(h.ctx, testSystem, env, "umami", apitypes.UseTemplateRequest{Plan: true, Domain: "stats.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(plan.Services, ","); got != "umami,umami-db" || !strings.Contains(strings.Join(lines(plan.Plan.Changes), "\n"), "production umami-db service add umami-db") {
		t.Fatalf("plan: %s\n%s", got, lines(plan.Plan.Changes))
	}
	if svcs, _ := h.c.ListServices(h.ctx, testSystem, env); len(svcs) != 1 {
		t.Fatalf("planning created services: %d", len(svcs))
	}

	res, err := h.c.UseAppTemplate(h.ctx, testSystem, env, "umami", apitypes.UseTemplateRequest{Domain: "stats.example.com"})
	if err != nil || len(res.Failed) != 0 || len(res.Releases) != 2 {
		t.Fatalf("use: %v %+v", err, res)
	}
	app, db := ServiceRef{"shop", "production", "umami"}, ServiceRef{"shop", "production", "umami-db"}
	for _, ref := range []ServiceRef{app, db} {
		if rel := h.wait(ref, 1); rel.Status != apitypes.ReleaseActive {
			t.Fatalf("%s: %s (%s)", ref.Service, rel.Status, rel.Error)
		}
	}
	// The app deploys once its database is live, not alongside it.
	ops := h.rt.Ops()
	if dbUp, appPull := indexOf(ops, "start "+h.ctr(db, 1)), slices.IndexFunc(ops, func(op string) bool { return strings.HasPrefix(op, "pull ghcr.io/umami-software") }); dbUp < 0 || appPull < dbUp {
		t.Fatalf("umami was pulled before umami-db started: %v", ops)
	}
	spec, _ := h.rt.Spec(h.ctr(app, 1))
	if spec.Env["DOCK_PUBLIC_DOMAIN"] != "stats.example.com" || !strings.HasPrefix(spec.Env["DATABASE_URL"], "postgresql://postgres:") || len(spec.Env["APP_SECRET"]) != 64 {
		t.Fatalf("umami's first release env: %v", spec.Env)
	}
	svc, err := h.c.GetService(h.ctx, testSystem, app)
	if err != nil || svc.FromTemplate == nil || svc.FromTemplate.Name != "umami" || svc.FromTemplate.Revision < 1 {
		t.Fatalf("from template: %v %+v", err, svc.FromTemplate)
	}
	if pc, _ := h.c.GetChanges(h.ctx, testSystem, env, false); pc.Count != 1 {
		t.Fatalf("the unrelated staged change: %+v", pc)
	}

	// Its names are taken now; another name creates a second copy.
	if _, err := h.c.UseAppTemplate(h.ctx, testSystem, env, "umami", apitypes.UseTemplateRequest{}); CodeOf(err) != apitypes.CodeConflict || !strings.Contains(err.Error(), "--name") {
		t.Fatalf("taken name: %v", err)
	}
	if _, err := h.c.UseAppTemplate(h.ctx, testSystem, env, "umami", apitypes.UseTemplateRequest{Name: "stats", Plan: true}); err != nil {
		t.Fatalf("another name: %v", err)
	}
	// A hostname another service has is refused before anything is made:
	// the template's references to its domain would break the first deploy.
	for _, plan := range []bool{true, false} {
		_, err := h.c.UseAppTemplate(h.ctx, testSystem, env, "umami", apitypes.UseTemplateRequest{Name: "stats", Domain: "stats.example.com", Plan: plan})
		if CodeOf(err) != apitypes.CodeHostnameTaken || !strings.Contains(err.Error(), "--domain") {
			t.Fatalf("taken hostname (plan %v): %v", plan, err)
		}
	}
	if svcs, _ := h.c.ListServices(h.ctx, testSystem, env); len(svcs) != 3 {
		t.Fatalf("a refused use created services: %d", len(svcs))
	}

	// Detached, it returns once the services exist, while the database's
	// deploy is still held (a wait would end at the timeout and say so in
	// Failed), and they deploy on once it's let go.
	release := h.rt.HoldHealthChecks()
	ctx, cancel := context.WithTimeout(h.ctx, 2*time.Second)
	defer cancel()
	res, err = h.c.UseAppTemplate(ctx, testSystem, env, "umami", apitypes.UseTemplateRequest{Name: "stats", Detach: true})
	if err != nil || len(res.Failed) != 0 || len(res.Releases) != 0 || len(res.Services) != 2 {
		t.Fatalf("detached use: %v %+v", err, res)
	}
	if _, err := h.c.GetRelease(h.ctx, testSystem, ServiceRef{"shop", "production", "stats"}, 1); err == nil {
		t.Fatal("stats deployed before stats-db was live")
	}
	release()
	for _, name := range res.Services {
		ref := ServiceRef{"shop", "production", name}
		eventually(t, name+"'s first release", func() bool {
			_, err := h.c.GetRelease(h.ctx, testSystem, ref, 1)
			return err == nil
		})
		if rel := h.wait(ref, 1); rel.Status != apitypes.ReleaseActive {
			t.Fatalf("detached %s: %s (%s)", name, rel.Status, rel.Error)
		}
	}
}

// Inputs reach their services (secrets sealed), unknown templates and
// inputs are refused with what to do, and a read token may only plan.
func TestUseAppTemplateInputsAndScopes(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.service("web", apitypes.CreateServiceRequest{Image: "web:1"})
	env := EnvRef{"shop", "production"}
	if _, err := h.c.UseAppTemplate(h.ctx, testSystem, env, "nope", apitypes.UseTemplateRequest{}); CodeOf(err) != apitypes.CodeNotFound || !strings.Contains(err.Error(), "dock template list") {
		t.Fatalf("unknown template: %v", err)
	}
	if _, err := h.c.UseAppTemplate(h.ctx, testSystem, env, "grafana", apitypes.UseTemplateRequest{}); CodeOf(err) != apitypes.CodeValidation || !strings.Contains(err.Error(), "admin password") {
		t.Fatalf("missing input: %v", err)
	}
	reader := h.token(testSystem, apitypes.CreateTokenRequest{Name: "reader", Scope: apitypes.ScopeRead})
	req := apitypes.UseTemplateRequest{Inputs: map[string]string{"GF_SECURITY_ADMIN_PASSWORD": "s3cret"}}
	if _, err := h.c.UseAppTemplate(h.ctx, reader, env, "grafana", req); CodeOf(err) != apitypes.CodeForbidden {
		t.Fatalf("read token use: %v", err)
	}
	req.Plan = true
	if _, err := h.c.UseAppTemplate(h.ctx, reader, env, "grafana", req); err != nil {
		t.Fatalf("read token plan: %v", err)
	}
	req.Plan = false
	if _, err := h.c.UseAppTemplate(h.ctx, testSystem, env, "grafana", req); err != nil {
		t.Fatal(err)
	}
	vars := h.revealed(ServiceRef{"shop", "production", "grafana"})
	if vars["GF_SECURITY_ADMIN_PASSWORD"] != "s3cret" || vars["GF_SECURITY_ADMIN_USER"] != "admin" {
		t.Fatalf("grafana's variables: %v", vars)
	}
	// A database is a template too.
	if res, err := h.c.UseAppTemplate(h.ctx, testSystem, env, "postgres", apitypes.UseTemplateRequest{Name: "db"}); err != nil || res.Services[0] != "db" {
		t.Fatalf("postgres: %v %+v", err, res)
	}
}

// A start command in exec form starts the container with its arguments
// and no shell; a malformed one is refused when set.
func TestStartCommandExecForm(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	w := h.service("worker", apitypes.CreateServiceRequest{Image: "ak:1", StartCommand: `["worker", "--queue", "mail"]`})
	h.deploy(w, "ak:1")
	spec, _ := h.rt.Spec(h.ctr(w, 1))
	if strings.Join(spec.Args, " ") != "worker --queue mail" || spec.Cmd != "" {
		t.Fatalf("args %q, cmd %q", spec.Args, spec.Cmd)
	}
	bad := `["worker"`
	if _, err := h.c.UpdateService(h.ctx, testSystem, w, apitypes.UpdateServiceRequest{StartCommand: &bad}); CodeOf(err) != apitypes.CodeValidation || !strings.Contains(err.Error(), "exec form") {
		t.Fatalf("malformed: %v", err)
	}
}

// A template's scheduled jobs are set on its new services, and a start
// command in exec form reaches the container as arguments.
func TestUseAppTemplateJobsAndExecForm(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.service("web", apitypes.CreateServiceRequest{Image: "web:1"})
	env := EnvRef{"shop", "production"}
	if _, err := h.c.UseAppTemplate(h.ctx, testSystem, env, "nextcloud", apitypes.UseTemplateRequest{
		Domain: "cloud.example.com", Inputs: map[string]string{"NEXTCLOUD_ADMIN_PASSWORD": "pw"},
	}); err != nil {
		t.Fatal(err)
	}
	jobs, err := h.c.ListJobs(h.ctx, testSystem, ServiceRef{"shop", "production", "nextcloud"})
	if err != nil || len(jobs) != 1 || jobs[0].Name != "cron" || jobs[0].Schedule != "*/5 * * * *" {
		t.Fatalf("jobs: %v %+v", err, jobs)
	}

	res, err := h.c.UseAppTemplate(h.ctx, testSystem, env, "authentik", apitypes.UseTemplateRequest{
		Domain: "id.example.com", Inputs: map[string]string{"AUTHENTIK_BOOTSTRAP_EMAIL": "me@example.com", "AUTHENTIK_BOOTSTRAP_PASSWORD": "pw"},
	})
	if err != nil || len(res.Failed) != 0 {
		t.Fatalf("authentik: %v %+v", err, res.Failed)
	}
	worker := ServiceRef{"shop", "production", "authentik-worker"}
	h.wait(worker, 1)
	if spec, _ := h.rt.Spec(h.ctr(worker, 1)); strings.Join(spec.Args, " ") != "worker" {
		t.Fatalf("worker args %q", spec.Args)
	}
}

// The main service of a template is the one with a domain, not one that
// gets a path of it.
func TestOrgTemplateWithAPath(t *testing.T) {
	t.Parallel()
	h, web, api := shopPaths(t)
	h.setPath(api, "/api")
	for main, services := range map[string][]string{"web": {"api", "web"}, "api": {"api"}} {
		saved, err := h.c.SaveAppTemplateFrom(h.ctx, testSystem, web.Env(), apitypes.SaveTemplateFromRequest{Name: "with-" + main, Services: services})
		if err != nil {
			t.Fatal(err)
		}
		file, err := h.c.AppTemplateFile(h.ctx, testSystem, "with-"+main)
		if err != nil || saved.Domain != (main == "web") || !strings.Contains(file, "main = '"+main+"'") {
			t.Errorf("%v: %+v, %v\n%s", services, saved, err, file)
		}
	}
}

// An environment's services saved as an organization template: settings,
// references and database templates kept, secrets turned into inputs,
// listed for the org only, and used like Dock's own. Members can't save.
func TestOrgTemplates(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	db := h.templateDB("db", apitypes.TemplatePostgres)
	api := h.service("api", apitypes.CreateServiceRequest{Image: "acme/api:2", Port: 3000})
	h.set(api.Env(), "api", map[string]string{"DATABASE_URL": "${{db.DATABASE_URL}}", "STRIPE_KEY": "sk_live_1"}, true)
	if _, err := h.c.GenerateDomain(h.ctx, testSystem, api); err != nil {
		t.Fatal(err)
	}
	reader := h.token(testSystem, apitypes.CreateTokenRequest{Name: "r", Scope: apitypes.ScopeDeploy})
	req := apitypes.SaveTemplateFromRequest{Name: "shop-stack", Services: []string{"api", "db"}}
	if _, err := h.c.SaveAppTemplateFrom(h.ctx, reader, db.Env(), req); CodeOf(err) != apitypes.CodeForbidden {
		t.Fatalf("deploy token saving: %v", err)
	}
	saved, err := h.c.SaveAppTemplateFrom(h.ctx, testSystem, db.Env(), req)
	if err != nil {
		t.Fatal(err)
	}
	if !saved.Org || !saved.Domain || len(saved.Inputs) != 1 || saved.Inputs[0].Key != "STRIPE_KEY" || saved.Inputs[0].Kind != apitypes.InputSecret {
		t.Fatalf("saved = %+v", saved)
	}
	file, _ := h.c.AppTemplateFile(h.ctx, testSystem, "shop-stack")
	if strings.Contains(file, "sk_live_1") || !strings.Contains(file, "${{db.DATABASE_URL}}") || !strings.Contains(file, `main = 'api'`) {
		t.Fatalf("file:\n%s", file)
	}
	list, _ := h.c.ListAppTemplates(h.ctx, testSystem)
	if list[0].Name != "shop-stack" {
		t.Fatalf("first listed: %s", list[0].Name)
	}
	// The catalog with the org's own templates is for those who act in
	// the org: its token reads it; a platform credential, which the API
	// places in the install's only org and which holds nothing there,
	// doesn't.
	pt, err := h.c.CreatePlatformToken(h.ctx, System, apitypes.CreatePlatformTokenRequest{Name: "console", Role: apitypes.PlatformViewer})
	if err != nil {
		t.Fatal(err)
	}
	platform, err := h.c.AuthenticateToken(h.ctx, pt.Secret, "")
	if err != nil || platform.OrgID != 1 {
		t.Fatalf("a platform token in the only org: %+v, %v", platform.Me(), err)
	}
	for name, read := range map[string]func(Actor) error{
		"listing":  func(a Actor) error { _, err := h.c.ListAppTemplates(h.ctx, a); return err },
		"one":      func(a Actor) error { _, err := h.c.GetAppTemplate(h.ctx, a, "shop-stack"); return err },
		"its file": func(a Actor) error { _, err := h.c.AppTemplateFile(h.ctx, a, "shop-stack"); return err },
	} {
		if err := read(reader); err != nil {
			t.Errorf("the org's token reading templates (%s): %v", name, err)
		}
		if err := read(platform); CodeOf(err) != apitypes.CodeForbidden {
			t.Errorf("a platform credential reading the org's templates (%s): %v", name, err)
		}
	}

	if _, err := h.c.CreateEnvironment(h.ctx, testSystem, "shop", apitypes.CreateEnvironmentRequest{Name: "staging"}); err != nil {
		t.Fatal(err)
	}
	res, err := h.c.UseAppTemplate(h.ctx, testSystem, EnvRef{"shop", "staging"}, "shop-stack",
		apitypes.UseTemplateRequest{Name: "api", Domain: "staging.example.com", Inputs: map[string]string{"STRIPE_KEY": "sk_test_2"}})
	if err != nil || strings.Join(res.Services, ",") != "api,api-db" {
		t.Fatalf("use: %v %+v", err, res)
	}
	vars := h.revealed(ServiceRef{"shop", "staging", "api"})
	if vars["STRIPE_KEY"] != "sk_test_2" || vars["DATABASE_URL"] != "${{api-db.DATABASE_URL}}" {
		t.Fatalf("staging api variables: %v", vars)
	}
	// Saved again from staging, the parts lose the main's prefix and the
	// reference orders the deploys, as Dock's own templates do.
	if _, err := h.c.SaveAppTemplateFrom(h.ctx, testSystem, EnvRef{"shop", "staging"}, apitypes.SaveTemplateFromRequest{Name: "shop-again"}); err != nil {
		t.Fatal(err)
	}
	again, _ := h.c.AppTemplateFile(h.ctx, testSystem, "shop-again")
	if !strings.Contains(again, "name = 'db'") || !strings.Contains(again, "${{db.DATABASE_URL}}") || !strings.Contains(again, "depends_on = ['db']") || strings.Contains(again, "api-db") {
		t.Fatalf("saved from staging:\n%s", again)
	}

	if _, err := h.c.SaveAppTemplate(h.ctx, testSystem, apitypes.SaveTemplateRequest{File: strings.Replace(file, "name = 'shop-stack'", "name = 'umami'", 1)}); CodeOf(err) != apitypes.CodeConflict {
		t.Fatalf("saving over Dock's umami: %v", err)
	}
	if err := h.c.RemoveAppTemplate(h.ctx, testSystem, "shop-stack"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.GetAppTemplate(h.ctx, testSystem, "shop-stack"); CodeOf(err) != apitypes.CodeNotFound {
		t.Fatalf("removed: %v", err)
	}
}

// A private template's main service starts behind a Dock login, already
// on its first route, and opens to everyone like any other service.
func TestUseAppTemplatePrivate(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.service("web", apitypes.CreateServiceRequest{Image: "web:1"})
	file := `name = "notes"
title = "Notes"
summary = "Notes"
category = "docs"
license = "MIT"
revision = 1
main = "app"
domain = true
private = true

[[services]]
  name = "app"
  image = "notes:1"
  port = 3000
`
	if _, err := h.c.SaveAppTemplate(h.ctx, testSystem, apitypes.SaveTemplateRequest{File: file}); err != nil {
		t.Fatal(err)
	}
	// Its project file starts it behind the login too.
	plan, err := h.c.UseAppTemplate(h.ctx, testSystem, EnvRef{"shop", "production"}, "notes", apitypes.UseTemplateRequest{Plan: true, Domain: "notes.example.com"})
	if err != nil || !strings.Contains(plan.File, "access = 'login'") {
		t.Fatalf("plan file: %v\n%s", err, plan.File)
	}
	res, err := h.c.UseAppTemplate(h.ctx, testSystem, EnvRef{"shop", "production"}, "notes", apitypes.UseTemplateRequest{Domain: "notes.example.com"})
	if err != nil || len(res.Failed) != 0 {
		t.Fatalf("use: %v %+v", err, res.Failed)
	}
	app := ServiceRef{"shop", "production", "notes"}
	h.wait(app, 1)
	if a, err := h.c.ServiceAccess(h.ctx, testSystem, app); err != nil || a.Mode != apitypes.AccessLogin {
		t.Fatalf("access: %+v %v", a, err)
	}
	if r := h.routeOf("notes.example.com"); r.Access == nil || len(r.Access.Key) == 0 {
		t.Fatalf("route: %+v", r.Access)
	}
	if _, err := h.c.SetServiceAccess(h.ctx, testSystem, app, apitypes.SetAccessRequest{Mode: apitypes.AccessPublic}); err != nil {
		t.Fatal(err)
	}
	if r := h.routeOf("notes.example.com"); r.Access != nil {
		t.Fatalf("opened route: %+v", r.Access)
	}
}

// A template's service with git builds its pinned commit: the repository
// is connected and the first release built from that commit, after the
// services it depends on, and a commit that can't be fetched is reported
// with the command that retries it.
func TestUseAppTemplateBuildsRepository(t *testing.T) {
	t.Parallel()
	h, _ := gitHarness(t)
	h.service("web", apitypes.CreateServiceRequest{Image: "web:1"})
	env := EnvRef{"shop", "production"}
	file := func(name, repo, branch string) string {
		return `
name = "` + name + `"
title = "Canvas"
summary = "s"
category = "dev"
license = "MIT"
revision = 1
main = "app"

[[services]]
  name = "app"
  git = { repository = "` + repo + `", branch = "` + branch + `", directory = "apps/web" }
  commit = "` + shaA + `"
  depends_on = ["db"]

[[services]]
  name = "db"
  template = "postgres"
`
	}
	for name, repo := range map[string]string{"canvas": "acme/shop", "gone": "acme/gone"} {
		if _, err := h.c.SaveAppTemplate(h.ctx, testSystem, apitypes.SaveTemplateRequest{File: file(name, repo, "main")}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.c.SaveAppTemplate(h.ctx, testSystem, apitypes.SaveTemplateRequest{File: file("bad", "acme/shop", "a..b")}); CodeOf(err) != apitypes.CodeValidation || !strings.Contains(err.Error(), "branch name") {
		t.Fatalf("a branch that can't be connected: %v", err)
	}
	plan, err := h.c.UseAppTemplate(h.ctx, testSystem, env, "canvas", apitypes.UseTemplateRequest{Plan: true})
	if err != nil || len(plan.Plan.Manual) != 0 || !strings.Contains(strings.Join(lines(plan.Plan.Changes), "\n"), "git") {
		t.Fatalf("plan: %v manual %v changes %v", err, lines(plan.Plan.Manual), lines(plan.Plan.Changes))
	}
	for _, cmd := range []string{"dock git connect acme/shop --dir apps/web --branch main --mode webhook -s canvas -e production", "dock git deploy --ref " + shaA + " -s canvas -e production"} {
		if !strings.Contains(plan.File, cmd) {
			t.Errorf("the project file doesn't say %q:\n%s", cmd, plan.File)
		}
	}

	res, err := h.c.UseAppTemplate(h.ctx, testSystem, env, "canvas", apitypes.UseTemplateRequest{})
	if err != nil || len(res.Failed) != 0 || len(res.Releases) != 2 {
		t.Fatalf("use: %v %+v", err, res)
	}
	app, db := ServiceRef{"shop", "production", "canvas"}, ServiceRef{"shop", "production", "canvas-db"}
	rel := h.wait(app, 1)
	if rel.Status != apitypes.ReleaseActive || rel.Commit == nil || rel.Commit.SHA != shaA {
		t.Fatalf("first release: %s (%s) commit %+v", rel.Status, rel.Error, rel.Commit)
	}
	ops := h.rt.Ops()
	if dbUp, built := indexOf(ops, "start "+h.ctr(db, 1)), slices.IndexFunc(ops, func(op string) bool { return strings.HasPrefix(op, "build ") }); dbUp < 0 || built < dbUp {
		t.Fatalf("canvas was built before canvas-db started: %v", ops)
	}
	src, err := h.c.GitStatus(h.ctx, testSystem, app)
	if err != nil || src.Connection == nil || src.Connection.Repo != "acme/shop" || src.Connection.Dir != "apps/web" || src.Connection.TokenSet {
		t.Fatalf("source: %v %+v", err, src.Connection)
	}

	res, err = h.c.UseAppTemplate(h.ctx, testSystem, env, "gone", apitypes.UseTemplateRequest{})
	if err != nil || len(res.Releases) != 1 || len(res.Failed) != 1 || !strings.Contains(res.Failed[0], "dock git deploy --ref "+shaA+" -s gone") {
		t.Fatalf("a repository that's gone: %v %+v", err, res)
	}
	src, err = h.c.GitStatus(h.ctx, testSystem, ServiceRef{"shop", "production", "gone"})
	if err != nil || src.Connection == nil || !strings.Contains(src.Connection.LastEvent, "not deployed") {
		t.Fatalf("the gone repository's source: %v %+v", err, src.Connection)
	}
}

// A template creates its project with it, in one step: a refusal (a taken
// hostname or name, a token limited to a project, an environment that
// starts locked) leaves no project, and neither does a plan. A first
// deploy that fails afterwards keeps it.
func TestUseAppTemplateInANewProject(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	if _, err := h.c.AddDomain(h.ctx, testSystem, web, apitypes.AddDomainRequest{Hostname: "stats.example.com"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.SetOrgEnvironment(h.ctx, testSystem, "staging", apitypes.SetOrgEnvironmentRequest{AnyServer: true}); err != nil {
		t.Fatal(err)
	}
	tok, err := h.c.CreateToken(h.ctx, testSystem, apitypes.CreateTokenRequest{Name: "shop", Scope: apitypes.ScopeDeploy, Project: "shop"})
	if err != nil {
		t.Fatal(err)
	}
	limited, err := h.c.AuthenticateToken(h.ctx, tok.Secret, "")
	if err != nil {
		t.Fatal(err)
	}
	created := &apitypes.TemplateProject{Environments: []string{"production", "staging"}}
	use := func(a Actor, project string, req apitypes.UseTemplateRequest) (apitypes.UseTemplateResult, error) {
		req.NewProject = created
		return h.c.UseAppTemplate(h.ctx, a, EnvRef{project, "production"}, "umami", req)
	}
	only := func(what string, want ...string) {
		t.Helper()
		ps, err := h.c.ListProjects(h.ctx, testSystem, true)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, p := range ps {
			got = append(got, p.Name)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("%s: projects = %v; want %v", what, got, want)
		}
	}

	_, err = use(testSystem, "stats", apitypes.UseTemplateRequest{Domain: "stats.example.com"})
	wantCode(t, "a taken hostname", err, apitypes.CodeHostnameTaken)
	_, err = use(limited, "stats", apitypes.UseTemplateRequest{})
	wantCode(t, "a token limited to a project", err, apitypes.CodeForbidden)
	_, err = use(limited, "stats", apitypes.UseTemplateRequest{Plan: true})
	wantCode(t, "a plan by a token limited to a project", err, apitypes.CodeForbidden)
	_, err = use(testSystem, "shop", apitypes.UseTemplateRequest{})
	wantCode(t, "a project that exists", err, apitypes.CodeConflict)
	only("after refusals", "shop")

	plan, err := use(testSystem, "stats", apitypes.UseTemplateRequest{Plan: true})
	if err != nil || plan.Plan.Changes[0].Kind != apitypes.PlanProject {
		t.Fatalf("plan: %v %v", err, lines(plan.Plan.Changes))
	}
	only("after a plan", "shop")

	h.rt.FailPull(errors.New("no such image"))
	res, err := use(testSystem, "stats", apitypes.UseTemplateRequest{})
	if err != nil || len(res.Services) != 2 {
		t.Fatalf("use: %v %+v", err, res)
	}
	only("after a failed deploy", "shop", "stats")
	envs, err := h.c.ListEnvironments(h.ctx, testSystem, "stats")
	if err != nil || len(envs) != 2 {
		t.Fatalf("environments: %v %+v", err, envs)
	}
	if svcs, err := h.c.ListServices(h.ctx, testSystem, EnvRef{"stats", "production"}); err != nil || len(svcs) != 2 {
		t.Fatalf("services: %v %+v", err, svcs)
	}

	if _, err := h.c.SetOrgLockSettings(h.ctx, testSystem, apitypes.OrgLockSettings{LockProduction: true}); err != nil {
		t.Fatal(err)
	}
	_, err = use(Actor{Name: "ci", Kind: "token", OrgID: 1, Scope: apitypes.ScopeDeploy}, "locked", apitypes.UseTemplateRequest{})
	wantCode(t, "production starts locked", err, apitypes.CodeForbidden)
	only("after a lock", "shop", "stats")
}

// Whether Dock can generate addresses for a new project is known before
// it is created, from the server it would go to: to everyone, without
// naming the server. A template that needs one there is refused, in
// words, and leaves no project.
func TestNoGeneratedDomainSaidBefore(t *testing.T) {
	t.Parallel()
	p, _ := labPool(t)
	member := p.in(p.member("dev@x", map[string]apitypes.Scope{"test": apitypes.ScopeDeploy}), "test")
	envs, err := p.c.ListOrgEnvironments(p.ctx, member)
	if err != nil {
		t.Fatal(err)
	}
	said := map[string]bool{}
	for _, e := range envs {
		if e.Servers != nil {
			t.Fatalf("a member sees servers: %+v", e)
		}
		said[e.Name] = e.GeneratesDomains != nil && *e.GeneratesDomains
	}
	if !said["production"] || said["staging"] {
		t.Fatalf("generates domains = %v; want production only", said)
	}
	_, err = p.c.UseAppTemplate(p.ctx, member, EnvRef{"stats", "staging"}, "umami", apitypes.UseTemplateRequest{NewProject: &apitypes.TemplateProject{}})
	if CodeOf(err) != apitypes.CodeValidation || !strings.Contains(err.Error(), "no base domain") {
		t.Fatalf("a template without an address: %v", err)
	}
	if _, err := p.c.GetProject(p.ctx, testSystem, "stats"); CodeOf(err) != apitypes.CodeNotFound {
		t.Fatalf("the project of a refused template: %v", err)
	}
	if _, err := p.c.CreateProject(p.ctx, member, apitypes.CreateProjectRequest{Name: "stats", Environments: []string{"production", "staging"}}); err != nil {
		t.Fatal(err)
	}
	made, err := p.c.ListEnvironments(p.ctx, member, "stats")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range made {
		if e.GeneratesDomains != said[e.Name] || e.Server != "" {
			t.Errorf("%s = %+v; want generates domains %v and no server", e.Name, e, said[e.Name])
		}
	}

	// While no server takes it, its base domain isn't what is missing.
	p.setOffline("homelab", true)
	if envs, err = p.c.ListOrgEnvironments(p.ctx, member); err != nil {
		t.Fatal(err)
	}
	for _, e := range envs {
		if e.Name == "staging" && e.GeneratesDomains != nil {
			t.Errorf("staging, offline: generates domains = %v; want unset", *e.GeneratesDomains)
		}
	}
}
