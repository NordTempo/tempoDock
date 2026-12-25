package core

import (
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/cloudflare"
	"github.com/NordTempo/tempoDock/internal/cloudflare/cloudflaretest"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/node/remote"
	"github.com/NordTempo/tempoDock/internal/store"
)

// cfPool is labPool with a fake Cloudflare holding zones and a connection
// "home" to it. The control plane's server ("cp") is direct; homelab is
// in tunnel mode, without a tunnel.
func cfPool(t *testing.T, zones ...string) (*pool, *cloudflaretest.Server) {
	t.Helper()
	p, _ := labPool(t)
	cf := cloudflaretest.New(t, zones...)
	p.opts.CloudflareAPI = cf.URL
	p.restart()
	p.tunnelMode("")
	if _, err := p.c.AddCloudflare(p.ctx, testSystem, true, apitypes.CreateCloudflareRequest{Name: "home", Token: cloudflaretest.Token, Shared: true}); err != nil {
		t.Fatal(err)
	}
	return p, cf
}

// tunnelMode has homelab (re)connect in tunnel mode, reporting the tunnel
// hostname it runs ("" for none).
func (p *pool) tunnelMode(tunnelHostname string) {
	lab := p.ids["homelab"]
	p.nodes.add(lab, p.rts[lab], remote.Hello{Protocol: remote.Protocol, Ingress: remote.IngressCloudflareTunnel, TunnelHostname: tunnelHostname})
	p.c.NodeStatus(p.nodes.State(lab))
}

// fromCloudflare adds host to ref from Cloudflare.
func (p *pool) fromCloudflare(ref ServiceRef, host string) error {
	_, err := p.c.AddDomain(p.ctx, testSystem, ref, apitypes.AddDomainRequest{Hostname: host, Cloudflare: true})
	return err
}

// record waits until the domain Dock routes as host has settled and
// returns it. Waiting for its server's tunnel hasn't: a worker pass that
// began before the domain's tunnel was asked for can reach the domain
// first and fail it that way, and making the tunnel retries it
// (syncServerRecords).
func (p *pool) record(host string) apitypes.CloudflareRecord {
	p.t.Helper()
	var got apitypes.CloudflareRecord
	waitFor(p.t, func() bool {
		list, err := p.c.ListCloudflareRecords(p.ctx, testSystem)
		if err != nil {
			p.t.Fatal(err)
		}
		for _, r := range list {
			waiting := r.Status == apitypes.DNSPending || r.Status == apitypes.DNSDeleting ||
				r.Status == apitypes.DNSError && r.Reason == waitingForTunnel
			if r.Hostname == host && !waiting {
				got = r
				return true
			}
		}
		return false
	})
	return got
}

// TestCloudflareConnection checks a token before saving it: a bad token
// or one without tunnel permission is refused with what to fix, a token
// Cloudflare lists no account for finds it through its zones, and zones
// it can't read DNS records of are left out. Only operators manage
// connections; anyone who can add domains sees the zones. A connection
// that runs a tunnel can't be removed.
func TestCloudflareConnection(t *testing.T) {
	t.Parallel()
	p, _ := labPool(t)
	cf := cloudflaretest.New(t, "tempo.run", "private.dev")
	p.opts.CloudflareAPI = cf.URL
	p.restart()
	add := func(token string) (apitypes.Cloudflare, error) {
		return p.c.AddCloudflare(p.ctx, testSystem, true, apitypes.CreateCloudflareRequest{Name: "home", Token: token, Shared: true})
	}
	if _, err := add("wrong"); CodeOf(err) != apitypes.CodeValidation || !strings.Contains(err.Error(), "refused the token") {
		t.Fatalf("bad token: %v", err)
	}
	cf.Mu.Lock()
	cf.NoTunnels = true
	cf.DeniedZones[cf.Zones[1].ID] = true
	cf.Mu.Unlock()
	if _, err := add(cloudflaretest.Token); err == nil || !strings.Contains(err.Error(), "Cloudflare Tunnel › Edit") {
		t.Fatalf("no tunnel permission: %v", err)
	}
	cf.Mu.Lock()
	cf.NoTunnels = false
	cf.NoAccounts = true
	cf.Mu.Unlock()
	got, err := add(cloudflaretest.Token)
	if err != nil || got.AccountID != cloudflaretest.AccountID || got.AccountName != "Test account" || len(got.Zones) != 1 || got.Zones[0] != "tempo.run" || got.Status != apitypes.CloudflareOK {
		t.Fatalf("add = %+v, %v", got, err)
	}
	deployer := Actor{Name: "ci", Kind: "token", Scope: apitypes.ScopeDeploy, OrgID: 1}
	if _, err := p.c.ListCloudflare(p.ctx, deployer, true); CodeOf(err) != apitypes.CodeForbidden {
		t.Fatalf("non-operator lists connections: %v", err)
	}
	if zones, err := p.c.ListCloudflareZones(p.ctx, deployer); err != nil || len(zones) != 1 || zones[0] != (apitypes.CloudflareZone{Name: "tempo.run", Connection: "home", Platform: true}) {
		t.Fatalf("zones = %+v, %v", zones, err)
	}
	p.tunnelMode("")
	if _, err := p.c.SetServerTunnel(p.ctx, testSystem, "homelab", apitypes.ServerTunnelRequest{Action: "create"}); err != nil {
		t.Fatal(err)
	}
	if err := p.c.RemoveCloudflare(p.ctx, testSystem, true, "home", false); CodeOf(err) != apitypes.CodeConflict {
		t.Fatalf("remove a connection in use: %v", err)
	}
}

