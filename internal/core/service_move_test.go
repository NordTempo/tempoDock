package core

import (
	"errors"
	"reflect"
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

var clubProduction = EnvRef{"club", "production"}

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
	if _, err := h.c.CreateProject(h.ctx, testSystem, apitypes.CreateProjectRequest{Name: "club"}); err != nil {
		t.Fatal(err)
	}
	return h, db, web, mailer, worker
}

var allThree = apitypes.MoveServicesRequest{Project: "club", Environment: "production", Services: []apitypes.ServiceToMove{
	{Service: "db", Name: "tickets-db"}, {Service: "web"}, {Service: "mailer"},
}}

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

func in(env EnvRef, service string) ServiceRef {
	return ServiceRef{env.Project, env.Environment, service}
}

// A database and what uses it move together: the volume, the values and the
// history go along, and only what needs the database stops.
func TestMoveServices(t *testing.T) {
	t.Parallel()
	h, db, web, mailer, worker := moveShop(t)
	volume, was := h.spec(db, 2).Mounts, h.spec(web, 1).Env
	dry := allThree
	dry.DryRun = true
	plan, err := h.c.MoveServices(h.ctx, testSystem, db.Env(), dry)
	if err != nil {
		t.Fatal(err)
	}
	how := map[string]apitypes.ServiceMoveHow{}
	for _, s := range plan.Services {
		how[s.Service] = s.How
	}
	if how["db"] != apitypes.MovesStopped || how["web"] != apitypes.MovesWaiting || how["mailer"] != apitypes.MovesBeside ||
		len(plan.Blocks) != 0 || len(plan.Breaks) != 0 || len(plan.ByHand) != 0 || !slices.Equal(plan.Copies, []string{"DB", "MODE", "REGION"}) || plan.Move != nil {
		t.Fatalf("dry run = %+v", plan)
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
	to, err := h.c.envFor(h.ctx, testSystem, clubProduction, apitypes.ScopeRead, "testing")
	if err != nil {
		t.Fatal(err)
	}
	guest := Actor{Kind: "token", Name: "guest", OrgID: to.project.OrgID, ProjectID: to.project.ID, Scope: apitypes.ScopeRead}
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

	_, err = h.c.GetService(h.ctx, testSystem, db)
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

// What would lose what it uses is told first, and moves only when asked to
// go on. A name that is taken there, or a deploy that runs, stops the move.
func TestMoveServicesRefusals(t *testing.T) {
	t.Parallel()
	h, db, _, _, _ := moveShop(t)
	h.service("cron", apitypes.CreateServiceRequest{StartCommand: "wait-for db:5432 -- run"})
	one := func(service, name string) apitypes.MoveServicesRequest {
		return apitypes.MoveServicesRequest{Project: "club", Environment: "production", Services: []apitypes.ServiceToMove{{Service: service, Name: name}}}
	}
	_, err := h.c.MoveServices(h.ctx, testSystem, db.Env(), one("db", ""))
	wantCode(t, "a database without what uses it", err, apitypes.CodeConflict)
	if !strings.Contains(err.Error(), "cron uses db (start_command)") {
		t.Errorf("a command that uses it: %v", err)
	}
	dry := one("web", "")
	dry.DryRun = true
	plan, err := h.c.MoveServices(h.ctx, testSystem, db.Env(), dry)
	if err != nil || len(plan.Breaks) == 0 || plan.Breaks[len(plan.Breaks)-1].Along != "db" {
		t.Fatalf("web alone = %+v, %v", plan, err)
	}

	if _, err := h.c.CreateService(h.ctx, testSystem, clubProduction, apitypes.CreateServiceRequest{Name: "mailer"}); err != nil {
		t.Fatal(err)
	}
	_, err = h.c.MoveServices(h.ctx, testSystem, db.Env(), one("mailer", ""))
	wantCode(t, "a name that is taken", err, apitypes.CodeConflict)
	if !strings.Contains(err.Error(), "another name") {
		t.Errorf("a name that is taken: %v", err)
	}
	h.set(db.Env(), "mailer", map[string]string{"STAGED": "1"}, false)
	_, err = h.c.MoveServices(h.ctx, testSystem, db.Env(), one("mailer", "post"))
	wantCode(t, "staged changes", err, apitypes.CodeConflict)
	if _, err := h.c.DiscardChanges(h.ctx, testSystem, db.Env(), apitypes.DiscardChangesRequest{}); err != nil {
		t.Fatal(err)
	}
	if m := h.moveServices(db.Env(), one("mailer", "post")); m.Status != apitypes.MoveSucceeded || m.HeldFrom != nil {
		t.Fatalf("mailer = %+v", m)
	}
	broken := one("web", "")
	broken.Break = []apitypes.ServiceUse{{Service: "web", Uses: "mailer"}}
	_, err = h.c.MoveServices(h.ctx, testSystem, db.Env(), broken)
	wantCode(t, "a use that wasn't accepted", err, apitypes.CodeConflict)
	broken.Break = append(broken.Break, apitypes.ServiceUse{Service: "web", Uses: "db"}, apitypes.ServiceUse{Service: "shared", Uses: "db"})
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

// A service that gets the name of one that moved away isn't the one an old
// release was made for.
func TestRollBackToANameThatMovedAway(t *testing.T) {
	t.Parallel()
	h, db, _, _, worker := moveShop(t)
	h.setVars(worker, map[string]string{"MAIL": "mailer"})
	before := h.redeploy(worker)
	h.setVars(worker, map[string]string{"MAIL": "none"})
	h.redeploy(worker)
	if m := h.moveServices(db.Env(), alone("mailer")); m.Status != apitypes.MoveSucceeded {
		t.Fatalf("move = %+v", m)
	}
	h.minutePasses("services.created_at", "releases.created_at", "service_places.since", "service_places.left_at")
	h.deploy(h.service("mailer", apitypes.CreateServiceRequest{}), "mailer:2")
	r, err := h.c.Rollback(h.ctx, testSystem, worker, before.Number)
	if err != nil {
		t.Fatal(err)
	}
	h.wait(worker, r.Number)
	if s := h.spec(worker, r.Number); s.Env["MAIL"] != "none" {
		t.Errorf("rolled back to %v", s.Env)
	}
}

// clubEnv is where the services go, as the core sees it.
func (h *harness) clubEnv() envScope {
	h.t.Helper()
	es, err := h.c.envFor(h.ctx, testSystem, clubProduction, apitypes.ScopeRead, "testing")
	if err != nil {
		h.t.Fatal(err)
	}
	return es
}

func alone(service string) apitypes.MoveServicesRequest {
	return apitypes.MoveServicesRequest{Project: "club", Environment: "production", Services: []apitypes.ServiceToMove{{Service: service}}}
}

// blocks are the reasons a move can't start yet.
func (h *harness) blocks(env EnvRef, req apitypes.MoveServicesRequest) string {
	h.t.Helper()
	req.DryRun = true
	plan, err := h.c.MoveServices(h.ctx, testSystem, env, req)
	if err != nil {
		h.t.Fatal(err)
	}
	out := make([]string, len(plan.Blocks))
	for i, b := range plan.Blocks {
		out[i] = b.Service + ": " + b.Message
	}
	return strings.Join(out, "\n")
}

// What is going on with a service, or needs it where it is, holds the move
// off, with the reason.
func TestMoveServicesBlocks(t *testing.T) {
	t.Parallel()
	h, db, web, mailer, worker := moveShop(t)
	ss, err := h.c.loadService(h.ctx, 1, mailer)
	if err != nil {
		t.Fatal(err)
	}
	done, err := h.c.beginUpload(ss)
	if err != nil {
		t.Fatal(err)
	}
	if got := h.blocks(db.Env(), alone("mailer")); !strings.Contains(got, "is being uploaded") {
		t.Errorf("during an upload: %q", got)
	}
	done()

	release := h.rt.HoldHealthChecks()
	defer release()
	r, err := h.c.DeployImage(h.ctx, testSystem, mailer, apitypes.DeployImageRequest{Image: "mailer:2"})
	if err != nil {
		t.Fatal(err)
	}
	if got := h.blocks(db.Env(), alone("mailer")); !strings.Contains(got, "is deploying") {
		t.Errorf("during a deploy: %q", got)
	}
	release()
	h.wait(mailer, r.Number)

	h.setVars(worker, map[string]string{"MAILER": "${{mailer.DOCK_PRIVATE_DOMAIN}}"})
	h.wait(worker, 2)
	release = h.rt.HoldHealthChecks()
	defer release()
	h.set(db.Env(), "worker", map[string]string{"MAILER": "none"}, true)
	if got := h.blocks(db.Env(), alone("mailer")); !strings.Contains(got, "a deploy of worker runs") {
		t.Errorf("during a deploy that may put a reference back: %q", got)
	}
	release()
	h.wait(worker, 3)

	if _, err := h.c.UpdateDatabaseSettings(h.ctx, testSystem, db, apitypes.UpdateDatabaseSettingsRequest{DatabaseURLVariable: new("web.DATABASE_URL")}); err != nil {
		t.Fatal(err)
	}
	if got := h.blocks(db.Env(), alone("web")); !strings.Contains(got, "database_url_variable") {
		t.Errorf("web without the database that is opened with its variable: %q", got)
	}
	webSvc, err := h.c.loadService(h.ctx, 1, web)
	if err != nil {
		t.Fatal(err)
	}
	for i, site := range []store.CreateSiteParams{{EnvironmentID: h.clubEnv().env.ID}, {EnvironmentID: ss.env.ID, ServiceID: &webSvc.svc.ID}, {EnvironmentID: ss.env.ID}} {
		site.Name = "web"
		if i == 2 {
			site.Name = "web-2"
		}
		site.PublicSlug, site.CreatedAt = new(strconv.Itoa(i)), now()
		if _, err := h.store.CreateSite(h.ctx, site); err != nil {
			t.Fatal(err)
		}
	}
	if m := h.moveServices(db.Env(), allThree); m.Status != apitypes.MoveSucceeded {
		t.Fatalf("move = %+v", m)
	}
	if site, err := h.store.LiveSiteOfService(h.ctx, &webSvc.svc.ID); err != nil || site.Name != "web-2" || site.EnvironmentID != h.clubEnv().env.ID {
		t.Errorf("web's site = %+v, %v", site, err)
	}
	to, err := h.c.loadService(h.ctx, 1, in(clubProduction, "tickets-db"))
	if err != nil || to.svc.DatabaseUrlVariable != "web.DATABASE_URL" {
		t.Errorf("database_url_variable = %q, %v", to.svc.DatabaseUrlVariable, err)
	}

	// worker has the name db typed in, and club gets a db of its own.
	h.rename(worker, "caller")
	caller := in(db.Env(), "caller")
	h.setVars(caller, map[string]string{"WORKER_HOST": "worker"})
	if _, err := h.c.CreateService(h.ctx, testSystem, clubProduction, apitypes.CreateServiceRequest{Name: "worker"}); err != nil {
		t.Fatal(err)
	}
	if got := h.blocks(db.Env(), alone("caller")); !strings.Contains(got, "has the address worker typed in") {
		t.Errorf("an earlier name that is taken there: %q", got)
	}
	there, friend := in(clubProduction, "worker"), in(clubProduction, "web")
	h.deploy(there, "worker:1")
	h.setVars(friend, map[string]string{"WORKER_HOST": "worker"})
	h.rename(there, "helper")
	if got := h.blocks(db.Env(), alone("caller")); !strings.Contains(got, "has the address worker typed in") {
		t.Errorf("an earlier name that a service there still answers to: %q", got)
	}
	for _, typed := range []struct{ service, name string }{{"stopped", "old-cache"}, {"jobs", "old-queue"}} {
		target := h.service(typed.name, apitypes.CreateServiceRequest{})
		h.deploy(target, "cache:1")
		h.service(typed.service, apitypes.CreateServiceRequest{})
		if typed.service == "jobs" {
			h.setJob(in(db.Env(), "jobs"), "drain", apitypes.SetJobRequest{Schedule: "0 3 * * *", Command: "drain " + typed.name + ":6379"})
		} else {
			h.set(db.Env(), "stopped", map[string]string{"CACHE_HOST": typed.name}, true)
		}
		if _, err := h.c.CreateService(h.ctx, testSystem, clubProduction, apitypes.CreateServiceRequest{Name: typed.name}); err != nil {
			t.Fatal(err)
		}
		both := alone(typed.service)
		both.Services = append(both.Services, apitypes.ServiceToMove{Service: typed.name, Name: "new-" + typed.name})
		if got := h.blocks(db.Env(), both); !strings.Contains(got, typed.service+" has the address "+typed.name) {
			t.Errorf("%s, which doesn't run, has the name typed in: %q", typed.service, got)
		}
	}

	if _, err := h.c.CreateEnvironment(h.ctx, testSystem, "shop", apitypes.CreateEnvironmentRequest{Name: "staging"}); err != nil {
		t.Fatal(err)
	}
	same := alone("caller")
	same.Project, same.Environment = "shop", "staging"
	_, err = h.c.MoveServices(h.ctx, testSystem, db.Env(), same)
	wantCode(t, "a move within the project", err, apitypes.CodeValidation)
}

// Who takes services away is an admin there who may deploy where they go,
// and what the other project is called stays with those who see it.
func TestMoveServicesAccess(t *testing.T) {
	t.Parallel()
	h, db, _, _, _ := moveShop(t)
	shop, err := h.c.loadEnv(h.ctx, 1, db.Env())
	if err != nil {
		t.Fatal(err)
	}
	club := h.clubEnv()
	dry := alone("mailer")
	dry.DryRun = true
	try := func(a Actor) error {
		_, err := h.c.MoveServices(h.ctx, a, db.Env(), dry)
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
	move := alone("mailer")
	_, err = h.c.MoveServices(h.ctx, Actor{Kind: "token", TokenID: 1, OrgID: 1, Scope: apitypes.ScopeAdmin}, db.Env(), move)
	wantCode(t, "into a locked environment", err, apitypes.CodeEnvironmentLocked)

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
		events, err := h.c.ListAudit(h.ctx, a, AuditFilter{Action: "service."})
		if err != nil || len(events) == 0 {
			t.Fatalf("%s's activity: %v, %v", side.es, events, err)
		}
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
	if _, err := h.c.RenameProject(h.ctx, testSystem, "shop", apitypes.RenameProjectRequest{Name: "sold"}); err != nil {
		t.Fatal(err)
	}
	arrives := Actor{Kind: "token", OrgID: 1, ProjectID: club.project.ID, Scope: apitypes.ScopeAdmin}
	events, err := h.c.ListAudit(h.ctx, arrives, AuditFilter{Project: "club", Environment: "production", Service: "mailer"})
	if err != nil || !slices.ContainsFunc(events, func(e apitypes.AuditEvent) bool { return e.Project == "" }) {
		t.Errorf("its activity from before = %+v, %v", events, err)
	}
	for _, e := range events {
		if all := e.Project + e.Target + e.Summary; strings.Contains(all, "shop") || strings.Contains(all, "sold") {
			t.Errorf("its activity names the other project: %+v", e)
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

// A move closes the previews that build what moves, and no other of the
// same repository.
func TestAMoveClosesItsPreviews(t *testing.T) {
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

// The values go along, so moving services doesn't show them to who may not
// read them where they are.
func TestMoveServicesKeepsSecretValues(t *testing.T) {
	t.Parallel()
	h, db, _, _, _ := moveShop(t)
	h.enforce()
	admin := h.user("ada@example.com", apitypes.ScopeAdmin)
	if _, err := h.c.CreateRole(h.ctx, admin, apitypes.RoleRequest{Name: "Mover", Permissions: []string{"env.manage"}}); err != nil {
		t.Fatal(err)
	}
	dry := alone("mailer")
	dry.DryRun = true
	mover := grantedPerson(h, admin, "dev@example.com",
		apitypes.GrantRequest{Role: "deploy:view"}, apitypes.GrantRequest{Role: "Mover", Project: "shop"}, apitypes.GrantRequest{Role: "full", Project: "club"})
	if _, err := h.c.MoveServices(h.ctx, mover, db.Env(), dry); CodeOf(err) != apitypes.CodeForbidden || !strings.Contains(err.Error(), "secret values") {
		t.Errorf("someone who may read secret values only where they go: %v", err)
	}
	if _, err := h.c.MoveServices(h.ctx, admin, db.Env(), dry); err != nil {
		t.Errorf("someone who may read them in both: %v", err)
	}
}

// Access that ended doesn't count as access to where the services go.
func TestAMoveSaysWhoLosesSight(t *testing.T) {
	t.Parallel()
	h, db, _, _, _ := moveShop(t)
	h.enforce()
	admin := h.user("ada@example.com", apitypes.ScopeAdmin)
	grantedPerson(h, admin, "lee@example.com", apitypes.GrantRequest{Role: "deploy:view", Project: "shop"}, apitypes.GrantRequest{Role: "deploy:view", Project: "club"})
	dry := alone("mailer")
	dry.DryRun = true
	for _, want := range [][]string{nil, {"lee@example.com"}} {
		plan, err := h.c.MoveServices(h.ctx, admin, db.Env(), dry)
		if err != nil || !slices.Equal(plan.LoseSight, want) {
			t.Errorf("who loses sight = %v, want %v: %v", plan.LoseSight, want, err)
		}
		if _, err := h.store.DB.ExecContext(h.ctx, "UPDATE grants SET expires_at = 1 WHERE project_id = ?", h.clubEnv().project.ID); err != nil {
			t.Fatal(err)
		}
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

// A reference to a service that moves is noticed while it is only staged,
// and when it comes in during the move.
func TestALateReferenceToAServiceThatMoves(t *testing.T) {
	t.Parallel()
	h, db, _, _, _ := moveShop(t)
	late := map[string]string{"LATE": "${{mailer.DOCK_PRIVATE_DOMAIN}}"}
	h.set(db.Env(), "worker", late, false)
	dry := alone("mailer")
	dry.DryRun = true
	plan, err := h.c.MoveServices(h.ctx, testSystem, db.Env(), dry)
	if err != nil || !slices.ContainsFunc(plan.Breaks, func(b apitypes.ServiceMoveBreak) bool {
		return b.Service == "worker" && slices.Equal(b.Variables, []string{"LATE"})
	}) {
		t.Fatalf("a staged reference = %+v, %v", plan.Breaks, err)
	}
	if _, err := h.c.DiscardChanges(h.ctx, testSystem, db.Env(), apitypes.DiscardChangesRequest{}); err != nil {
		t.Fatal(err)
	}
	for _, val := range []string{late["LATE"], "http://mailer:3000"} {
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
	h, _ := gitHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	k := h.connect(web, apitypes.GitConnectRequest{Repo: "acme/shop", Branch: "main"})
	h.deploy(web, "web:1")
	if _, err := h.c.CreateProject(h.ctx, testSystem, apitypes.CreateProjectRequest{Name: "club"}); err != nil {
		t.Fatal(err)
	}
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
	h.waitReleases(there, 3)
	if r := h.wait(there, 3); r.Status != apitypes.ReleaseActive || r.Commit == nil || r.Commit.SHA != shaA {
		t.Errorf("release 3 = %+v", r)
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

// A service that is still used by a name it had before is one that would
// break, and that name isn't given to another one that had it too.
func TestMoveServicesUsedByAnEarlierName(t *testing.T) {
	t.Parallel()
	h, first, _, _, worker := moveShop(t)
	first, _ = h.rename(first, "a")
	h.redeploy(first)
	second := h.templateDB("db", apitypes.TemplatePostgres)
	h.setVars(worker, map[string]string{"DB_HOST": "db"})
	second, _ = h.rename(second, "b")
	if _, err := h.c.CreateService(h.ctx, testSystem, clubProduction, apitypes.CreateServiceRequest{Name: "db"}); err != nil {
		t.Fatal(err)
	}
	want := apitypes.ServiceMoveBreak{Service: "worker", Uses: "b", Variables: []string{"DB_HOST"}, Along: "b", Namesake: true}
	for _, going := range [][]apitypes.ServiceToMove{{{Service: "worker"}}, {{Service: "a"}, {Service: "web"}, {Service: "worker"}}, {{Service: "b"}}} {
		plan, err := h.c.MoveServices(h.ctx, testSystem, worker.Env(), apitypes.MoveServicesRequest{Project: "club", Environment: "production", Services: going, DryRun: true})
		if err != nil {
			t.Fatal(err)
		}
		want := want
		if going[0].Service == "b" {
			want.Along, want.Namesake = "worker", false
		}
		if !slices.ContainsFunc(plan.Breaks, func(b apitypes.ServiceMoveBreak) bool { return reflect.DeepEqual(b, want) }) {
			t.Errorf("moving %v breaks %+v, want %+v too", going, plan.Breaks, want)
		}
	}

	m := h.moveServices(worker.Env(), apitypes.MoveServicesRequest{
		Project: "club", Environment: "production", Services: []apitypes.ServiceToMove{{Service: "a"}, {Service: "web"}, {Service: "worker"}},
		Break: []apitypes.ServiceUse{{Service: "worker", Uses: "b"}, {Service: "shared", Uses: "a"}},
	})
	if m.Status != apitypes.MoveSucceeded {
		t.Fatalf("move = %+v", m)
	}
	there := in(clubProduction, "a")
	rels, err := h.c.ListReleases(h.ctx, testSystem, there, 1)
	if err != nil {
		t.Fatal(err)
	}
	if got := h.spec(there, rels[0].Number).Aliases; !slices.Equal(got, []string{"a"}) {
		t.Errorf("a answers to %v there", got)
	}
	if got := servicesIn(t, h, worker.Env()); !slices.Equal(got, []string{second.Service, "mailer"}) {
		t.Errorf("%v stayed", got)
	}
}

// A name a service had in the project it came from is never taken from
// another there, nor from the one that had it last.
func TestMoveServicesWithTheSameEarlierName(t *testing.T) {
	t.Parallel()
	h, a, _, _, worker := moveShop(t)
	a, _ = h.rename(a, "a")
	h.redeploy(a)
	b := h.service("db", apitypes.CreateServiceRequest{})
	h.deploy(b, "b:1")
	b, _ = h.rename(b, "b")
	h.redeploy(b)
	h.setVars(worker, map[string]string{"DB_HOST": "db"})

	theirs := in(clubProduction, "cache")
	if _, err := h.c.CreateService(h.ctx, testSystem, clubProduction, apitypes.CreateServiceRequest{Name: "cache"}); err != nil {
		t.Fatal(err)
	}
	h.deploy(theirs, "cache:1")
	theirs, _ = h.rename(theirs, "web")
	h.redeploy(theirs)

	if m := h.moveServices(worker.Env(), apitypes.MoveServicesRequest{
		Project: "club", Environment: "production", Services: []apitypes.ServiceToMove{{Service: "a"}, {Service: "b"}, {Service: "worker"}, {Service: "web", Name: "site"}},
		Break: []apitypes.ServiceUse{{Service: "shared", Uses: "a"}},
	}); m.Status != apitypes.MoveSucceeded {
		t.Fatalf("move = %+v", m)
	}
	h.set(clubProduction, "worker", map[string]string{"CACHE_HOST": "cache"}, false)
	h.deploy(in(clubProduction, "worker"), "worker:2")
	for range 2 {
		for name, want := range map[string][]string{"a": {"a"}, "b": {"b", "db"}, "web": {"web", "cache"}, "site": {"site"}} {
			ref := in(clubProduction, name)
			if s := h.spec(ref, h.redeploy(ref).Number); !slices.Equal(s.Aliases, want) {
				t.Errorf("%s answers to %v, want %v", name, s.Aliases, want)
			}
		}
	}
	if _, err := h.c.CloneEnvironment(h.ctx, testSystem, clubProduction, apitypes.CloneEnvironmentRequest{Name: "staging", CopyValues: true}); err != nil {
		t.Fatal(err)
	}
	copied := ServiceRef{"club", "staging", "b"}
	if s := h.spec(copied, h.deploy(copied, "b:2").Number); !slices.Equal(s.Aliases, []string{"b", "db"}) {
		t.Errorf("a clone's answers to %v", s.Aliases)
	}
}

// A service that comes in doesn't answer to a name it had where it was when
// that is what one there was called.
func TestMoveServicesOntoAnEarlierName(t *testing.T) {
	t.Parallel()
	h, db, _, _, _ := moveShop(t)
	main, site := in(clubProduction, "db"), in(clubProduction, "site")
	for _, ref := range []ServiceRef{main, site} {
		if _, err := h.c.CreateService(h.ctx, testSystem, clubProduction, apitypes.CreateServiceRequest{Name: ref.Service}); err != nil {
			t.Fatal(err)
		}
	}
	h.deploy(main, "main:1")
	h.set(clubProduction, "site", map[string]string{"DB_HOST": "db"}, false)
	h.deploy(site, "site:1")
	main, _ = h.rename(main, "main")
	h.setVars(in(db.Env(), "mailer"), map[string]string{"DB_HOST": "db"})
	if got := h.blocks(db.Env(), allThree); !strings.Contains(got, "mailer has the address db typed in, which is something else in club/production") {
		t.Errorf("blocks = %q", got)
	}
	h.setVars(in(db.Env(), "mailer"), map[string]string{"DB_HOST": "none"})
	if m := h.moveServices(db.Env(), allThree); m.Status != apitypes.MoveSucceeded {
		t.Fatalf("move = %+v", m)
	}
	came := in(clubProduction, "tickets-db")
	for range 2 {
		if s := h.spec(came, h.redeploy(came).Number); !slices.Equal(s.Aliases, []string{"tickets-db"}) {
			t.Errorf("the one that came answers to %v", s.Aliases)
		}
		if s := h.spec(main, h.redeploy(main).Number); !slices.Equal(s.Aliases, []string{"main", "db"}) {
			t.Errorf("the one that was there answers to %v", s.Aliases)
		}
	}
}

// Database settings changed while a database moves go along.
func TestDatabaseSettingsDuringAMove(t *testing.T) {
	t.Parallel()
	h, db, _, _, _ := moveShop(t)
	h.c.moves.hook = func(_ int64, s apitypes.MoveStep) {
		if s != apitypes.MoveStart {
			return
		}
		if _, err := h.c.UpdateDatabaseSettings(h.ctx, testSystem, db, apitypes.UpdateDatabaseSettingsRequest{DatabaseURLVariable: new("web.DATABASE_URL")}); err != nil {
			t.Error(err)
		}
	}
	req := allThree
	req.Services = []apitypes.ServiceToMove{{Service: "db"}, {Service: "web", Name: "site"}, {Service: "mailer"}}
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
	if got := h.blocks(web.Env(), alone("web")); !strings.Contains(got, "--data "+own.Data+" --write") {
		t.Fatalf("without a connection: %q", got)
	}
	if _, err := h.c.CreateService(h.ctx, testSystem, clubProduction, apitypes.CreateServiceRequest{Name: "site"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.CreateService(h.ctx, testSystem, clubProduction, apitypes.CreateServiceRequest{Name: "main"}); err != nil {
		t.Fatal(err)
	}
	theirs := h.connect(apitypes.ConnectDatabaseRequest{Project: "club", Service: "site", Data: own.Data, Access: apitypes.DatabaseWrite})
	h.setVars(web, map[string]string{"MAIN_HOST": "main"})
	if got := h.blocks(web.Env(), alone("web")); !strings.Contains(got, "MAIN_HOST has the address of the shared database main typed in") {
		t.Errorf("a typed address that is something else there: %q", got)
	}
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
