package core

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/pitr"
	"github.com/NordTempo/tempoDock/internal/node"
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

func (h *harness) waitServices(env EnvRef) apitypes.ServiceMove {
	h.t.Helper()
	var m apitypes.ServiceMove
	eventually(h.t, "the services' move to end", func() bool {
		var err error
		if m, err = h.c.ServiceMoveStatus(h.ctx, testSystem, env); err != nil {
			h.t.Fatal(err)
		}
		return m.Status == apitypes.MoveSucceeded || m.Status == apitypes.MoveFailed
	})
	return m
}

func (h *harness) moveServices(env EnvRef, req apitypes.MoveServicesRequest) apitypes.ServiceMove {
	h.t.Helper()
	if _, err := h.c.MoveServices(h.ctx, testSystem, env, req); err != nil {
		h.t.Fatal(err)
	}
	return h.waitServices(env)
}

func servicesIn(t *testing.T, h *harness, env EnvRef) []string {
	t.Helper()
	svcs, err := h.c.ListServices(h.ctx, testSystem, env)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, len(svcs))
	for i, s := range svcs {
		out[i] = s.Name
	}
	slices.Sort(out)
	return out
}

// A database and what uses it move together: the volume, the values and the
// history go along, and only what needs the database stops.
func TestMoveServices(t *testing.T) {
	t.Parallel()
	h, db, web, mailer, worker := moveShop(t)
	volume, was := h.spec(db, 2).Mounts, h.spec(web, 1).Env
	dry := allThree
	dry.DryRun = true
	if plan, err := h.c.MoveServices(h.ctx, testSystem, db.Env(), dry); err != nil || len(plan.Services) != 3 || plan.Move != nil {
		t.Fatalf("dry run = %+v, %v", plan, err)
	}
	if got := servicesIn(t, h, clubProduction); len(got) != 0 {
		t.Fatalf("the dry run moved %v", got)
	}

	m := h.moveServices(db.Env(), allThree)
	if m.Status != apitypes.MoveSucceeded || m.HeldFrom == nil || m.HeldTo == nil {
		t.Fatalf("move = %+v", m)
	}
	if got := servicesIn(t, h, clubProduction); !slices.Equal(got, []string{"mailer", "tickets-db", "web"}) {
		t.Fatalf("club has %v", got)
	}
	if got := servicesIn(t, h, db.Env()); !slices.Equal(got, []string{"worker"}) {
		t.Fatalf("shop has %v", got)
	}
	guest := only(apitypes.Project{ID: h.clubEnv().project.ID})
	if o, err := h.c.Overview(h.ctx, guest, "club"); err != nil || o.Environments[0].ServiceMove == nil || o.Environments[0].ServiceMove.ID != m.ID || o.Environments[0].ServiceMove.Project != "" {
		t.Fatalf("who sees only club gets %+v, %v", o.Environments, err)
	}
	newDB, newWeb, newMailer := in(clubProduction, "tickets-db"), in(clubProduction, "web"), in(clubProduction, "mailer")
	h.waitRunning(h.ctr(worker, 1), h.ctr(newDB, 3), h.ctr(newWeb, 2), h.ctr(newMailer, 2))
	for _, id := range []string{h.containerID(newDB, 3), h.containerID(newWeb, 2), h.containerID(newMailer, 2)} {
		eventually(t, "the moved services' logs to be followed", func() bool { return h.followed(id) })
	}
	if s := h.spec(newDB, 3); !slices.Equal(s.Mounts, volume) || !slices.Equal(s.Aliases, []string{"tickets-db"}) {
		t.Fatalf("the database runs with %+v", s)
	}
	s := h.spec(newWeb, 2)
	if want := strings.ReplaceAll(was["DATABASE_URL"], "@db:", "@tickets-db:"); s.Env["DATABASE_URL"] != want || s.Env["REGION"] != "oslo" || s.Env["MODE"] != "own" ||
		s.Env["DOCK_PROJECT"] != "club" || s.Network == h.spec(worker, 1).Network {
		t.Fatalf("web runs with %+v, had %v", s, was)
	}
	if v := h.revealed(newWeb); v["DATABASE_URL"] != "${{tickets-db.DATABASE_URL}}?region=oslo" || v["REGION"] != "oslo" || v["DB"] != "${{tickets-db.DATABASE_URL}}" {
		t.Errorf("web's variables = %v", v)
	}
	if v := h.revealed(worker); v["DB"] != "none" {
		t.Errorf("worker's variables = %v", v)
	}

	_, err := h.c.GetService(h.ctx, testSystem, db)
	wantCode(t, "the old place", err, apitypes.CodeNotFound)
	if !strings.Contains(err.Error(), `"tickets-db" in club/production`) {
		t.Errorf("the old place doesn't say where it went: %v", err)
	}
	if got := h.targets(newDB); !slices.Contains(got, "shop/production/db") || !slices.Contains(got, "club/production/tickets-db") {
		t.Errorf("its activity = %v", got)
	}

	// It deploys there as any other does, and back again it moves too.
	h.redeploy(newWeb)
	back := h.moveServices(clubProduction, apitypes.MoveServicesRequest{Project: "shop", Environment: "production", Services: []apitypes.ServiceToMove{
		{Service: "tickets-db", Name: "db"}, {Service: "web"}, {Service: "mailer"},
	}})
	if back.Status != apitypes.MoveSucceeded {
		t.Fatalf("moving back = %+v", back)
	}
	if env := h.spec(web, 4).Env; env["DATABASE_URL"] != was["DATABASE_URL"] || h.spec(mailer, 3).Env["REGION"] != "oslo" {
		t.Errorf("web runs with %v", env)
	}
}

