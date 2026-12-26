package core

import (
	"slices"
	"strings"
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// A name a service had, and what moves along still calls it, holds the move
// off when something where they go has it or answers to it.
func TestMoveServicesOntoATypedName(t *testing.T) {
	t.Parallel()
	h, db, _, _, worker := moveShop(t)
	if m := h.moveServices(db.Env(), allThree); m.Status != apitypes.MoveSucceeded {
		t.Fatalf("move = %+v", m)
	}

	h.rename(worker, "caller")
	caller := in(db.Env(), "caller")
	h.setVars(caller, map[string]string{"WORKER_HOST": "worker"})
	if _, err := h.c.CreateService(h.ctx, testSystem, clubProduction, apitypes.CreateServiceRequest{Name: "worker"}); err != nil {
		t.Fatal(err)
	}
	if got := h.blocks(alone("caller")); !strings.Contains(got, "has the address worker typed in") {
		t.Errorf("an earlier name that is taken there: %q", got)
	}
	there, friend := in(clubProduction, "worker"), in(clubProduction, "web")
	h.deploy(there, "worker:1")
	h.setVars(friend, map[string]string{"WORKER_HOST": "worker"})
	h.rename(there, "helper")
	if got := h.blocks(alone("caller")); !strings.Contains(got, "has the address worker typed in") {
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
		if got := h.blocks(both); !strings.Contains(got, typed.service+" has the address "+typed.name) {
			t.Errorf("%s, which doesn't run, has the name typed in: %q", typed.service, got)
		}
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
	if got := h.blocks(allThree); !strings.Contains(got, "mailer has the address db typed in, which is something else in club/production") {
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

// A name that two had isn't given to the one that lost it.
func TestMoveServicesKeepsANameWithItsLastHolder(t *testing.T) {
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
