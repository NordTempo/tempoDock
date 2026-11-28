package core

import (
	"strings"
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/node/remote"
	"github.com/NordTempo/tempoDock/internal/store"
)

// The control plane takes its own [buildkit] caps from its config file at
// first start; after that they are Dock's: set with UpdateBuilder, sent
// to the builder, validated, and only operators change them. Removing a
// builder takes it off the list.
func TestBuildersSetFromDock(t *testing.T) {
	h := newHarness(t)
	op := h.operator("op@x")
	list := func() apitypes.Builders {
		t.Helper()
		bs, err := h.c.ListBuilders(h.ctx, op)
		if err != nil {
			t.Fatal(err)
		}
		return bs
	}
	bs := list()
	if len(bs.Builders) != 1 {
		t.Fatalf("builders = %+v", bs)
	}
	cp := bs.Builders[0]
	if !cp.Local || cp.FromFile || cp.MemoryMB != h.c.cfg.BuildKit.MemoryMB || cp.TimeoutMinutes != 30 || cp.BuildKit == apitypes.BuildKitUnknown {
		t.Fatalf("control plane as a builder: %+v", cp)
	}

	mem, parallel := 6144, 3
	b, err := h.c.UpdateBuilder(h.ctx, op, cp.Server, apitypes.UpdateBuilderRequest{MemoryMB: &mem, Parallel: &parallel})
	if err != nil || b.MemoryMB != mem || b.Parallel != parallel {
		t.Fatalf("update: %+v, %v", b, err)
	}
	waitOps(t, h.rt, "configure builder parallel=3 memory=6144 cpus=0")

	tiny, off := 100, false
	if _, err := h.c.UpdateBuilder(h.ctx, op, cp.Server, apitypes.UpdateBuilderRequest{MemoryMB: &tiny}); CodeOf(err) != apitypes.CodeValidation {
		t.Fatalf("100 MB: %v", err)
	}
	if _, err := h.c.UpdateBuilder(h.ctx, op, cp.Server, apitypes.UpdateBuilderRequest{BuildsProduction: &off, BuildsNonProduction: &off, BuildsPreviews: &off}); CodeOf(err) != apitypes.CodeValidation || !strings.Contains(err.Error(), "dock builder remove") {
		t.Fatalf("building nothing: %v", err)
	}
	admin := h.token(testSystem, apitypes.CreateTokenRequest{Name: "admin", Scope: apitypes.ScopeAdmin})
	if _, err := h.c.UpdateBuilder(h.ctx, admin, cp.Server, apitypes.UpdateBuilderRequest{MemoryMB: &mem}); CodeOf(err) != apitypes.CodeForbidden {
		t.Fatalf("an org's admin changes a builder: %v", err)
	}
	if _, err := h.c.ListBuilders(h.ctx, admin); CodeOf(err) != apitypes.CodeForbidden {
		t.Fatalf("an org's admin lists builders: %v", err)
	}

	h.restart()
	if b := list().Builders[0]; b.MemoryMB != mem {
		t.Fatalf("after a restart, the file's caps came back: %+v", b)
	}
	if err := h.c.RemoveBuilder(h.ctx, op, cp.Server); err != nil {
		t.Fatal(err)
	}
	if bs := list(); len(bs.Builders) != 0 {
		t.Fatalf("after remove: %+v", bs.Builders)
	}
	if _, err := h.c.AddBuilder(h.ctx, op, apitypes.AddBuilderRequest{Server: cp.Server}); err != nil {
		t.Fatal(err)
	}
	if b := list().Builders[0]; b.MemoryMB != mem || !b.BuildsPreviews {
		t.Fatalf("added again: %+v", b)
	}
}

