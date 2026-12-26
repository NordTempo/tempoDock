package core

import (
	"slices"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/node"
)

func routesHost(rs []node.Route, host string) bool {
	return slices.ContainsFunc(rs, func(r node.Route) bool { return slices.Contains(r.Hostnames, host) })
}

// A server that doesn't answer its route apply holds up no other server's
// cutover, domain change or archive.
func TestStalledServerHoldsUpNoOther(t *testing.T) {
	t.Parallel()
	p, lab := labPool(t)
	far := p.createService("staging", "far", apitypes.CreateServiceRequest{Port: 3000})
	web := p.createService("production", "web", apitypes.CreateServiceRequest{Port: 3000})
	p.deploy(far, "app:1")
	p.deploy(web, "app:1")

	held, release := lab.HoldApplyRoutes(func([]node.Route) bool { return true })
	defer release()
	stalled := make(chan error, 1)
	go func() {
		_, err := p.c.AddDomain(p.ctx, testSystem, far, apitypes.AddDomainRequest{Hostname: "far.example.com"})
		stalled <- err
	}()
	<-held

	healthy := make(chan error, 1)
	go func() {
		_, err := p.c.AddDomain(p.ctx, testSystem, web, apitypes.AddDomainRequest{Hostname: "web.example.com"})
		healthy <- err
	}()
	select {
	case err := <-healthy:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(waitLimit):
		t.Fatal("a domain change waited for another server's route apply")
	}
	if rel := p.deploy(web, "app:2"); rel.Status != apitypes.ReleaseActive {
		t.Fatalf("release 2 is %s", rel.Status)
	}
	if _, err := p.c.ArchiveService(p.ctx, testSystem, web); err != nil {
		t.Fatal(err)
	}
	if routesHost(p.rt.Routes(), "web.example.com") {
		t.Error("the archived service is still routed")
	}

	release()
	if err := <-stalled; err != nil || !routesHost(lab.Routes(), "far.example.com") {
		t.Errorf("the stalled server's change = %v, routes %+v", err, lab.Routes())
	}
}

// Applies for one server stay in the order they read their rows: one that
// rendered before a domain came never replaces the table that has it.
func TestRouteAppliesOfAServerStayInOrder(t *testing.T) {
	t.Parallel()
	p, lab := labPool(t)
	web := p.createService("staging", "web", apitypes.CreateServiceRequest{Port: 3000})
	p.deploy(web, "app:1")

	held, release := lab.HoldApplyRoutes(func(rs []node.Route) bool { return !routesHost(rs, "new.example.com") })
	defer release()
	older := make(chan error, 1)
	go func() { older <- p.c.applyRoutes(p.ctx, p.ids["homelab"]) }()
	<-held
	newer := make(chan error, 1)
	go func() {
		_, err := p.c.AddDomain(p.ctx, testSystem, web, apitypes.AddDomainRequest{Hostname: "new.example.com"})
		newer <- err
	}()
	select {
	case err := <-newer:
		t.Fatalf("a newer apply overtook the one in flight: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	release()
	for _, done := range []chan error{older, newer} {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if !routesHost(lab.Routes(), "new.example.com") {
		t.Errorf("the older table replaced the newer one: %+v", lab.Routes())
	}
}