// A failure at any step leaves everything as it was, and so does a daemon
// that dies there. Once they are handed over, the move finishes.
func TestMoveServicesAllOrNothing(t *testing.T) {
	t.Parallel()
	for _, step := range []apitypes.MoveStep{apitypes.MovePrepare, apitypes.MoveStop, apitypes.MoveStart, apitypes.MoveSwitch, apitypes.MoveCleanup} {
		for _, how := range []string{"fails", "crashes"} {
			if step == apitypes.MoveCleanup && how == "fails" {
				continue
			}
			t.Run(string(step)+" "+how, func(t *testing.T) {
				t.Parallel()
				h, db, web, mailer, worker := moveShop(t)
				vars := h.revealed(web)
				reached, stuck := make(chan struct{}), make(chan struct{})
				h.c.moves.hook = func(_ int64, s apitypes.MoveStep) {
					switch {
					case s != step:
					case how == "crashes":
						close(reached)
						<-stuck
					case step == apitypes.MoveStop:
						h.rt.FailStop(errors.New("no"))
					case step == apitypes.MoveSwitch:
						h.set(db.Env(), "web", map[string]string{"MODE": "changed"}, false)
						if _, err := h.store.DB.ExecContext(h.ctx, "UPDATE variables SET value = pending_value, pending = '', pending_value = NULL WHERE key = 'MODE' AND pending = 'set'"); err != nil {
							t.Error(err)
						}
					default:
						h.rt.FailHealthCheck(func(s node.ContainerSpec) error {
							if s.Env["DOCK_PROJECT"] == "club" {
								return errors.New("no")
							}
							return nil
						})
					}
				}
				if _, err := h.c.MoveServices(h.ctx, testSystem, db.Env(), allThree); err != nil {
					t.Fatal(err)
				}
				if how == "crashes" {
					<-reached
					h.crash()
					t.Cleanup(func() { close(stuck) })
				} else if step == apitypes.MoveStop {
					eventually(t, "the move to go back", func() bool {
						m, err := h.c.ServiceMoveStatus(h.ctx, testSystem, db.Env())
						return err == nil && m.Status == apitypes.MoveRollingBack
					})
					h.rt.FailStop(nil)
				}
				m := h.waitServices(db.Env())
				if step == apitypes.MoveCleanup {
					if m.Status != apitypes.MoveSucceeded {
						t.Fatalf("move = %+v", m)
					}
					h.waitRunning(h.ctr(worker, 1), h.ctr(in(clubProduction, "tickets-db"), 3), h.ctr(in(clubProduction, "web"), 2), h.ctr(in(clubProduction, "mailer"), 2))
					return
				}
				if m.Status != apitypes.MoveFailed || m.Error == "" {
					t.Fatalf("move = %+v", m)
				}
				if got := servicesIn(t, h, db.Env()); !slices.Equal(got, []string{"db", "mailer", "web", "worker"}) {
					t.Fatalf("shop has %v", got)
				}
				h.waitRunning(h.ctr(db, 2), h.ctr(web, 1), h.ctr(mailer, 1), h.ctr(worker, 1))
				if step == apitypes.MoveSwitch && how == "fails" {
					vars["MODE"] = "changed"
				}
				if got := h.revealed(web); got["DATABASE_URL"] != vars["DATABASE_URL"] || got["MODE"] != vars["MODE"] {
					t.Errorf("web's variables = %v, want %v", got, vars)
				}
				h.rt.FailHealthCheck(nil)
				h.c.moves.hook = nil
				if m := h.moveServices(db.Env(), allThree); m.Status != apitypes.MoveSucceeded {
					t.Errorf("moving again = %+v", m)
				}
			})
		}
	}
}

// A use that would break has to be accepted, and what loses it keeps the
// value it had.
func TestMoveServicesThatBreakAUse(t *testing.T) {
	t.Parallel()
	h, db, _, _, _ := moveShop(t)
	broken := alone("web")
	broken.Break = []apitypes.ServiceUse{{Service: "web", Uses: "db"}}
	_, err := h.c.MoveServices(h.ctx, testSystem, db.Env(), broken)
	wantCode(t, "a use that wasn't accepted", err, apitypes.CodeConflict)
	broken.Break = append(broken.Break, apitypes.ServiceUse{Service: "shared", Uses: "db"})
	if m := h.moveServices(db.Env(), broken); m.Status != apitypes.MoveSucceeded {
		t.Fatalf("web anyway = %+v", m)
	}
	if v := h.revealed(in(clubProduction, "web"))["DATABASE_URL"]; !strings.Contains(v, "@db:5432") || strings.Contains(v, "${{") {
		t.Errorf("web lost the value it had: %s", v)
	}
}

