package core

import (
	"strconv"
	"strings"
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/store"
)

// moveShop is a database, web that refers to it, mailer that uses neither
// and worker, which stays, all live in shop. Project club is empty.
func moveShop(t *testing.T) (h *harness, db, web, mailer, worker ServiceRef) {
	t.Helper()
	h = newHarness(t)
	db = h.templateDB("db", apitypes.TemplatePostgres)
	web = h.service("web", apitypes.CreateServiceRequest{Port: 3000})
	mailer = h.service("mailer", apitypes.CreateServiceRequest{})
	worker = h.service("worker", apitypes.CreateServiceRequest{})
	h.set(db.Env(), "", map[string]string{"REGION": "oslo", "MODE": "shared", "DB": "${{db.DATABASE_URL}}"}, false)
	h.set(db.Env(), "worker", map[string]string{"DB": "none"}, false)
	h.set(db.Env(), "mailer", map[string]string{"DB": "none"}, false)
	h.set(db.Env(), "db", map[string]string{"DB": "none"}, false)
	h.set(db.Env(), "web", map[string]string{"DATABASE_URL": "${{db.DATABASE_URL}}?region=${{shared.REGION}}", "MODE": "own"}, true)
	h.wait(db, 2)
	h.deploy(web, "web:1")
	h.deploy(mailer, "mailer:1")
	h.deploy(worker, "worker:1")
	h.club()
	return h, db, web, mailer, worker
}

var allThree = apitypes.MoveServicesRequest{Project: "club", Environment: "production", Services: []apitypes.ServiceToMove{
	{Service: "db", Name: "tickets-db"}, {Service: "web"}, {Service: "mailer"},
}}

// clubEnv is where the services go, as the core sees it.
func (h *harness) clubEnv() envScope {
	h.t.Helper()
	es, err := h.c.loadEnv(h.ctx, 1, clubProduction)
	if err != nil {
		h.t.Fatal(err)
	}
	return es
}