// TestCloudflareDomainCreatesTunnel adds a domain from Cloudflare to a
// tunnel server that has no tunnel: Dock creates one routed to the
// server's Caddy (found by name after a crash, not made twice), has the
// server run it and creates the domain's proxied CNAME. A generated domain
// under a managed base domain gets the same, a typed one nothing, and
// there is no wildcard. All of it goes with the domain, the service and
// the server.
func TestCloudflareDomainCreatesTunnel(t *testing.T) {
	t.Parallel()
	p, cf := cfPool(t, "tempo.run")
	lab := p.ids["homelab"]
	early := cf.AddTunnel(p.c.tunnelName("homelab", 1), "cloudflare") // a crash after Cloudflare made it
	web := p.createService("staging", "web", apitypes.CreateServiceRequest{})
	if err := p.fromCloudflare(web, "shop.tempo.run"); err != nil {
		t.Fatal(err)
	}
	if r := p.record("shop.tempo.run"); r.Status != apitypes.DNSReady || r.Tunnel != early.Hostname() {
		t.Fatalf("record = %+v", r)
	}
	if n := cf.CallCount("POST /accounts"); n != 0 {
		t.Errorf("created %d tunnels; the one made before the crash is reused", n)
	}
	waitFor(t, func() bool { got := p.rts[lab].Tunnel(); return got != nil && got.Token == early.Token })
	cf.Mu.Lock()
	cfg := cf.Tunnels[early.ID].Config
	cf.Mu.Unlock()
	if cfg == nil || len(cfg.Ingress) != 1 || cfg.Ingress[0] != (cloudflare.IngressRule{Service: "http://127.0.0.1:80"}) {
		t.Fatalf("tunnel routes = %+v", cfg)
	}
	recs := cf.Named("shop.tempo.run")
	if len(recs) != 1 || recs[0].Type != "CNAME" || recs[0].Content != early.Hostname() || !recs[0].Proxied || recs[0].Comment != "dock:"+p.c.install {
		t.Fatalf("Cloudflare has %+v", recs)
	}

	base := "tempo.run"
	if _, err := p.c.UpdateServer(p.ctx, testSystem, "homelab", apitypes.UpdateServerRequest{BaseDomain: &base}); err != nil {
		t.Fatal(err)
	}
	gen, err := p.c.GenerateDomain(p.ctx, testSystem, web)
	if err != nil {
		t.Fatal(err)
	}
	p.record(gen.Domain.Hostname)
	if _, err := p.c.AddDomain(p.ctx, testSystem, web, apitypes.AddDomainRequest{Hostname: "typed.tempo.run"}); err != nil {
		t.Fatal(err)
	}
	doms, err := p.c.ListDomains(p.ctx, testSystem, web)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range doms {
		if (d.Hostname == "typed.tempo.run") != (d.DNS == nil) {
			t.Errorf("domain %s: DNS %+v", d.Hostname, d.DNS)
		}
	}
	if len(cf.Named("*.tempo.run")) != 0 || len(cf.Named("typed.tempo.run")) != 0 {
		t.Error("Dock made a wildcard, or a record for a typed domain")
	}

	if err := p.c.RemoveDomain(p.ctx, testSystem, web, "shop.tempo.run"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return len(cf.Named("shop.tempo.run")) == 0 })
	if _, err := p.c.ArchiveProject(p.ctx, testSystem, "shop"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return len(cf.Named(gen.Domain.Hostname)) == 0 })
	if err := p.c.RemoveServer(p.ctx, testSystem, "homelab"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		cf.Mu.Lock()
		defer cf.Mu.Unlock()
		return cf.Tunnels[early.ID].DeletedAt != nil
	})
	if p.rts[lab].Tunnel() != nil {
		t.Error("the removed server still runs the tunnel")
	}
}