// A release from before the move comes back with its image, and with
// today's name, network and variables.
func TestRollBackToBeforeAMove(t *testing.T) {
	t.Parallel()
	h, db, web, _, _ := moveShop(t)
	image := h.spec(web, 1).Image
	h.deploy(web, "web:2")
	if m := h.moveServices(db.Env(), allThree); m.Status != apitypes.MoveSucceeded {
		t.Fatalf("move = %+v", m)
	}
	moved := in(clubProduction, "web")
	h.deploy(moved, "web:3")
	r, err := h.c.Rollback(h.ctx, testSystem, moved, 1)
	if err != nil {
		t.Fatal(err)
	}
	h.wait(moved, r.Number)
	if s := h.spec(moved, r.Number); s.Image != image || s.Env["DOCK_PROJECT"] != "club" || !strings.Contains(s.Env["DATABASE_URL"], "@tickets-db:5432") || s.Network != h.spec(in(clubProduction, "tickets-db"), 3).Network {
		t.Fatalf("rolled back to %+v", s)
	}

	h.setVars(moved, map[string]string{"MODE": "club"})
	back := apitypes.MoveServicesRequest{Project: "shop", Environment: "production", Services: []apitypes.ServiceToMove{{Service: "tickets-db", Name: "db"}, {Service: "web"}, {Service: "mailer"}}}
	if m := h.moveServices(clubProduction, back); m.Status != apitypes.MoveSucceeded {
		t.Fatalf("moving back = %+v", m)
	}
	if r, err = h.c.Rollback(h.ctx, testSystem, web, 1); err != nil {
		t.Fatalf("to before both moves: %v", err)
	}
	h.wait(web, r.Number)
	if s := h.spec(web, r.Number); s.Image != image || s.Env["MODE"] != "club" || !strings.Contains(s.Env["DATABASE_URL"], "@db:5432") {
		t.Errorf("rolled back to before both moves, to %+v", s)
	}
}