// A builder limited to an org or a project builds only for those, and the
// kinds include previews apart from other non-production; a build nobody
// takes says why.
func TestBuilderScopes(t *testing.T) {
	h := newHarness(t)
	h.service("web", apitypes.CreateServiceRequest{})
	op := h.operator("op@x")
	cp, err := h.store.GetLocalServer(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	shop, err := h.store.GetProjectByName(h.ctx, store.GetProjectByNameParams{OrgID: 1, Name: "shop"})
	if err != nil {
		t.Fatal(err)
	}
	es := func(project int64, kind apitypes.EnvironmentKind, preview bool) envScope {
		return envScope{project: store.Project{ID: project, OrgID: 1}, env: store.Environment{Kind: string(kind), Preview: preview}}
	}
	builds := func(e envScope) error {
		srv, err := h.store.GetServer(h.ctx, cp.ID)
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = h.c.builderFor(h.ctx, srv, e)
		return err
	}
	only := []apitypes.BuilderScope{{Org: "test", Project: "shop"}}
	off := false
	if _, err := h.c.UpdateBuilder(h.ctx, op, cp.Name, apitypes.UpdateBuilderRequest{Only: &only, BuildsPreviews: &off}); err != nil {
		t.Fatal(err)
	}
	if err := builds(es(shop.ID, apitypes.KindProduction, false)); err != nil {
		t.Fatalf("shop's production: %v", err)
	}
	if err := builds(es(shop.ID+1, apitypes.KindProduction, false)); err == nil || !strings.Contains(err.Error(), "only for some orgs or projects") {
		t.Fatalf("another project: %v", err)
	}
	if err := builds(es(shop.ID, apitypes.KindNonProduction, true)); err == nil || !strings.Contains(err.Error(), "preview") {
		t.Fatalf("a preview with previews off: %v", err)
	}
	if err := builds(es(shop.ID, apitypes.KindNonProduction, false)); err != nil {
		t.Fatalf("shop's staging: %v", err)
	}
	// Its last project deleted, the builder builds for nobody, not for
	// every org: its builds get secrets.
	if err := h.store.DeleteBuilderScopes(h.ctx, cp.ID); err != nil {
		t.Fatal(err)
	}
	if err := builds(es(shop.ID, apitypes.KindProduction, false)); err == nil {
		t.Fatal("a limited builder with nothing left in its limit built")
	}
	// It says so, and an update that leaves the limit alone keeps it.
	mem := 3072
	if b, err := h.c.UpdateBuilder(h.ctx, op, cp.Name, apitypes.UpdateBuilderRequest{MemoryMB: &mem}); err != nil || !b.Limited || len(b.Only) != 0 {
		t.Fatalf("after its limit's projects went: %+v, %v", b, err)
	}
	if err := builds(es(shop.ID, apitypes.KindProduction, false)); err == nil {
		t.Fatal("an update without a limit widened the builder")
	}
	bad := []apitypes.BuilderScope{{Org: "nope"}}
	if _, err := h.c.UpdateBuilder(h.ctx, op, cp.Name, apitypes.UpdateBuilderRequest{Only: &bad}); CodeOf(err) != apitypes.CodeNotFound {
		t.Fatalf("an unknown org: %v", err)
	}
	every := []apitypes.BuilderScope{}
	if _, err := h.c.UpdateBuilder(h.ctx, op, cp.Name, apitypes.UpdateBuilderRequest{Only: &every}); err != nil {
		t.Fatal(err)
	}
	if err := builds(es(shop.ID+1, apitypes.KindProduction, false)); err != nil {
		t.Fatalf("every org again: %v", err)
	}
}

// A node's [buildkit] caps from its hello become Dock's once; a node too
// old to report them keeps its file's and is sent none.
func TestNodeBuildCapsAdoptedOnce(t *testing.T) {
	p, lab := labPool(t)
	p.withRegistry(&fakeRegistry{})
	id := p.ids["homelab"]
	p.nodes.add(id, lab, remote.Hello{Protocol: remote.BuilderCapsProtocol - 1, Facts: remote.Facts{Ingress: remote.IngressDirect, Builder: true}})
	p.c.configureBuilder(p.ctx, id)
	if srv, _ := p.store.GetServer(p.ctx, id); !srv.BuildFromFile {
		t.Fatal("an old node's caps were taken without it reporting them")
	}
	waitOps(t, lab, "configure builder parallel=1")
	p.nodes.add(id, lab, remote.Hello{Protocol: remote.Protocol, Facts: remote.Facts{Ingress: remote.IngressDirect, Builder: true, BuildMemoryMB: 4096, BuildCPUs: 3}})
	p.c.configureBuilder(p.ctx, id)
	srv, _ := p.store.GetServer(p.ctx, id)
	if srv.BuildFromFile || srv.BuildMemoryMb != 4096 || srv.BuildCpus != 3 {
		t.Fatalf("after a hello with caps: %+v", srv)
	}
	waitOps(t, lab, "configure builder parallel=1 memory=4096 cpus=3")
	p.nodes.add(id, lab, remote.Hello{Protocol: remote.Protocol, Facts: remote.Facts{Ingress: remote.IngressDirect, Builder: true, BuildMemoryMB: 1024}})
	p.c.configureBuilder(p.ctx, id)
	if srv, _ := p.store.GetServer(p.ctx, id); srv.BuildMemoryMb != 4096 {
		t.Fatalf("the file won again: %d MB", srv.BuildMemoryMb)
	}
}