// TestCloudflareDomainAdoptsTunnel reuses the tunnel a server runs
// already: Dock adopts it without touching its routes, adds a route for
// each of its domains ahead of them (the catch-all doesn't go to Caddy),
// and takes those away with the domains. A CNAME made by hand that
// already points at the tunnel is left alone, and an adopted tunnel isn't
// deleted with its server. A locally configured tunnel can't be adopted.
func TestCloudflareDomainAdoptsTunnel(t *testing.T) {
	t.Parallel()
	p, cf := cfPool(t, "tempo.run")
	lab := p.ids["homelab"]
	web := p.createService("staging", "web", apitypes.CreateServiceRequest{})
	local := cf.AddTunnel("old-lab", "local")
	p.tunnelMode(local.Hostname())
	if err := p.fromCloudflare(web, "shop.tempo.run"); err == nil || !strings.Contains(err.Error(), "Migrate") {
		t.Fatalf("locally configured tunnel: %v", err)
	}
	dash := cf.AddTunnel("homelab", "cloudflare")
	theirs := []cloudflare.IngressRule{{Hostname: "app.tempo.run", Service: "http://localhost:3000"}, {Service: "http_status:404"}}
	cf.Mu.Lock()
	dash.Config = &cloudflare.TunnelConfig{Ingress: theirs}
	cf.Mu.Unlock()
	cf.AddRecord("tempo.run", cloudflare.Record{Type: "CNAME", Name: "hand.tempo.run", Content: dash.Hostname(), Proxied: true, Comment: "by hand"})
	p.tunnelMode(dash.Hostname())
	for _, host := range []string{"shop.tempo.run", "hand.tempo.run"} {
		if err := p.fromCloudflare(web, host); err != nil {
			t.Fatalf("%s: %v", host, err)
		}
	}
	waitFor(t, func() bool { got := p.rts[lab].Tunnel(); return got != nil && got.Token == dash.Token })
	if r := p.record("shop.tempo.run"); r.Status != apitypes.DNSReady {
		t.Fatalf("shop = %+v", r)
	}
	if r := p.record("hand.tempo.run"); r.Status != apitypes.DNSExternal {
		t.Fatalf("hand-made CNAME = %+v", r)
	}
	routes := func() []cloudflare.IngressRule {
		cf.Mu.Lock()
		defer cf.Mu.Unlock()
		return append([]cloudflare.IngressRule(nil), dash.Config.Ingress...)
	}
	got := routes()
	if len(got) != 4 || !sameRules(got[2:], theirs) || !hasRule(got[:2], "shop.tempo.run") || !hasRule(got[:2], "hand.tempo.run") {
		t.Fatalf("routes = %+v", got)
	}
	for _, host := range []string{"shop.tempo.run", "hand.tempo.run"} {
		if err := p.c.RemoveDomain(p.ctx, testSystem, web, host); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, func() bool { return len(cf.Named("shop.tempo.run")) == 0 && sameRules(routes(), theirs) })
	if len(cf.Named("hand.tempo.run")) != 1 {
		t.Fatal("Dock deleted a CNAME it didn't make")
	}
	if _, err := p.c.ArchiveProject(p.ctx, testSystem, "shop"); err != nil {
		t.Fatal(err)
	}
	if err := p.c.RemoveServer(p.ctx, testSystem, "homelab"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		list, _ := p.c.ListCloudflare(p.ctx, testSystem, true)
		return len(list) == 1 && len(list[0].UsedBy) == 0
	})
	cf.Mu.Lock()
	kept := dash.DeletedAt == nil
	cf.Mu.Unlock()
	if !kept {
		t.Fatal("Dock deleted a tunnel it adopted")
	}
}

func sameRules(a, b []cloudflare.IngressRule) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// hasRule reports whether rules send host to the server's Caddy.
func hasRule(rules []cloudflare.IngressRule, host string) bool {
	return slices.Contains(rules, (cloudflare.IngressRule{Hostname: host, Service: "http://127.0.0.1:80"}))
}

// TestCloudflareDomainRefused refuses a name Cloudflare already has a
// record for that Dock didn't make, a name outside the connected zones,
// and a direct server without a tunnel listener. Nothing is added then.
func TestCloudflareDomainRefused(t *testing.T) {
	t.Parallel()
	p, cf := cfPool(t, "tempo.run")
	p.opts.Config.Caddy.TunnelPort = 0 // the control plane's server has no tunnel listener
	p.restart()
	cf.AddRecord("tempo.run", cloudflare.Record{Type: "A", Name: "www.tempo.run", Content: "198.51.100.1"})
	web := p.createService("staging", "web", apitypes.CreateServiceRequest{})
	if err := p.fromCloudflare(web, "www.tempo.run"); CodeOf(err) != apitypes.CodeHostnameTaken || !strings.Contains(err.Error(), "198.51.100.1") {
		t.Fatalf("taken name: %v", err)
	}
	if err := p.fromCloudflare(web, "shop.example.com"); CodeOf(err) != apitypes.CodeValidation || !strings.Contains(err.Error(), "tempo.run") {
		t.Fatalf("name outside the zones: %v", err)
	}
	direct := p.createService("production", "api", apitypes.CreateServiceRequest{})
	if err := p.fromCloudflare(direct, "api.tempo.run"); CodeOf(err) != apitypes.CodeValidation || !strings.Contains(err.Error(), "tunnel_port") {
		t.Fatalf("direct server: %v", err)
	}
	if doms, _ := p.c.ListDomains(p.ctx, testSystem, web); len(doms) != 0 {
		t.Fatalf("domains = %+v", doms)
	}
	if list, _ := p.c.ListCloudflare(p.ctx, testSystem, true); len(list[0].UsedBy) != 0 {
		t.Fatal("a refused domain created a tunnel")
	}
}

