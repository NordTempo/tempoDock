package core

import (
	"slices"
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/node"
)

// prunable is what a prune of a server may remove and must keep.
func (h *harness) prunable(serverID int64) node.PruneImagesRequest {
	h.t.Helper()
	srv, err := h.c.store.GetServer(h.ctx, serverID)
	if err != nil {
		h.t.Fatal(err)
	}
	req, err := h.c.images.Request(h.ctx, srv)
	if err != nil {
		h.t.Fatal(err)
	}
	return req
}

// A deleted project's images stay known to prunes until they are gone from
// the server: a prune skips one pulled lately or in use. One a live
// release uses too is kept.
func TestPruneKnowsDeletedProjectsImages(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{Port: 8080})
	only, shared := h.deploy(web, "app:1").ImageID, h.deploy(web, "app:2").ImageID
	if _, err := h.c.CreateProject(h.ctx, testSystem, apitypes.CreateProjectRequest{Name: "blog"}); err != nil {
		t.Fatal(err)
	}
	blog := ServiceRef{"blog", "production", "web"}
	if _, err := h.c.CreateService(h.ctx, testSystem, blog.Env(), apitypes.CreateServiceRequest{Name: "web", Port: 8080}); err != nil {
		t.Fatal(err)
	}
	if id := h.deploy(blog, "app:2").ImageID; id != shared || id == only {
		t.Fatalf("images: %q alone, %q shared, %q in blog", only, shared, id)
	}
	if _, err := h.c.ArchiveProject(h.ctx, testSystem, "shop"); err != nil {
		t.Fatal(err)
	}
	h.waitRunning(h.ctr(blog, 1))
	if _, err := h.c.DeleteProject(h.ctx, testSystem, "shop", apitypes.DeleteProjectRequest{Confirm: "shop"}); err != nil {
		t.Fatal(err)
	}

	prune := func() {
		t.Helper()
		if _, err := h.c.PruneServer(h.ctx, testSystem, h.c.localName(), []apitypes.PruneTarget{apitypes.PruneImages}); err != nil {
			t.Fatal(err)
		}
	}
	check := func(when string, unneeded ...string) {
		t.Helper()
		if req := h.prunable(h.c.localID); !slices.Equal(req.Unneeded, unneeded) || !slices.Equal(req.Keep, []string{shared}) {
			t.Errorf("%s: unneeded %v, keep %v; want %v and %s", when, req.Unneeded, req.Keep, unneeded, shared)
		}
	}
	check("deleted", only)
	if _, err := h.store.DB.ExecContext(h.ctx, "UPDATE left_images SET left_at = left_at - 60"); err != nil {
		t.Fatal(err)
	}
	prune()
	check("skipped by a prune", only)
	if err := h.rt.RemoveImage(h.ctx, "app:1"); err != nil {
		t.Fatal(err)
	}
	prune()
	check("gone")
}

// A deleted environment's images stay known too.
func TestPruneKnowsDeletedEnvironmentsImages(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{Port: 8080})
	h.deploy(web, "app:1")
	if _, err := h.c.CreateEnvironment(h.ctx, testSystem, "shop", apitypes.CreateEnvironmentRequest{Name: "staging"}); err != nil {
		t.Fatal(err)
	}
	api := ServiceRef{"shop", "staging", "api"}
	if _, err := h.c.CreateService(h.ctx, testSystem, api.Env(), apitypes.CreateServiceRequest{Name: "api", Port: 8080}); err != nil {
		t.Fatal(err)
	}
	id := h.deploy(api, "api:1").ImageID
	if _, err := h.c.DeleteEnvironment(h.ctx, testSystem, api.Env(), apitypes.DeleteEnvironmentRequest{Confirm: "staging"}); err != nil {
		t.Fatal(err)
	}
	if req := h.prunable(h.c.localID); !slices.Equal(req.Unneeded, []string{id}) {
		t.Errorf("unneeded %v, want %s", req.Unneeded, id)
	}
}

// The server an environment moved from may remove its images; the one it
// moved to keeps them, from the start of the move.
func TestPruneKnowsMovedEnvironmentsImages(t *testing.T) {
	t.Parallel()
	p, _, _, web, _ := movePool(t)
	id := p.deploy(web, "app:2").ImageID
	if _, err := p.c.MoveEnvironment(p.ctx, testSystem, web.Env(), apitypes.MoveEnvironmentRequest{To: p.ids2name("cp")}); err != nil {
		t.Fatal(err)
	}
	if m := p.waitMove(web.Env()); m.Status != apitypes.MoveSucceeded {
		t.Fatalf("move: %s %s", m.Status, m.Error)
	}
	if req := p.prunable(p.ids["homelab"]); !slices.Contains(req.Unneeded, id) || slices.Contains(req.Keep, id) {
		t.Errorf("homelab: unneeded %v, keep %v; want %s unneeded", req.Unneeded, req.Keep, id)
	}
	if req := p.prunable(p.ids["cp"]); slices.Contains(req.Unneeded, id) || !slices.Contains(req.Keep, id) {
		t.Errorf("cp: unneeded %v, keep %v; want %s kept", req.Unneeded, req.Keep, id)
	}

	var during node.PruneImagesRequest
	p.c.moves.hook = func(_ int64, step apitypes.MoveStep) {
		if step == apitypes.MovePrepare {
			during = p.prunable(p.ids["homelab"])
		}
	}
	if _, err := p.c.MoveEnvironment(p.ctx, testSystem, web.Env(), apitypes.MoveEnvironmentRequest{To: "homelab"}); err != nil {
		t.Fatal(err)
	}
	if m := p.waitMove(web.Env()); m.Status != apitypes.MoveSucceeded {
		t.Fatalf("move back: %s %s", m.Status, m.Error)
	}
	if slices.Contains(during.Unneeded, id) || !slices.Contains(during.Keep, id) {
		t.Errorf("homelab while it moves back: unneeded %v, keep %v; want %s kept", during.Unneeded, during.Keep, id)
	}
}