// Who sees one of the projects isn't told what the other is called.
func TestAMoveKeepsTheOtherProjectsName(t *testing.T) {
	t.Parallel()
	h, db, _, _, _ := moveShop(t)
	shop, err := h.c.loadEnv(h.ctx, 1, db.Env())
	if err != nil {
		t.Fatal(err)
	}
	club, move := h.clubEnv(), alone("mailer")
	h.rt.FailHealthCheck(func(s node.ContainerSpec) error {
		if s.Env["DOCK_PROJECT"] == "club" {
			return errors.New("no route to club/production/mailer")
		}
		return nil
	})
	if m := h.moveServices(db.Env(), move); m.Status != apitypes.MoveFailed {
		t.Fatalf("move = %+v", m)
	}
	h.rt.FailHealthCheck(nil)
	leaves := Actor{Kind: "token", OrgID: 1, ProjectID: shop.project.ID, Scope: apitypes.ScopeAdmin}
	if m, err := h.c.ServiceMoveStatus(h.ctx, leaves, db.Env()); err != nil || m.Services[0].Error == "" || strings.Contains(m.Services[0].Error+m.Error, "club") {
		t.Errorf("the failed move names the other project: %+v, %v", m, err)
	}
	if m := h.moveServices(db.Env(), move); m.Status != apitypes.MoveSucceeded {
		t.Fatalf("move = %+v", m)
	}
	for _, side := range []struct {
		es    envScope
		other string
	}{{shop, "club"}, {club, "shop"}} {
		a := Actor{Kind: "token", OrgID: 1, ProjectID: side.es.project.ID, Scope: apitypes.ScopeAdmin}
		var events []apitypes.AuditEvent
		eventually(t, side.es.String()+"'s activity", func() bool {
			var err error
			events, err = h.c.ListAudit(h.ctx, a, AuditFilter{Action: "service."})
			return err == nil && len(events) > 0
		})
		for _, e := range events {
			if strings.Contains(e.Summary, side.other+"/") {
				t.Errorf("%s's activity names the other project: %s", side.es, e.Summary)
			}
		}
		m, err := h.c.ServiceMoveStatus(h.ctx, a, EnvRef{side.es.project.Name, "production"})
		if err != nil || m.Project != "" && m.ToProject != "" {
			t.Errorf("%s's move names both projects: %+v, %v", side.es, m, err)
		} else if s := m.Services[0]; (s.Service == "") != (m.Project == "") || (s.Name == "") != (m.ToProject == "") {
			t.Errorf("%s's move names the service in the other project: %+v", side.es, s)
		}
	}
	rels, err := h.c.ListReleases(h.ctx, testSystem, in(clubProduction, "mailer"), 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rels {
		if strings.Contains(r.Error, "club") {
			t.Errorf("release %d names the project: %s", r.Number, r.Error)
		}
	}
}

// What ran with the other project's variables, in a move that failed, shows
// their names and values to nobody.
func TestAFailedMoveKeepsTheOtherProjectsSecrets(t *testing.T) {
	t.Parallel()
	h, db, _, mailer, _ := moveShop(t)
	const secret = "sk_live_club_secret_value"
	h.set(clubProduction, "", map[string]string{"CLUB_KEY": secret}, true)
	started := make(chan node.ContainerSpec, 1)
	h.rt.FailHealthCheck(func(s node.ContainerSpec) error {
		if s.Env["DOCK_PROJECT"] == "club" {
			started <- s
		}
		return nil
	})
	h.c.moves.hook = func(_ int64, s apitypes.MoveStep) {
		if s == apitypes.MoveSwitch {
			spec := <-started
			h.rt.AddLogs(spec.Name, "starting with "+spec.Env["CLUB_KEY"])
			if _, err := h.store.DB.ExecContext(h.ctx, "UPDATE services SET memory_mb = 777 WHERE name = 'mailer'"); err != nil {
				t.Error(err)
			}
		}
	}
	if m := h.moveServices(db.Env(), alone("mailer")); m.Status != apitypes.MoveFailed {
		t.Fatalf("move = %+v", m)
	}
	shop, err := h.c.loadEnv(h.ctx, 1, db.Env())
	if err != nil {
		t.Fatal(err)
	}
	a := Actor{Kind: "token", OrgID: 1, ProjectID: shop.project.ID, Scope: apitypes.ScopeAdmin}
	logs, err := h.readLogs(a, mailer, LogQuery{Release: 2})
	if got := strings.Join(logs, "\n"); err != nil || !strings.Contains(got, "starting with") || strings.Contains(got, secret) {
		t.Errorf("logs = %q, %v", got, err)
	}
	if r, err := h.c.GetRelease(h.ctx, a, mailer, 2); err != nil || len(r.Config.VariableKeys) != 0 {
		t.Errorf("release 2 tells the variables %v, %v", r.Config.VariableKeys, err)
	}
	h.rt.FailHealthCheck(nil)
	h.c.moves.hook = nil
	if m := h.moveServices(db.Env(), alone("mailer")); m.Status != apitypes.MoveSucceeded {
		t.Fatalf("move = %+v", m)
	}
	if r, err := h.c.GetRelease(h.ctx, testSystem, in(clubProduction, "mailer"), 3); err != nil || !slices.Contains(r.Config.VariableKeys, "CLUB_KEY") {
		t.Errorf("release 3, which moved, tells the variables %v, %v", r.Config.VariableKeys, err)
	}
}

// A move isn't over while an old container still runs, and says why.
func TestAMoveRemovesTheOldContainer(t *testing.T) {
	t.Parallel()
	h, db, _, mailer, _ := moveShop(t)
	old, tries := h.ctr(mailer, 1), 0
	h.c.moves.holdUnit = time.Millisecond
	h.c.moves.hook = func(_ int64, s apitypes.MoveStep) {
		if s != apitypes.MoveCleanup {
			return
		}
		switch tries++; tries {
		case 1:
			h.rt.FailStop(errors.New("device is busy"))
		case 2:
			h.rt.FailStop(nil)
			m, err := h.c.ServiceMoveStatus(h.ctx, testSystem, db.Env())
			if err != nil || m.Status != apitypes.MoveRunning || !strings.Contains(m.Error, "device is busy") {
				t.Errorf("while it tries again: %+v, %v", m, err)
			}
		}
	}
	if m := h.moveServices(db.Env(), alone("mailer")); m.Status != apitypes.MoveSucceeded || m.Error != "" || tries != 2 {
		t.Fatalf("after %d tries, move = %+v", tries, m)
	}
	if _, runs := h.rt.Spec(old); runs {
		t.Error("the old container is still there")
	}
}

// The old container serves until requests are sent to the new one.
func TestAMoveSendsRequestsBeforeItRemoves(t *testing.T) {
	t.Parallel()
	h, db, _, mailer, _ := moveShop(t)
	old, tries := h.ctr(mailer, 1), 0
	h.c.moves.holdUnit = time.Millisecond
	h.c.moves.hook = func(_ int64, s apitypes.MoveStep) {
		switch s {
		case apitypes.MoveSwitch:
			h.rt.FailApplyRoutes(errors.New("caddy is away"))
		case apitypes.MoveCleanup:
			if tries++; tries < 2 {
				return
			}
			h.rt.FailApplyRoutes(nil)
			if _, runs := h.rt.Spec(old); !runs {
				t.Error("the old container is gone while requests still go to it")
			}
			if m, err := h.c.ServiceMoveStatus(h.ctx, testSystem, db.Env()); err != nil || !strings.Contains(m.Error, "caddy is away") {
				t.Errorf("while it tries again: %+v, %v", m, err)
			}
		default:
		}
	}
	if m := h.moveServices(db.Env(), alone("mailer")); m.Status != apitypes.MoveSucceeded || tries != 2 {
		t.Fatalf("after %d tries, move = %+v", tries, m)
	}
}

// What was looked up in the old project before the move doesn't show what
// the service has in the new one, and a deploy that is canceled while it
// waits for the move puts nothing back there.
func TestTheOldProjectAfterAMove(t *testing.T) {
	t.Parallel()
	h, db, _, mailer, _ := moveShop(t)
	stale, err := h.c.loadService(h.ctx, 1, mailer)
	if err != nil {
		t.Fatal(err)
	}
	idle := h.service("idle", apitypes.CreateServiceRequest{})
	h.set(db.Env(), "idle", map[string]string{"X": "before"}, true)
	h.c.moves.hook = func(_ int64, s apitypes.MoveStep) {
		switch s {
		case apitypes.MovePrepare:
			if _, err := h.c.SetVariables(h.ctx, testSystem, db.Env(), apitypes.SetVariablesRequest{Service: "idle", Unset: []string{"X"}}); err != nil {
				t.Error(err)
			}
			if _, err := h.c.DeployImage(h.ctx, testSystem, idle, apitypes.DeployImageRequest{Image: "idle:1"}); err != nil {
				t.Error(err)
			}
		case apitypes.MoveCleanup:
			there := in(clubProduction, "idle")
			if _, err := h.c.CancelRelease(h.ctx, testSystem, there, 1); err != nil {
				t.Error(err)
			}
			if r := h.wait(there, 1); r.Status != apitypes.ReleaseCanceled {
				t.Errorf("the canceled deploy is %s", r.Status)
			}
		default:
		}
	}
	all := allThree
	all.Services = append(slices.Clone(all.Services), apitypes.ServiceToMove{Service: "idle"})
	if m := h.moveServices(db.Env(), all); m.Status != apitypes.MoveSucceeded {
		t.Fatalf("move = %+v", m)
	}
	vars, err := h.store.ListVariables(h.ctx, stale.env.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range vars {
		if v.Key == "X" {
			t.Error("the canceled deploy put a variable back in the old project")
		}
	}
	rel, err := h.store.GetActiveRelease(h.ctx, stale.svc.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = h.c.logRedactor(h.ctx, testSystem, stale.envScope, rel)
	wantCode(t, "logs looked up before the move", err, apitypes.CodeConflict)
}

// A move that can't end doesn't keep another one from ending, once Dock
// starts again with both.
func TestMovesResumeByThemselves(t *testing.T) {
	t.Parallel()
	h, db, _, _, _ := moveShop(t)
	h.c.moves.hook = func(_ int64, s apitypes.MoveStep) {
		if s == apitypes.MovePrepare {
			h.rt.FailStop(errors.New("device is busy"))
		}
	}
	h.rt.FailHealthCheck(func(s node.ContainerSpec) error {
		if s.Env["DOCK_PROJECT"] == "club" {
			return errors.New("not healthy")
		}
		return nil
	})
	if _, err := h.c.MoveServices(h.ctx, testSystem, db.Env(), alone("mailer")); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the first move to go back", func() bool {
		m, err := h.c.ServiceMoveStatus(h.ctx, testSystem, db.Env())
		return err == nil && m.Status == apitypes.MoveRollingBack
	})
	for _, project := range []string{"docs", "blog"} {
		if _, err := h.c.CreateProject(h.ctx, testSystem, apitypes.CreateProjectRequest{Name: project}); err != nil {
			t.Fatal(err)
		}
	}
	blog := EnvRef{"blog", "production"}
	h.stoppedAtCleanup(EnvRef{"docs", "production"}, blog, "site")

	h.restart()
	if m := h.waitServices(blog); m.Status != apitypes.MoveSucceeded {
		t.Errorf("the second move = %+v", m)
	}
	if m, err := h.c.ServiceMoveStatus(h.ctx, testSystem, db.Env()); err != nil || m.Status != apitypes.MoveRollingBack {
		t.Errorf("the first move = %+v, %v", m, err)
	}
	h.rt.FailStop(nil)
}

// stoppedAtCleanup leaves a move of a service that never ran as Dock does
// when it stops right after the switch.
func (h *harness) stoppedAtCleanup(from, to EnvRef, service string) {
	h.t.Helper()
	if _, err := h.c.CreateService(h.ctx, testSystem, to, apitypes.CreateServiceRequest{Name: service}); err != nil {
		h.t.Fatal(err)
	}
	was, err := h.c.loadEnv(h.ctx, 1, from)
	if err != nil {
		h.t.Fatal(err)
	}
	ss, err := h.c.loadService(h.ctx, 1, in(to, service))
	if err != nil {
		h.t.Fatal(err)
	}
	m, err := h.store.CreateServiceMove(h.ctx, store.CreateServiceMoveParams{EnvironmentID: was.env.ID, ToEnvironmentID: &ss.env.ID, ServerID: ss.env.ServerID, StartedAt: now()})
	if err != nil {
		h.t.Fatal(err)
	}
	if err := errors.Join(
		h.store.AddServiceMoveService(h.ctx, store.AddServiceMoveServiceParams{MoveID: m.ID, ServiceID: ss.svc.ID, Name: service, NewName: service}),
		h.store.SetEnvironmentMoveStep(h.ctx, store.SetEnvironmentMoveStepParams{Step: string(apitypes.MoveCleanup), ID: m.ID}),
	); err != nil {
		h.t.Fatal(err)
	}
}

// While services move, the environments stay where they are, and what
// isn't part of the move goes on. What was looked up before it doesn't
// write to the old place after it.
func TestDuringAMoveOfServices(t *testing.T) {
	t.Parallel()
	h, db, web, _, worker := moveShop(t)
	stale, err := h.c.loadService(h.ctx, 1, web)
	if err != nil {
		t.Fatal(err)
	}
	idle := h.service("idle", apitypes.CreateServiceRequest{})
	h.set(db.Env(), "idle", map[string]string{"X": "before"}, true)
	var late apitypes.Release
	h.c.moves.hook = func(_ int64, s apitypes.MoveStep) {
		if s != apitypes.MoveStart {
			return
		}
		if _, err := h.c.SetVariables(h.ctx, testSystem, db.Env(), apitypes.SetVariablesRequest{Service: "idle", Unset: []string{"X"}}); err != nil {
			t.Error(err)
		}
		if late, err = h.c.DeployImage(h.ctx, testSystem, idle, apitypes.DeployImageRequest{Image: "idle:1"}); err != nil {
			t.Errorf("a deploy of one that doesn't run: %v", err)
		}
		h.set(db.Env(), "web", map[string]string{"REGION": "bergen"}, false)
		if _, err := h.runCmd(testSystem, worker, apitypes.RunCommandRequest{Command: "true"}); err != nil {
			t.Errorf("a command in a service that stays: %v", err)
		}
		if _, err := h.runCmd(testSystem, web, apitypes.RunCommandRequest{Command: "true"}); CodeOf(err) != apitypes.CodeConflict {
			t.Errorf("a command in a service that moves: %v", err)
		}
		if _, err := h.c.ArchiveProject(h.ctx, testSystem, "club"); err == nil {
			t.Error("archived the project they go to")
		}
		srv, err := h.store.GetServer(h.ctx, h.c.localID)
		if err != nil {
			t.Error(err)
		}
		err = h.store.Tx(h.ctx, func(q *store.Queries) error {
			return h.c.createMove(h.ctx, q, &movePart{es: h.clubEnv()}, srv, srv, moveOpts{by: "test"})
		})
		if CodeOf(err) != apitypes.CodeConflict {
			t.Errorf("a move of the environment they go to: %v", err)
		}
	}
	all := allThree
	all.Services = append(slices.Clone(all.Services), apitypes.ServiceToMove{Service: "idle"})
	if m := h.moveServices(db.Env(), all); m.Status != apitypes.MoveSucceeded {
		t.Fatalf("move = %+v", m)
	}
	h.c.moves.hook = nil
	if r := h.wait(in(clubProduction, "idle"), late.Number); r.Status != apitypes.ReleaseFailed || !strings.Contains(r.Error, "moved to another project") {
		t.Errorf("the deploy that waited is %s: %s", r.Status, r.Error)
	}
	if env := h.spec(in(clubProduction, "web"), 2).Env; env["REGION"] != "oslo" {
		t.Errorf("web runs with a staged value: %s", env["REGION"])
	}
	if _, set := h.revealed(in(clubProduction, "idle"))["X"]; set {
		t.Error("the deploy that failed there put a variable back")
	}
	if r := h.redeploy(in(clubProduction, "mailer")); r.Status != apitypes.ReleaseActive {
		t.Errorf("the next deploy there is %s: %s", r.Status, r.Error)
	}
	_, err = h.c.startRelease(h.ctx, testSystem, stale, releaseSpec{source: apitypes.SourceConfig})
	wantCode(t, "a deploy that began before the move", err, apitypes.CodeConflict)
	wantCode(t, "a backup that began before the move", h.c.claimWhere(h.ctx, stale, 0, nil, "back it up"), apitypes.CodeConflict)
}

// A reference to a service that moves is noticed when it comes in during the
// move.
func TestALateReferenceToAServiceThatMoves(t *testing.T) {
	t.Parallel()
	h, db, _, _, _ := moveShop(t)
	for _, val := range []string{"${{mailer.DOCK_PRIVATE_DOMAIN}}", "http://mailer:3000"} {
		h.c.moves.hook = func(_ int64, s apitypes.MoveStep) {
			if s == apitypes.MoveSwitch {
				h.set(db.Env(), "worker", map[string]string{"LATE": val}, false)
			}
		}
		if m := h.moveServices(db.Env(), alone("mailer")); m.Status != apitypes.MoveFailed || !strings.Contains(m.Error, "reference to mailer") {
			t.Errorf("with %s, move = %+v", val, m)
		}
		if _, err := h.c.DiscardChanges(h.ctx, testSystem, db.Env(), apitypes.DiscardChangesRequest{}); err != nil {
			t.Fatal(err)
		}
	}
}

// A push that comes in while its service moves deploys where it went.
func TestPushDuringAMove(t *testing.T) {
	t.Parallel()
	for name, number := range map[string]int64{"that runs": 3, "that never ran": 1} {
		t.Run("to a service "+name, func(t *testing.T) {
			t.Parallel()
			h, _ := gitHarness(t)
			web := h.service("web", apitypes.CreateServiceRequest{})
			k := h.connect(web, apitypes.GitConnectRequest{Repo: "acme/shop", Branch: "main"})
			if number > 1 {
				h.deploy(web, "web:1")
			}
			h.club()
			h.c.moves.hook = func(_ int64, s apitypes.MoveStep) {
				if s != apitypes.MoveSwitch {
					return
				}
				if msg, err := h.push(k, pushBody("refs/heads/main", shaA)); err != nil || !strings.Contains(msg, "queued") {
					t.Errorf("push: %q, %v", msg, err)
				}
			}
			if m := h.moveServices(web.Env(), alone("web")); m.Status != apitypes.MoveSucceeded {
				t.Fatalf("move = %+v", m)
			}
			there := in(clubProduction, "web")
			h.waitReleases(there, int(number))
			if r := h.wait(there, number); r.Status != apitypes.ReleaseActive || r.Commit == nil || r.Commit.SHA != shaA {
				t.Errorf("release %d = %+v", number, r)
			}
		})
	}
}

// A deploy asked for in the old environment is no approval for a lock where
// the service goes: it waits there like a push.
func TestApprovedDeployDuringAMove(t *testing.T) {
	t.Parallel()
	h, _ := gitHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	h.connect(web, apitypes.GitConnectRequest{Repo: "acme/shop", Branch: "main"})
	h.deploy(web, "web:1")
	h.club()
	if _, err := h.c.LockEnvironment(h.ctx, testSystem, clubProduction, apitypes.LockEnvironmentRequest{People: true}); err != nil {
		t.Fatal(err)
	}
	was := h.scope(web)
	h.c.moves.hook = func(_ int64, s apitypes.MoveStep) {
		if s != apitypes.MoveSwitch {
			return
		}
		if _, err := h.c.GitDeploy(h.ctx, testSystem, web, apitypes.GitDeployRequest{}); err != nil {
			t.Errorf("git deploy: %v", err)
		}
	}
	if m := h.moveServices(web.Env(), alone("web")); m.Status != apitypes.MoveSucceeded {
		t.Fatalf("move = %+v", m)
	}
	there := in(clubProduction, "web")
	eventually(t, "a request there", func() bool {
		reqs, err := h.c.ListRequests(h.ctx, testSystem, RequestFilter{})
		return err == nil && len(reqs) == 1 && reqs[0].Project == "club"
	})
	if rels, err := h.c.ListReleases(h.ctx, testSystem, there, 10); err != nil || len(rels) != 2 {
		t.Errorf("releases = %+v, %v", rels, err)
	}
	conn, err := h.store.GetGitConnectionByService(h.ctx, was.svc.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.c.queueApproved(h.ctx, was, store.SetGitPendingParams{PendingSha: shaA, ID: conn.ID}, "queued"); CodeOf(err) != apitypes.CodeConflict {
		t.Errorf("one that began before the move ended: %v", err)
	}
}

// A stopped service whose volume the server won't give it there stays, like
// one that runs.
func TestMoveServiceWithAForeignVolume(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	files := h.service("files", apitypes.CreateServiceRequest{Port: 8080})
	if _, err := h.c.AddVolume(h.ctx, testSystem, files, apitypes.AddVolumeRequest{Name: "files", MountPath: "/files"}); err != nil {
		t.Fatal(err)
	}
	ss := h.scope(files)
	vols, err := h.store.ListVolumes(h.ctx, ss.svc.ID)
	if err != nil || len(vols) != 1 {
		t.Fatal(vols, err)
	}
	labels := h.c.labels(ss, 0)
	labels.ControlPlane = ""
	if err := h.rt.EnsureVolume(h.ctx, vols[0].DockerName, labels); err != nil {
		t.Fatal(err)
	}
	h.deploy(files, "files:1")
	h.club()
	if _, err := h.c.StopService(h.ctx, testSystem, files); err != nil {
		t.Fatal(err)
	}
	if m := h.moveServices(files.Env(), alone("files")); m.Status != apitypes.MoveFailed || !strings.Contains(m.Error, "give files its volume files") {
		t.Fatalf("move = %+v", m)
	}
	r, err := h.c.StartService(h.ctx, testSystem, files)
	if err != nil {
		t.Fatal(err)
	}
	if got := h.wait(files, r.Number); got.Status != apitypes.ReleaseActive {
		t.Errorf("started again: %+v", got)
	}
}

// The project they left can go. What they were there stays known.
func TestDeleteTheEmptiedProject(t *testing.T) {
	t.Parallel()
	h, db, _, _, worker := moveShop(t)
	idle := h.volumeService("idle")
	h.deploy(idle, "idle:1")
	if _, err := h.c.StopService(h.ctx, testSystem, idle); err != nil {
		t.Fatal(err)
	}
	all := allThree
	all.Services = append(slices.Clone(all.Services), apitypes.ServiceToMove{Service: worker.Service}, apitypes.ServiceToMove{Service: "idle"})
	if m := h.moveServices(db.Env(), all); m.Status != apitypes.MoveSucceeded {
		t.Fatalf("move = %+v", m)
	}
	if _, err := h.c.ArchiveProject(h.ctx, testSystem, "shop"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.DeleteProject(h.ctx, testSystem, "shop", apitypes.DeleteProjectRequest{Confirm: "shop"}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the project to go", func() bool {
		_, err := h.c.GetProject(h.ctx, testSystem, "shop")
		return CodeOf(err) == apitypes.CodeNotFound
	})
	there := in(clubProduction, "web")
	h.deploy(there, "web:2")
	r, err := h.c.Rollback(h.ctx, testSystem, there, 1)
	if err != nil {
		t.Fatal(err)
	}
	h.wait(there, r.Number)
	if s := h.spec(there, r.Number); !strings.Contains(s.Env["DATABASE_URL"], "@tickets-db:5432") {
		t.Errorf("rolled back to %s", s.Env["DATABASE_URL"])
	}
	if r, err = h.c.StartService(h.ctx, testSystem, in(clubProduction, "idle")); err != nil {
		t.Fatal(err)
	}
	if got := h.wait(in(clubProduction, "idle"), r.Number); got.Status != apitypes.ReleaseActive {
		t.Errorf("the stopped one starts there as %s: %s", got.Status, got.Error)
	}
}

// Database settings changed while a database moves go along.
func TestDatabaseSettingsDuringAMove(t *testing.T) {
	t.Parallel()
	h, db, _, _, _ := moveShop(t)
	variable := "worker.DB"
	h.c.moves.hook = func(_ int64, s apitypes.MoveStep) {
		if s != apitypes.MoveStart {
			return
		}
		if _, err := h.c.UpdateDatabaseSettings(h.ctx, testSystem, db, apitypes.UpdateDatabaseSettingsRequest{DatabaseURLVariable: &variable}); err != nil {
			t.Error(err)
		}
	}
	req := allThree
	req.Services = []apitypes.ServiceToMove{{Service: "db"}, {Service: "web", Name: "site"}, {Service: "mailer"}}
	if m := h.moveServices(db.Env(), req); m.Status != apitypes.MoveFailed || !strings.Contains(m.Error, "only one of them moves") {
		t.Errorf("with a variable of one that stays, move = %+v", m)
	}
	variable = "web.DATABASE_URL"
	if _, err := h.c.UpdateDatabaseSettings(h.ctx, testSystem, db, apitypes.UpdateDatabaseSettingsRequest{DatabaseURLVariable: &variable}); err != nil {
		t.Fatal(err)
	}
	if m := h.moveServices(db.Env(), req); m.Status != apitypes.MoveSucceeded {
		t.Fatalf("move = %+v", m)
	}
	if s, err := h.c.GetService(h.ctx, testSystem, in(clubProduction, "db")); err != nil || s.DatabaseURLVariable != "site.DATABASE_URL" {
		t.Errorf("its address is in %q, %v", s.DatabaseURLVariable, err)
	}
}

// A service keeps its use of a shared database once the project it goes to
// is connected to it.
func TestMoveServicesWithASharedDatabase(t *testing.T) {
	t.Parallel()
	h := newSharedHarness(t)
	web := h.app("shop")
	own := h.connect(apitypes.ConnectDatabaseRequest{Project: "shop", Service: "web", Variable: "MAIN_URL"})
	h.waitStatus(web, 2, apitypes.ReleaseActive)
	if _, err := h.c.CreateProject(h.ctx, testSystem, apitypes.CreateProjectRequest{Name: "club"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.CreateService(h.ctx, testSystem, clubProduction, apitypes.CreateServiceRequest{Name: "site"}); err != nil {
		t.Fatal(err)
	}
	theirs := h.connect(apitypes.ConnectDatabaseRequest{Project: "club", Service: "site", Data: own.Data, Access: apitypes.DatabaseWrite})
	h.set(web.Env(), "", map[string]string{"MAIN_HOST": "main", "MAIN_ALL": "${{" + own.Name + ".DATABASE_URL}}"}, false)
	h.setVars(web, map[string]string{"MAIN_HOST": "none"})
	if m := h.moveServices(web.Env(), alone("web")); m.Status != apitypes.MoveSucceeded {
		t.Fatalf("move = %+v", m)
	}
	if v := h.revealed(in(clubProduction, "web"))["MAIN_URL"]; !strings.Contains(v, "${{"+theirs.Name+".") {
		t.Errorf("MAIN_URL = %s", v)
	}
}

// A database that archives its WAL goes on doing so where it went, with an
// archiver of its own there, which the move starts again until it runs.
func TestMoveADatabaseWithPITR(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	db := h.templateDB("db", apitypes.TemplatePostgres)
	h.baseJobs()
	h.offBoxBackups()
	if _, err := h.c.CreateProject(h.ctx, testSystem, apitypes.CreateProjectRequest{Name: "club"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.SetPITR(h.ctx, testSystem, db, setPITR(true, 7)); err != nil {
		t.Fatal(err)
	}
	h.wait(db, 2)
	h.until("the first base backup", func() bool {
		b, err := h.c.ServiceBackups(h.ctx, testSystem, db)
		return err == nil && b.PITR != nil && b.PITR.BaseBackups == 1
	})
	tried := false
	h.c.moves.holdUnit = time.Millisecond
	h.c.moves.hook = func(_ int64, s apitypes.MoveStep) {
		if s != apitypes.MoveCleanup {
			return
		}
		if tried {
			h.rt.SetSidecarErr(nil)
			return
		}
		tried = true
		h.rt.SetSidecarErr(errors.New("no"))
	}
	if m := h.moveServices(db.Env(), alone("db")); m.Status != apitypes.MoveSucceeded {
		t.Fatalf("move = %+v", m)
	}
	there := in(clubProduction, "db")
	ss, err := h.c.loadService(h.ctx, 1, there)
	if err != nil {
		t.Fatal(err)
	}
	sides := h.rt.Sidecars()
	if side, ok := sides[pitr.ArchiverName(ss.public())]; !ok || len(sides) != 1 || side.Network != ss.public().Network() {
		t.Errorf("archivers = %+v", sides)
	}
	if s := h.spec(there, 3); !strings.Contains(s.Cmd, pitr.ArchiverHost(ss.svc.ID)) {
		t.Errorf("it doesn't archive there: %s", s.Cmd)
	}
	b, err := h.c.ServiceBackups(h.ctx, testSystem, there)
	if err != nil || b.PITR == nil || b.PITR.BaseBackups != 1 {
		t.Errorf("its backups = %+v, %v", b.PITR, err)
	}
}

// Archived before the move is cleaned up, its old archiver goes too.
func TestArchiveADatabaseDuringTheCleanup(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	db := h.templateDB("db", apitypes.TemplatePostgres)
	h.baseJobs()
	h.offBoxBackups()
	h.club()
	if _, err := h.c.SetPITR(h.ctx, testSystem, db, setPITR(true, 7)); err != nil {
		t.Fatal(err)
	}
	h.wait(db, 2)
	h.until("the first base backup", func() bool {
		b, err := h.c.ServiceBackups(h.ctx, testSystem, db)
		return err == nil && b.PITR != nil && b.PITR.BaseBackups == 1
	})
	h.c.moves.hook = func(_ int64, s apitypes.MoveStep) {
		if s != apitypes.MoveCleanup {
			return
		}
		if _, err := h.c.ArchiveService(h.ctx, testSystem, in(clubProduction, "db")); err != nil {
			t.Errorf("archive: %v", err)
		}
	}
	if m := h.moveServices(db.Env(), alone("db")); m.Status != apitypes.MoveSucceeded {
		t.Fatalf("move = %+v", m)
	}
	h.until("the archivers to go", func() bool { return len(h.rt.Sidecars()) == 0 })
}

// A path of a domain works on when only one of its ends moves.
func TestMoveServiceWithAPath(t *testing.T) {
	t.Parallel()
	h, web, api := shopPaths(t)
	h.setPath(api, "/api")
	if _, err := h.c.CreateProject(h.ctx, testSystem, apitypes.CreateProjectRequest{Name: "club"}); err != nil {
		t.Fatal(err)
	}
	dry := alone("api")
	dry.DryRun = true
	plan, err := h.c.MoveServices(h.ctx, testSystem, web.Env(), dry)
	if err != nil || !slices.Equal(plan.Paths, []string{pathHost + "/api"}) {
		t.Fatalf("paths = %v, %v", plan.Paths, err)
	}
	if m := h.moveServices(web.Env(), alone("api")); m.Status != apitypes.MoveSucceeded {
		t.Fatalf("move = %+v", m)
	}
	r, ok := pathRoute(h.rt.Routes(), "/api")
	ss, err := h.c.loadService(h.ctx, 1, in(clubProduction, "api"))
	if err != nil {
		t.Fatal(err)
	}
	rel, err := h.c.releaseByNumber(h.ctx, ss, 2)
	if err != nil {
		t.Fatal(err)
	}
	if !ok || !strings.HasSuffix(r.Upstream, strconv.FormatInt(rel.HostPort, 10)) {
		t.Errorf("/api goes to %+v, want port %d", r, rel.HostPort)
	}
}