// TestCloudflareTokenRevoked pauses work while Cloudflare refuses the
// token, without retrying, with a platform alert open, and resumes it
// (resolving the alert) once the connection gets a working one.
func TestCloudflareTokenRevoked(t *testing.T) {
	t.Parallel()
	p, cf := cfPool(t, "tempo.run")
	web := p.createService("staging", "web", apitypes.CreateServiceRequest{})
	if err := p.fromCloudflare(web, "shop.tempo.run"); err != nil {
		t.Fatal(err)
	}
	p.record("shop.tempo.run")
	cf.Revoke()
	if err := p.c.RemoveDomain(p.ctx, testSystem, web, "shop.tempo.run"); err != nil {
		t.Fatal(err)
	}
	connAlert := func() []apitypes.Alert {
		open, _ := p.c.ListAlerts(p.ctx, testSystem, true, false, 0, 0)
		return slices.DeleteFunc(open, func(a apitypes.Alert) bool { return a.Kind != apitypes.AlertConnection })
	}
	// The worker marks the connection invalid, then opens the alert.
	waitFor(t, func() bool {
		list, _ := p.c.ListCloudflare(p.ctx, testSystem, true)
		return len(list) == 1 && list[0].Status == apitypes.CloudflareInvalid && len(connAlert()) > 0
	})
	if open := connAlert(); len(open) != 1 || open[0].Title != "Cloudflare connection home is failing" {
		t.Fatalf("platform alerts = %+v; want the connection's", open)
	}
	calls := cf.CallCount("")
	p.c.kickCloudflare()
	time.Sleep(50 * time.Millisecond)
	if n := cf.CallCount(""); n != calls {
		t.Fatalf("%d more calls with a refused token", n-calls)
	}
	cf.Mu.Lock()
	cf.Token = "new-token"
	cf.Mu.Unlock()
	if _, err := p.c.UpdateCloudflare(p.ctx, testSystem, true, "home", apitypes.UpdateCloudflareRequest{Token: "new-token"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return len(cf.Named("shop.tempo.run")) == 0 })
	if open := connAlert(); len(open) != 0 {
		t.Fatalf("platform alerts after a new token = %+v", open)
	}
}

// TestCloudflareRateLimit stops calling Cloudflare until its Retry-After
// has passed, with the domain still pending, not given up.
func TestCloudflareRateLimit(t *testing.T) {
	t.Parallel()
	p, cf := cfPool(t, "tempo.run")
	cf.Mu.Lock()
	cf.Fail = func(r *http.Request) (int, int) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/dns_records") {
			return 429, 600
		}
		return 0, 0
	}
	cf.Mu.Unlock()
	web := p.createService("staging", "web", apitypes.CreateServiceRequest{})
	if err := p.fromCloudflare(web, "shop.tempo.run"); err != nil {
		t.Fatal(err)
	}
	var row apitypes.CloudflareRecord
	waitFor(t, func() bool {
		list, _ := p.c.ListCloudflareRecords(p.ctx, testSystem)
		if len(list) == 1 && strings.Contains(list[0].Reason, "rate limiting") {
			row = list[0]
			return true
		}
		return false
	})
	if row.Status != apitypes.DNSPending {
		t.Fatalf("record = %+v", row)
	}
	calls := cf.CallCount("")
	p.c.kickCloudflare()
	time.Sleep(50 * time.Millisecond)
	if n := cf.CallCount(""); n != calls {
		t.Fatalf("%d calls during the rate limit", n-calls)
	}
}

// TestCloudflareRemovedWhileCreating deletes the record of a domain removed
// while Dock was creating it: the worker's result doesn't overwrite the
// removal.
func TestCloudflareRemovedWhileCreating(t *testing.T) {
	t.Parallel()
	p, cf := cfPool(t, "tempo.run")
	creating, release := make(chan struct{}), make(chan struct{})
	cf.Mu.Lock()
	cf.Fail = func(r *http.Request) (int, int) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/dns_records") {
			cf.Fail = nil
			close(creating)
			<-release // the domain is removed meanwhile
		}
		return 0, 0
	}
	cf.Mu.Unlock()
	web := p.createService("staging", "web", apitypes.CreateServiceRequest{})
	if err := p.fromCloudflare(web, "shop.tempo.run"); err != nil {
		t.Fatal(err)
	}
	<-creating
	if err := p.c.RemoveDomain(p.ctx, testSystem, web, "shop.tempo.run"); err != nil {
		t.Fatal(err)
	}
	close(release)
	waitFor(t, func() bool {
		list, _ := p.c.ListCloudflareRecords(p.ctx, testSystem)
		return len(list) == 0 && len(cf.Named("shop.tempo.run")) == 0
	})
}

