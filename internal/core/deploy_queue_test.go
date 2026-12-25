package core

import (
	"strings"
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/node/remote"
)

// The deploy queue shows the release in the builder's slot and the ones
// waiting behind it in order. A reader limited to another project sees
// them as hidden in their place; the console names the builder and the
// org, and an operator cancels a waiting build, which leaves the line
// and the queue moves on.
func TestDeployQueue(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	api := h.service("api", apitypes.CreateServiceRequest{})
	if _, err := h.c.CreateProject(h.ctx, testSystem, apitypes.CreateProjectRequest{Name: "blog"}); err != nil {
		t.Fatal(err)
	}
	blog := ServiceRef{"blog", "production", "site"}
	if _, err := h.c.CreateService(h.ctx, testSystem, EnvRef{"blog", "production"}, apitypes.CreateServiceRequest{Name: "site"}); err != nil {
		t.Fatal(err)
	}
	release := h.rt.HoldBuilds()
	defer release()
	queue := func(a Actor) apitypes.DeployQueue {
		t.Helper()
		q, err := h.c.DeployQueue(h.ctx, a)
		if err != nil {
			t.Fatal(err)
		}
		return q
	}
	waiting := func(q apitypes.DeployQueue) int {
		if len(q.Builders) == 0 {
			return -1
		}
		return len(q.Builders[0].Waiting)
	}
	var numbers []int64
	for i, ref := range []ServiceRef{web, blog, api} {
		r, err := h.c.DeploySource(h.ctx, testSystem, ref, sourceTar("v1"), 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		numbers = append(numbers, r.Number)
		// In order: each joins the line once the one before is in it.
		eventually(t, "the release reaching the builder", func() bool {
			q := queue(testSystem)
			return len(q.Builders) == 1 && q.Builders[0].Building != nil && waiting(q) == i
		})
	}

	q := queue(testSystem)
	b := q.Builders[0]
	if b.Label != "Builder 1" || b.Name != "" || b.Building.Service != "web" || b.Building.Status != apitypes.ReleaseBuilding {
		t.Fatalf("builder = %+v, building %+v", b, b.Building)
	}
	if b.Waiting[0].Project != "blog" || b.Waiting[1].Service != "api" || b.Waiting[1].Release != numbers[2] || b.Waiting[1].CreatedBy != "system" {
		t.Fatalf("waiting = %+v", b.Waiting)
	}

	shopOnly := h.token(testSystem, apitypes.CreateTokenRequest{Name: "shop", Scope: apitypes.ScopeRead, Project: "shop"})
	got := queue(shopOnly).Builders[0].Waiting
	if !got[0].Hidden || got[0].Project != "" || got[1].Hidden || got[1].Service != "api" {
		t.Fatalf("shop's reader sees %+v", got)
	}

	op := h.operator("op@x")
	if _, err := h.c.OperatorDeployQueue(h.ctx, shopOnly); CodeOf(err) != apitypes.CodeForbidden {
		t.Fatalf("an org token reads the console's queue: %v", err)
	}
	cq, err := h.c.OperatorDeployQueue(h.ctx, op)
	if err != nil {
		t.Fatal(err)
	}
	cb := cq.Builders[0]
	if cb.Name == "" || cb.Waiting[0].Org != "test" || cb.Waiting[0].ID == 0 {
		t.Fatalf("console builder = %+v", cb)
	}
	if _, err := h.c.OperatorCancelRelease(h.ctx, shopOnly, cb.Waiting[0].ID); CodeOf(err) != apitypes.CodeForbidden {
		t.Fatalf("an org token cancels from the console: %v", err)
	}
	canceled, err := h.c.OperatorCancelRelease(h.ctx, op, cb.Waiting[0].ID)
	if err != nil || canceled.Status != apitypes.ReleaseCanceled {
		t.Fatalf("operator cancel: %+v, %v", canceled, err)
	}
	if q := queue(testSystem); waiting(q) != 1 || q.Builders[0].Waiting[0].Service != "api" {
		t.Fatalf("after the cancel: %+v", q.Builders)
	}

	release()
	for i, ref := range []ServiceRef{web, api} {
		if r := h.wait(ref, numbers[i*2]); r.Status != apitypes.ReleaseActive {
			t.Fatalf("%s: %s %s", ref, r.Status, r.Error)
		}
	}
	if q := queue(testSystem); len(q.Builders) != 0 || len(q.Deploying) != 0 {
		t.Fatalf("an idle queue: %+v", q)
	}
}

// A builder with parallel builds runs that many at once and queues the
// rest; raising it moves a waiter into the new slot at once. The setting
// reaches the builder, stays within 1 to 16, and isn't set on a server
// whose dock builds one at a time.
func TestParallelBuilds(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	local, err := h.store.GetLocalServer(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	set := func(n int) error {
		_, err := h.c.UpdateServer(h.ctx, testSystem, local.Name, apitypes.UpdateServerRequest{ParallelBuilds: &n})
		return err
	}
	for _, n := range []int{0, 17} {
		if err := set(n); CodeOf(err) != apitypes.CodeValidation {
			t.Fatalf("parallel builds %d: %v", n, err)
		}
	}
	if err := set(2); err != nil {
		t.Fatal(err)
	}
	waitOps(t, h.rt, "configure builder parallel=2")

	release := h.rt.HoldBuilds()
	defer release()
	var refs []ServiceRef
	for _, name := range []string{"web", "api", "worker"} {
		ref := h.service(name, apitypes.CreateServiceRequest{})
		if _, err := h.c.DeploySource(h.ctx, testSystem, ref, sourceTar("v1"), 1<<20); err != nil {
			t.Fatal(err)
		}
		refs = append(refs, ref)
	}
	at := func(running, waiting int) func() bool {
		return func() bool {
			q, err := h.c.DeployQueue(h.ctx, testSystem)
			if err != nil || len(q.Builders) != 1 {
				return false
			}
			b := q.Builders[0]
			return len(b.Running) == running && len(b.Waiting) == waiting && b.Building != nil
		}
	}
	eventually(t, "two building and one waiting", at(2, 1))
	if err := set(3); err != nil {
		t.Fatal(err)
	}
	eventually(t, "all three building", at(3, 0))

	release()
	for _, ref := range refs {
		if r := h.wait(ref, 1); r.Status != apitypes.ReleaseActive {
			t.Fatalf("%s: %s %s", ref, r.Status, r.Error)
		}
	}
}

// A remote builder whose dock is too old to be told builds one at a time:
// parallel builds aren't set on it while it's online.
func TestParallelBuildsNeedNewNode(t *testing.T) {
	t.Parallel()
	p, lab := labPool(t)
	p.nodes.add(p.ids["homelab"], lab, remote.Hello{Protocol: remote.ConfigureBuilderProtocol - 1, Version: "v0.76.0", Ingress: remote.IngressDirect})
	n := 2
	_, err := p.c.UpdateServer(p.ctx, testSystem, "homelab", apitypes.UpdateServerRequest{ParallelBuilds: &n})
	if CodeOf(err) != apitypes.CodeValidation || !strings.Contains(err.Error(), "runs dock v0.76.0, which builds one at a time") {
		t.Fatalf("parallel builds on an old node: %v", err)
	}
}
