package core

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/store"
)

var clubProduction = EnvRef{"club", "production"}

func in(env EnvRef, service string) ServiceRef {
	return ServiceRef{env.Project, env.Environment, service}
}

// club creates an empty project.
func (h *harness) club() apitypes.Project {
	h.t.Helper()
	p, err := h.c.CreateProject(h.ctx, testSystem, apitypes.CreateProjectRequest{Name: "club"})
	if err != nil {
		h.t.Fatal(err)
	}
	return p
}

// putIn makes a service one of project club, called name, without its
// variables and as if it ran there already.
func (h *harness) putIn(ref ServiceRef, name string) ServiceRef {
	h.t.Helper()
	ss, err := h.c.loadService(h.ctx, 1, ref)
	if err != nil {
		h.t.Fatal(err)
	}
	to, err := h.c.loadEnv(h.ctx, 1, clubProduction)
	if err != nil {
		h.t.Fatal(err)
	}
	if err := h.store.Tx(h.ctx, func(q *store.Queries) error { return leavePlace(h.ctx, q, ss, 0) }); err != nil {
		h.t.Fatal(err)
	}
	h.exec("DELETE FROM variables WHERE service_id = ?", ss.svc.ID)
	h.exec("UPDATE services SET environment_id = ?, name = ? WHERE id = ?", to.env.ID, name, ss.svc.ID)
	return in(clubProduction, name)
}

// only is an admin of one project.
func only(p apitypes.Project) Actor {
	return Actor{Kind: "token", OrgID: 1, ProjectID: p.ID, Scope: apitypes.ScopeAdmin}
}

// A service that is in another project now keeps what happened to it, and is
// found from where it was. Who sees one of the projects isn't told what the
// other is called.
func TestAServiceInAnotherProject(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	club := h.club()
	shop, err := h.c.GetProject(h.ctx, testSystem, "shop")
	if err != nil {
		t.Fatal(err)
	}
	h.deploy(web, "web:1")
	site := h.putIn(web, "site")
	h.deploy(site, "web:2")

	for _, tc := range []struct {
		a         Actor
		says, not string
	}{{testSystem, `it is "site" in club/production now`, "\n"}, {only(shop), "moved to another project", "club"}} {
		if _, err := h.c.GetService(h.ctx, tc.a, web); CodeOf(err) != apitypes.CodeNotFound || !strings.Contains(err.Error(), tc.says) || strings.Contains(err.Error(), tc.not) {
			t.Errorf("looking where it was: %v", err)
		}
	}

	for _, tc := range []struct {
		a       Actor
		project string
	}{{testSystem, "shop"}, {only(club), ""}} {
		events, err := h.c.ListAudit(h.ctx, tc.a, AuditFilter{Project: "club", Environment: "production", Service: "site"})
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(events, func(e apitypes.AuditEvent) bool { return e.Action == "service.create" })
		if i < 0 {
			t.Fatalf("its history starts at %+v", events)
		}
		e := events[i]
		if e.Project != tc.project || tc.project == "" && strings.Contains(e.Target+e.Summary+e.Environment, "shop") {
			t.Errorf("its creation reads %+v", e)
		}
	}
}

// It rolls back to a release from the project it was in: that image with
// its settings and variables of today, on the volume it had.
func TestRollBackToAReleaseFromAnotherProject(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	db := h.volumeService("db")
	h.club()
	h.setVars(db, map[string]string{"MODE": "shop"})
	first := h.deploy(db, "db:1")
	image, volume := h.spec(db, first.Number).Image, h.spec(db, first.Number).Mounts
	h.deploy(db, "db:2")
	tickets := h.putIn(db, "tickets")
	h.setVars(tickets, map[string]string{"MODE": "club"})
	r, err := h.c.Rollback(h.ctx, testSystem, tickets, first.Number)
	if err != nil {
		t.Fatal(err)
	}
	if got := h.wait(tickets, r.Number); got.Status != apitypes.ReleaseActive {
		t.Fatalf("the rollback is %s: %s", got.Status, got.Error)
	}
	if s := h.spec(tickets, r.Number); s.Image != image || s.Env["DOCK_PROJECT"] != "club" || s.Env["MODE"] != "club" || !slices.Equal(s.Mounts, volume) {
		t.Errorf("rolled back to %+v", s)
	}
}

// A service that gets the name of one that went to another project isn't
// the one an old release was made for.
func TestRollBackToANameThatWentAway(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	worker := h.service("worker", apitypes.CreateServiceRequest{})
	mailer := h.service("mailer", apitypes.CreateServiceRequest{})
	h.club()
	h.setVars(worker, map[string]string{"MAIL": "mailer"})
	before := h.deploy(worker, "worker:1")
	h.setVars(worker, map[string]string{"MAIL": "none"})
	h.redeploy(worker)
	h.putIn(mailer, "mailer")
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

// A release with another project's variables shows their names and values to
// nobody, and what was looked up where a service was shows nothing it has
// since.
func TestValuesOfAnotherProject(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	h.club()
	const secret = "sk_live_club_secret_value"
	h.setVars(web, map[string]string{"CLUB_KEY": secret})
	rel := h.deploy(web, "web:1")
	h.rt.AddLogs(h.ctr(web, 1), "starting with "+secret)
	read := func(ref ServiceRef) (string, []string) {
		t.Helper()
		logs, err := h.readLogs(testSystem, ref, LogQuery{Release: 1})
		if err != nil {
			t.Fatal(err)
		}
		r, err := h.c.GetRelease(h.ctx, testSystem, ref, 1)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(logs, "\n"), r.Config.VariableKeys
	}
	if logs, keys := read(web); !strings.Contains(logs, secret) || !slices.Contains(keys, "CLUB_KEY") {
		t.Fatalf("a release of its own: %q, %v", logs, keys)
	}
	h.exec("UPDATE releases SET values_elsewhere = 1")
	if logs, keys := read(web); !strings.Contains(logs, "starting with") || strings.Contains(logs, secret) || len(keys) != 0 {
		t.Errorf("one with another project's values: %q, %v", logs, keys)
	}

	stale, err := h.c.loadService(h.ctx, 1, web)
	if err != nil {
		t.Fatal(err)
	}
	h.putIn(web, "web")
	row, err := h.store.GetReleaseByNumber(h.ctx, store.GetReleaseByNumberParams{ServiceID: stale.svc.ID, Number: rel.Number})
	if err != nil {
		t.Fatal(err)
	}
	_, err = h.c.logRedactor(h.ctx, testSystem, stale.envScope, row)
	wantCode(t, "logs looked up where it was", err, apitypes.CodeConflict)
}

// An image Dock built for a service is its project's, whichever one it was
// built in.
func TestImageOfAServiceFromAnotherProject(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	club := h.club()
	ss, err := h.c.loadService(h.ctx, 1, web)
	if err != nil {
		t.Fatal(err)
	}
	image := fmt.Sprintf("dock/p%d_e%d_s%d:r1", ss.project.ID, ss.env.ID, ss.svc.ID)
	if h.c.images.Own(h.ctx, club.ID, image) {
		t.Fatal("club owns an image of shop's service")
	}
	h.putIn(web, "web")
	if !h.c.images.Own(h.ctx, club.ID, image) {
		t.Error("club doesn't own the image of the service it has now")
	}
}