// TestCloudflareDirectServerTunnel serves a direct server's domains both
// ways (ADR 0036): one added from Cloudflare goes through a tunnel Dock
// creates there, routed to the tunnel listener only and never given a
// certificate of ours, while a typed one stays on the public IP.
func TestCloudflareDirectServerTunnel(t *testing.T) {
	t.Parallel()
	p, cf := cfPool(t, "tempo.run")
	api := p.createService("production", "api", apitypes.CreateServiceRequest{})
	p.deploy(api, "api:1")
	if err := p.fromCloudflare(api, "api.tempo.run"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.c.AddDomain(p.ctx, testSystem, api, apitypes.AddDomainRequest{Hostname: "api.example.com"}); err != nil {
		t.Fatal(err)
	}
	r := p.record("api.tempo.run")
	if r.Status != apitypes.DNSReady {
		t.Fatalf("record = %+v", r)
	}
	waitFor(t, func() bool { return p.rt.Tunnel() != nil })
	cf.Mu.Lock()
	var routes []cloudflare.IngressRule
	for _, tun := range cf.Tunnels {
		if tun.Hostname() == r.Tunnel && tun.Config != nil {
			routes = tun.Config.Ingress
		}
	}
	cf.Mu.Unlock()
	if len(routes) != 1 || routes[0].Service != "http://127.0.0.1:7075" {
		t.Fatalf("tunnel routes = %+v; want everything to the tunnel listener", routes)
	}
	for host, want := range map[string]bool{"api.tempo.run": false, "api.example.com": true} {
		if ok, err := p.c.AllowCertificate(p.ctx, host); err != nil || ok != want {
			t.Errorf("certificate for %s: %v, %v", host, ok, err)
		}
	}
	// Routes are applied in the background after the domains change.
	tunnelOnly := map[string]bool{}
	waitFor(t, func() bool {
		clear(tunnelOnly)
		for _, rt := range p.rt.Routes() {
			for _, h := range rt.Hostnames {
				tunnelOnly[h] = rt.TunnelOnly
			}
		}
		_, a := tunnelOnly["api.tempo.run"]
		_, b := tunnelOnly["api.example.com"]
		return a && b
	})
	if !tunnelOnly["api.tempo.run"] || tunnelOnly["api.example.com"] {
		t.Fatalf("tunnel-only routes = %v", tunnelOnly)
	}
}

// TestServerThroughTunnel sends a direct server through the tunnel Dock
// runs for it, with no new install: it then counts as a tunnel server, a
// generated hostname it had and a new one get records to the tunnel and
// are served to it only, and a domain whose DNS Dock doesn't manage stays
// on its public IP too. It needs the tunnel first, a base domain its
// records can be in, and goes back. Until it is switched, a generated
// hostname without DNS says the tunnel is there.
func TestServerThroughTunnel(t *testing.T) {
	t.Parallel()
	p, _ := cfPool(t, "tempo.run")
	local, err := p.store.GetLocalServer(p.ctx)
	if err != nil {
		t.Fatal(err)
	}
	cp := local.Name
	tunnel := true
	if _, err := p.c.UpdateServer(p.ctx, testSystem, cp, apitypes.UpdateServerRequest{Tunnel: &tunnel}); CodeOf(err) != apitypes.CodeValidation || !strings.Contains(err.Error(), "dock server tunnel create "+cp) {
		t.Fatalf("without a tunnel: %v", err)
	}
	base := "apps.tempo.run"
	if _, err := p.c.UpdateServer(p.ctx, testSystem, cp, apitypes.UpdateServerRequest{BaseDomain: &base}); err != nil {
		t.Fatal(err)
	}
	api := p.createService("production", "api", apitypes.CreateServiceRequest{})
	p.deploy(api, "api:1")
	before, err := p.c.GenerateDomain(p.ctx, testSystem, api)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.c.AddDomain(p.ctx, testSystem, api, apitypes.AddDomainRequest{Hostname: "api.example.com"}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.c.SetServerTunnel(p.ctx, testSystem, cp, apitypes.ServerTunnelRequest{Action: "create"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return p.c.managedTunnel(local.ID) != "" })
	p.rt.SetDomainCheck(func(string) node.DomainCheck { return node.DomainCheck{Error: "no DNS records"} })
	generated, err := p.c.store.GetDomainByHostname(p.ctx, before.Domain.Hostname)
	if err != nil {
		t.Fatal(err)
	}
	p.c.checkDomain(p.ctx, generated, new(time.Time))
	if ds, err := p.c.ListDomains(p.ctx, testSystem, api); err != nil || !slices.ContainsFunc(ds, func(d apitypes.Domain) bool {
		return d.Hostname == before.Domain.Hostname && strings.Contains(d.StatusReason, "dock server update <server> --tunnel")
	}) {
		t.Fatalf("a generated domain beside an idle tunnel: %v %+v", err, ds)
	}
	p.rt.SetDomainCheck(nil)

	sv, err := p.c.UpdateServer(p.ctx, testSystem, cp, apitypes.UpdateServerRequest{Tunnel: &tunnel})
	if err != nil {
		t.Fatal(err)
	}
	if sv.Ingress != apitypes.IngressCloudflareTunnel || !sv.ThroughTunnel || len(sv.PublicIPs) > 0 {
		t.Fatalf("server = %+v; want a tunnel server without public IPs", sv)
	}
	after, err := p.c.GenerateDomain(p.ctx, testSystem, api)
	if err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{before.Domain.Hostname, after.Domain.Hostname} {
		if r := p.record(host); r.Status != apitypes.DNSReady || r.Server != cp {
			t.Fatalf("record of %s = %+v", host, r)
		}
	}
	tunnelOnly := map[string]bool{}
	waitFor(t, func() bool {
		clear(tunnelOnly)
		for _, rt := range p.rt.Routes() {
			for _, h := range rt.Hostnames {
				tunnelOnly[h] = rt.TunnelOnly
			}
		}
		return tunnelOnly[before.Domain.Hostname] && tunnelOnly[after.Domain.Hostname]
	})
	if tunnelOnly["api.example.com"] {
		t.Fatal("api.example.com is served to the tunnel only; its DNS isn't Dock's")
	}
	elsewhere := "apps.elsewhere.dev"
	if _, err := p.c.UpdateServer(p.ctx, testSystem, cp, apitypes.UpdateServerRequest{BaseDomain: &elsewhere}); CodeOf(err) != apitypes.CodeValidation {
		t.Fatalf("a base domain outside the zones while through the tunnel: %v", err)
	}

	tunnel = false
	if sv, err = p.c.UpdateServer(p.ctx, testSystem, cp, apitypes.UpdateServerRequest{Tunnel: &tunnel}); err != nil {
		t.Fatal(err)
	}
	if sv.Ingress != apitypes.IngressDirect || sv.ThroughTunnel {
		t.Fatalf("back: server = %+v", sv)
	}
}

// TestStatusPagesThroughTunnel sends the control plane through its
// tunnel: a page made before gets a record for its address, one made
// after too, and so does a custom hostname under the base domain, which
// shows as Dock's record. Removing the hostname deletes its record only.
func TestStatusPagesThroughTunnel(t *testing.T) {
	t.Parallel()
	p, _ := cfPool(t, "tempo.run")
	local, err := p.store.GetLocalServer(p.ctx)
	if err != nil {
		t.Fatal(err)
	}
	base := "apps.tempo.run"
	if _, err := p.c.UpdateServer(p.ctx, testSystem, local.Name, apitypes.UpdateServerRequest{BaseDomain: &base}); err != nil {
		t.Fatal(err)
	}
	before, err := p.c.CreateStatusPage(p.ctx, testSystem, apitypes.CreateStatusPageRequest{Slug: "before"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.c.SetServerTunnel(p.ctx, testSystem, local.Name, apitypes.ServerTunnelRequest{Action: "create"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return p.c.managedTunnel(local.ID) != "" })
	if _, err := p.c.UpdateServer(p.ctx, testSystem, local.Name, apitypes.UpdateServerRequest{Tunnel: new(true)}); err != nil {
		t.Fatal(err)
	}
	after, err := p.c.CreateStatusPage(p.ctx, testSystem, apitypes.CreateStatusPageRequest{Slug: "after"})
	if err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{before.Address, after.Address} {
		if r := p.record(host); r.Status != apitypes.DNSReady || r.Server != local.Name {
			t.Fatalf("record of %s = %+v", host, r)
		}
	}

	const custom = "status.apps.tempo.run"
	page, err := p.c.UpdateStatusPage(p.ctx, testSystem, "after", apitypes.UpdateStatusPageRequest{Hostname: new(custom)})
	if err != nil {
		t.Fatal(err)
	}
	if r := p.record(custom); r.Status != apitypes.DNSReady {
		t.Fatalf("record of %s = %+v", custom, r)
	}
	if page, err = p.c.GetStatusPage(p.ctx, testSystem, "after"); err != nil || page.Hostname == nil || page.Hostname.DNS == nil || len(page.Hostname.Records) > 0 {
		t.Fatalf("hostname = %+v, %v; want Dock's record and none to add", page.Hostname, err)
	}

	if _, err := p.c.UpdateStatusPage(p.ctx, testSystem, "after", apitypes.UpdateStatusPageRequest{Hostname: new("")}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		list, err := p.c.ListCloudflareRecords(p.ctx, testSystem)
		if err != nil {
			t.Fatal(err)
		}
		return !slices.ContainsFunc(list, func(r apitypes.CloudflareRecord) bool { return r.Hostname == custom })
	})
	if r := p.record(after.Address); r.Status != apitypes.DNSReady {
		t.Fatalf("the page's own record went with its hostname: %+v", r)
	}
}

// TestStatusPageRecordsFollowTheControlPlane has a page's records, its own
// address's and a custom hostname's in another zone, still go to the server
// the control plane ran on before (dock admin restore --onto-node), then to
// one removed since: they are sent to this one's tunnel.
func TestStatusPageRecordsFollowTheControlPlane(t *testing.T) {
	t.Parallel()
	p, cf := cfPool(t, "tempo.run", "tempo.dev")
	local, err := p.store.GetLocalServer(p.ctx)
	if err != nil {
		t.Fatal(err)
	}
	homelab := p.ids["homelab"]
	if _, err := p.c.UpdateServer(p.ctx, testSystem, local.Name, apitypes.UpdateServerRequest{BaseDomain: new("apps.tempo.run")}); err != nil {
		t.Fatal(err)
	}
	for _, server := range []string{local.Name, "homelab"} {
		if _, err := p.c.SetServerTunnel(p.ctx, testSystem, server, apitypes.ServerTunnelRequest{Action: "create"}); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, func() bool { return p.c.managedTunnel(local.ID) != "" && p.c.managedTunnel(homelab) != "" })
	if _, err := p.c.UpdateServer(p.ctx, testSystem, local.Name, apitypes.UpdateServerRequest{Tunnel: new(true)}); err != nil {
		t.Fatal(err)
	}
	const custom = "status.tempo.dev"
	page, err := p.c.CreateStatusPage(p.ctx, testSystem, apitypes.CreateStatusPageRequest{Slug: "main"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.c.UpdateStatusPage(p.ctx, testSystem, "main", apitypes.UpdateStatusPageRequest{Hostname: new(custom)}); err != nil {
		t.Fatal(err)
	}
	hosts := []string{page.Address, custom}
	goesTo := func(host string, server int64) bool {
		rs := cf.Named(host)
		return len(rs) == 1 && rs[0].Content == p.c.managedTunnel(server)
	}
	save := func(host string, server *int64) {
		row, err := p.store.GetCloudflareRecord(p.ctx, host)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := p.store.SaveStatusPageRecord(p.ctx, store.SaveStatusPageRecordParams{Hostname: host, StatusPageID: row.StatusPageID,
			ServerID: server, ConnectionID: row.ConnectionID, ZoneID: row.ZoneID, UpdatedAt: now()}); err != nil {
			t.Fatal(err)
		}
	}
	for _, removed := range []bool{false, true} {
		for _, host := range hosts {
			save(host, &homelab)
		}
		p.c.kickCloudflare()
		for _, host := range hosts {
			waitFor(t, func() bool { return goesTo(host, homelab) })
			p.record(host)
			if removed {
				save(host, nil)
			}
		}
		p.c.syncStatusRecords()
		for _, host := range hosts {
			if r := p.record(host); r.Status != apitypes.DNSReady || r.Server != local.Name || !goesTo(host, local.ID) {
				t.Errorf("server removed %v: record of %s = %+v, in Cloudflare %+v", removed, host, r, cf.Named(host))
			}
		}
	}
}

// TestTunnelDomainWaitsForItsRecord checks a domain Dock routes through a
// tunnel only once its record and route are ready (a lookup before then
// is cached as "no such name" by resolvers), saying meanwhile that the
// route is being set up. Then it is checked at its zone's name servers,
// every 2 s instead of on the backoff, so it is active seconds later.
func TestTunnelDomainWaitsForItsRecord(t *testing.T) {
	t.Parallel()
	p, cf := cfPool(t, "tempo.run")
	lab := p.rts[p.ids["homelab"]]
	creating, blocked := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(blocked) })
	t.Cleanup(release) // before the fake Cloudflare's, which waits for its handler
	cf.Mu.Lock()
	cf.Fail = func(r *http.Request) (int, int) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/dns_records") {
			cf.Fail = nil
			close(creating)
			<-blocked
		}
		return 0, 0
	}
	cf.Mu.Unlock()
	var fails atomic.Int32
	fails.Store(1) // the first check after the record is made doesn't pass yet
	lab.SetDomainCheck(func(string) node.DomainCheck {
		if fails.Add(-1) >= 0 {
			return node.DomainCheck{Error: "not through the tunnel yet"}
		}
		return node.DomainCheck{DNSOK: true, CertificateOK: true}
	})
	web := p.createService("staging", "web", apitypes.CreateServiceRequest{})
	if err := p.fromCloudflare(web, "shop.tempo.run"); err != nil {
		t.Fatal(err)
	}
	domain := func() apitypes.Domain {
		doms, err := p.c.ListDomains(p.ctx, testSystem, web)
		if err != nil || len(doms) != 1 {
			t.Fatalf("domains = %+v, %v", doms, err)
		}
		return doms[0]
	}
	<-creating
	waitFor(t, func() bool { return strings.Contains(domain().StatusReason, "setting up its route") })
	if checks := lab.DomainChecks(); len(checks) != 0 {
		t.Fatalf("checked before its record was made: %v", checks)
	}

	release()
	ready := time.Now()
	// Without the 2 s rechecks, the second check would come 5 s after
	// the first one, made when the domain was added, and 10 s after that.
	for domain().Status != apitypes.DomainActive {
		if time.Since(ready) > 8*time.Second {
			t.Fatalf("not active 8 s after its record: %+v, checks %v", domain(), lab.DomainChecks())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if checks := lab.DomainChecks(); len(checks) != 2 || checks[0] != "shop.tempo.run zone=tempo.run" {
		t.Fatalf("checks = %v; want two at the zone tempo.run", checks)
	}
}

// TestWildcardDomain adds *.tempo.run to a service: from Cloudflare even
// when typed, as one proxied CNAME to the tunnel, checked at a random
// name under it. Wildcards Dock can't serve are refused with why, and
// removing it removes its record.
func TestWildcardDomain(t *testing.T) {
	t.Parallel()
	p, cf := cfPool(t, "tempo.run")
	lab := p.rts[p.ids["homelab"]]
	web := p.createService("staging", "web", apitypes.CreateServiceRequest{})
	for host, want := range map[string]string{
		"*.shop.tempo.run": "covers *.tempo.run only",
		"*.example.com":    "isn't in a Cloudflare zone",
		"*.*.tempo.run":    "single *",
		"a.*.tempo.run":    "single *",
	} {
		if err := p.fromCloudflare(web, host); CodeOf(err) != apitypes.CodeValidation || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v; want %q", host, err, want)
		}
	}
	if _, err := p.c.AddDomain(p.ctx, testSystem, web, apitypes.AddDomainRequest{Hostname: "*.tempo.run", RedirectTo: "tempo.run"}); CodeOf(err) != apitypes.CodeValidation {
		t.Errorf("wildcard redirect: %v", err)
	}
	if _, err := p.c.AddDomain(p.ctx, testSystem, web, apitypes.AddDomainRequest{Hostname: "*.Tempo.run"}); err != nil {
		t.Fatal(err)
	}
	if r := p.record("*.tempo.run"); r.Status != apitypes.DNSReady {
		t.Fatalf("record = %+v", r)
	}
	if recs := cf.Named("*.tempo.run"); len(recs) != 1 || recs[0].Type != "CNAME" || !recs[0].Proxied {
		t.Fatalf("Cloudflare has %+v", recs)
	}
	waitFor(t, func() bool {
		doms, err := p.c.ListDomains(p.ctx, testSystem, web)
		return err == nil && len(doms) == 1 && doms[0].Status == apitypes.DomainActive
	})
	checks := lab.DomainChecks()
	if len(checks) == 0 || !strings.HasPrefix(checks[0], "dock-check-") || !strings.HasSuffix(checks[0], ".tempo.run zone=tempo.run") {
		t.Fatalf("checks = %v; want a random name under tempo.run", checks)
	}

	if err := p.c.RemoveDomain(p.ctx, testSystem, web, "*.tempo.run"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return len(cf.Named("*.tempo.run")) == 0 })
	base := "tempo.run"
	if _, err := p.c.UpdateServer(p.ctx, testSystem, "homelab", apitypes.UpdateServerRequest{BaseDomain: &base}); err != nil {
		t.Fatal(err)
	}
	if err := p.fromCloudflare(web, "*.tempo.run"); CodeOf(err) != apitypes.CodeHostnameTaken {
		t.Errorf("wildcard over the base domain: %v", err)
	}
}

// TestWildcardTunnelRoute adds a wildcard's rule to an adopted tunnel
// after its exact hostnames (Dock's and the tunnel's own, also behind
// another wildcard), ahead of the catch-all, so cloudflared keeps
// sending those where they went.
func TestWildcardTunnelRoute(t *testing.T) {
	t.Parallel()
	p, cf := cfPool(t, "tempo.run")
	web := p.createService("staging", "web", apitypes.CreateServiceRequest{})
	dash := cf.AddTunnel("homelab", "cloudflare")
	cf.Mu.Lock()
	dash.Config = &cloudflare.TunnelConfig{Ingress: []cloudflare.IngressRule{
		{Hostname: "*.other.dev", Service: "http://localhost:4000"},
		{Hostname: "app.tempo.run", Service: "http://localhost:3000"},
		{Service: "http_status:404"},
	}}
	cf.Mu.Unlock()
	p.tunnelMode(dash.Hostname())
	for _, host := range []string{"shop.tempo.run", "*.tempo.run"} {
		if err := p.fromCloudflare(web, host); err != nil {
			t.Fatalf("%s: %v", host, err)
		}
		p.record(host)
	}
	cf.Mu.Lock()
	var got []string
	for _, r := range dash.Config.Ingress {
		got = append(got, r.Hostname)
	}
	cf.Mu.Unlock()
	if s := strings.Join(got, " "); s != "shop.tempo.run *.other.dev app.tempo.run *.tempo.run " {
		t.Fatalf("tunnel rules = %q", s)
	}
}
