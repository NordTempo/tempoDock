package core

import (
	"slices"
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/node"
)

func (h *harness) uses(service string) []apitypes.AddressUse {
	h.t.Helper()
	ov, err := h.c.Overview(h.ctx, testSystem, "shop")
	if err != nil {
		h.t.Fatal(err)
	}
	for _, so := range ov.Environments[0].Services {
		if so.Service.Name == service {
			return so.AddressUses
		}
	}
	h.t.Fatalf("no service %s", service)
	return nil
}

func (h *harness) wantUses(service string, want ...apitypes.AddressUse) {
	h.t.Helper()
	if got := h.uses(service); !slices.Equal(got, want) {
		h.t.Fatalf("%s uses %+v, want %+v", service, got, want)
	}
}

// A domain change leaves running releases with the old address. Each
// service whose variables use it says so, also through a shared variable
// or another service, and a redeploy settles it with the same image.
func TestAddressUsesAfterADomainChange(t *testing.T) {
	h := newHarness(t)
	app := h.service("app", apitypes.CreateServiceRequest{Port: 3000})
	web := h.service("web", apitypes.CreateServiceRequest{Port: 3000})
	h.service("plain", apitypes.CreateServiceRequest{Port: 3000})
	domain := func(host string) {
		t.Helper()
		if _, err := h.c.AddDomain(h.ctx, testSystem, app, apitypes.AddDomainRequest{Hostname: host}); err != nil {
			t.Fatal(err)
		}
	}
	remove := func(host string) {
		t.Helper()
		if err := h.c.RemoveDomain(h.ctx, testSystem, app, host); err != nil {
			t.Fatal(err)
		}
	}
	set := func(service string, vars map[string]string) {
		t.Helper()
		if _, err := h.c.SetVariables(h.ctx, testSystem, app.Env(), apitypes.SetVariablesRequest{Service: service, Set: vars, Apply: true}); err != nil {
			t.Fatal(err)
		}
	}
	redeploy := func(ref ServiceRef) apitypes.Release {
		t.Helper()
		rel, err := h.c.Redeploy(h.ctx, testSystem, ref)
		if err != nil {
			t.Fatal(err)
		}
		return h.wait(ref, rel.Number)
	}
	domain("old.example.com")
	set("web", map[string]string{"APP_URL": "https://api.${{app.DOCK_PUBLIC_DOMAIN}}/v1"})
	set("app", map[string]string{"AUTH_URL": "https://${{app.DOCK_PUBLIC_DOMAIN}}", "LINKS": "${{web.APP_URL}}/links", "OTHER": "x"})
	h.deploy(app, "app:1")
	h.deploy(web, "web:1")

	use := func(service, key string) apitypes.AddressUse {
		return apitypes.AddressUse{Service: service, Variable: key, Of: "app", Address: "old.example.com", Current: true}
	}
	auth, links, url := use("app", "AUTH_URL"), use("app", "LINKS"), use("web", "APP_URL")
	h.wantUses("app", auth, links)
	h.wantUses("web", url)
	h.wantUses("plain")

	remove("old.example.com")
	for _, u := range []*apitypes.AddressUse{&auth, &links, &url} {
		u.Address, u.Current, u.Stale, u.Running = "", false, true, "old.example.com"
	}
	h.wantUses("app", auth, links)
	if _, err := h.c.Redeploy(h.ctx, testSystem, app); CodeOf(err) != apitypes.CodeValidation {
		t.Fatalf("redeploy without a domain: %v", err)
	}

	domain("new.example.com")
	auth.Address, links.Address, url.Address = "new.example.com", "new.example.com", "new.example.com"
	h.wantUses("app", auth, links)
	h.wantUses("web", url)

	if rel := redeploy(app); rel.Status != apitypes.ReleaseActive || rel.ImageRef != "app:1" || rel.Source != apitypes.SourceConfig {
		t.Fatalf("redeployed %+v", rel)
	}
	for _, u := range []*apitypes.AddressUse{&auth, &links} {
		u.Current, u.Stale, u.Running = true, false, ""
	}
	h.wantUses("app", auth, links)
	url.Running = "" // app's release no longer tells the old address
	h.wantUses("web", url)
	redeploy(web)
	url.Current, url.Stale = true, false
	h.wantUses("web", url)

	// The address stays when a check of a domain that worked fails, and a
	// value that won't open hides only its own use.
	h.rt.SetDomainCheck(func(string) node.DomainCheck { return node.DomainCheck{Error: "timeout"} })
	domain("newer.example.com")
	if d, err := h.c.CheckDomainNow(h.ctx, testSystem, app, "new.example.com"); err != nil || d.Status != apitypes.DomainWaitingForDNS {
		t.Fatalf("a failed check: %+v, %v", d, err)
	}
	h.wantUses("web", url)
	if _, err := h.store.DB.ExecContext(h.ctx, `UPDATE variables SET value = 'broken' WHERE key = 'AUTH_URL'`); err != nil {
		t.Fatal(err)
	}
	h.wantUses("app", links)
}