// Services take their variables along with the values they had, live and
// staged: a shared one becomes their own, and a reference to one that goes
// along has its new name. What stays keeps the value of what went.
func TestCarryOver(t *testing.T) {
	t.Parallel()
	h, db, web, mailer, worker := moveShop(t)
	h.set(db.Env(), "worker", map[string]string{"SITE_MODE": "${{web.MODE}}", "GONE": "x"}, false)
	h.setVars(web, map[string]string{"BACK": "at ${{worker.DOCK_PRIVATE_DOMAIN}}"})
	h.setVars(mailer, map[string]string{"LOST": "at ${{worker.GONE}}"})
	h.exec("DELETE FROM variables WHERE key = 'GONE'")
	h.set(db.Env(), "web", map[string]string{"NEXT": "${{db.POSTGRES_USER}} in ${{shared.REGION}}"}, false)
	for ref, variable := range map[ServiceRef]string{db: "web.DATABASE_URL", mailer: "shared.DB"} {
		if _, err := h.c.UpdateDatabaseSettings(h.ctx, testSystem, ref, apitypes.UpdateDatabaseSettingsRequest{DatabaseURLVariable: &variable}); err != nil {
			t.Fatal(err)
		}
	}
	from, to, old := h.scope(web).envScope, h.clubEnv(), h.scope(web).svc
	for i, site := range []store.CreateSiteParams{{EnvironmentID: to.env.ID}, {EnvironmentID: from.env.ID, ServiceID: &old.ID}} {
		site.Name, site.PublicSlug, site.CreatedAt = "web", new(strconv.Itoa(i)), now()
		if _, err := h.store.CreateSite(h.ctx, site); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.store.CreateErrorIssue(h.ctx, store.CreateErrorIssueParams{OrgID: 1, ProjectID: from.project.ID, EnvironmentID: from.env.ID, ServiceID: old.ID, Fingerprint: "f"}); err != nil {
		t.Fatal(err)
	}
	h.exec("INSERT INTO vuln_ignores (org_id, project_id, service_id, vuln_id, package, reason, created_by, created_at) VALUES (1, ?, ?, 'CVE-1', '', '', 'test', '')", from.project.ID, old.ID)
	active, err := h.store.GetActiveRelease(h.ctx, old.ID)
	if err != nil {
		t.Fatal(err)
	}
	was := h.spec(web, active.Number).Env["DATABASE_URL"]

	going := []goingService{{svc: h.scope(db).svc, name: "tickets-db"}, {svc: old, name: "web"}, {svc: h.scope(mailer).svc, name: "mailer"}}
	if err := h.store.Tx(h.ctx, func(q *store.Queries) error {
		if err := h.c.carryOver(h.ctx, q, from, to, going); err != nil {
			return err
		}
		cfg, err := h.c.configThere(h.ctx, q, to, going[1], active)
		if want := strings.ReplaceAll(was, "@db:", "@tickets-db:"); cfg.Env["DATABASE_URL"] != want || cfg.Env["DOCK_PROJECT"] != "club" {
			t.Errorf("web would run with %v, want %s", cfg.Env, want)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}

	newDB, newWeb, newMailer := in(clubProduction, "tickets-db"), in(clubProduction, "web"), in(clubProduction, "mailer")
	for _, tc := range []struct {
		ref  ServiceRef
		want map[string]string
	}{
		{newWeb, map[string]string{"DATABASE_URL": "${{tickets-db.DATABASE_URL}}?region=oslo", "REGION": "oslo", "MODE": "own", "DB": "${{tickets-db.DATABASE_URL}}", "BACK": "at worker"}},
		{newMailer, map[string]string{"REGION": "oslo", "MODE": "shared", "DB": "none", "LOST": "at ${{worker.GONE}}"}},
		{worker, map[string]string{"SITE_MODE": "own", "DB": "none"}},
	} {
		got := h.revealed(tc.ref)
		for key, want := range tc.want {
			if got[key] != want {
				t.Errorf("%s of %s = %q, want %q", key, tc.ref, got[key], want)
			}
		}
	}
	vars, err := h.store.ListVariables(h.ctx, to.env.ID)
	if err != nil {
		t.Fatal(err)
	}
	staged := ""
	for _, v := range vars {
		if v.Key == "NEXT" {
			val, err := h.c.openValue(v.PendingValue, variableAAD(to.env.ID, v.ServiceID, v.Key), v.Key)
			if err != nil {
				t.Fatal(err)
			}
			staged = *val
		}
	}
	if staged != "${{tickets-db.POSTGRES_USER}} in oslo" {
		t.Errorf("the staged variable = %q", staged)
	}
	for ref, want := range map[ServiceRef]string{newDB: "web.DATABASE_URL", newMailer: "DB"} {
		if got := h.scope(ref).svc.DatabaseUrlVariable; got != want {
			t.Errorf("database_url_variable of %s = %q, want %q", ref, got, want)
		}
	}
	var issues, ignores int64
	if err := h.store.DB.QueryRowContext(h.ctx, "SELECT (SELECT environment_id FROM error_issues), (SELECT project_id FROM vuln_ignores)").Scan(&issues, &ignores); err != nil || issues != to.env.ID || ignores != to.project.ID {
		t.Errorf("its issue is of environment %d and its ignored finding of project %d, %v", issues, ignores, err)
	}
	if site, err := h.store.LiveSiteOfService(h.ctx, &old.ID); err != nil || site.Name != "web-2" || site.EnvironmentID != to.env.ID {
		t.Errorf("web's site = %+v, %v", site, err)
	}
}

// A name that is taken where a service goes, archived or not, is refused.
func TestCarryOverOntoATakenName(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	h.club()
	if _, err := h.c.CreateService(h.ctx, testSystem, clubProduction, apitypes.CreateServiceRequest{Name: "web"}); err != nil {
		t.Fatal(err)
	}
	err := h.store.Tx(h.ctx, func(q *store.Queries) error {
		return h.c.carryOver(h.ctx, q, h.scope(web).envScope, h.clubEnv(), []goingService{{svc: h.scope(web).svc, name: "web"}})
	})
	wantCode(t, "a taken name", err, apitypes.CodeConflict)
}
