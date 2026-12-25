package core

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/acmedns"
	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/cloudflare/cloudflaretest"
	"github.com/NordTempo/tempoDock/internal/core/hostcerts"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

const homeHost = "app.home.example.com"

// homeHarness is a harness where every name resolves to the server's
// private address and works once the server has a certificate for it. The
// fake Cloudflare holds home.example.com; connect adds the platform's
// connection to it, not shared with orgs, and returns once the certificate
// worker won't retry a later failure because of it.
func homeHarness(t *testing.T, zones ...string) (*harness, *cloudflaretest.Server, func()) {
	t.Helper()
	h := newHarness(t)
	cf := cloudflaretest.New(t, append(zones, "home.example.com")...)
	h.opts.CloudflareAPI = cf.URL
	h.rt.SetDomainCheck(func(host string) node.DomainCheck {
		return node.DomainCheck{ResolvedIPs: []string{"192.168.1.20"}, DNSOK: true, Private: true, CertificateOK: h.certified(host)}
	})
	h.restart()
	return h, cf, func() {
		t.Helper()
		if _, err := h.c.AddCloudflare(h.ctx, testSystem, true, apitypes.CreateCloudflareRequest{Name: "home", Token: cloudflaretest.Token}); err != nil {
			t.Fatal(err)
		}
		h.until("the certificate worker to take up the new connection", func() bool { return len(h.c.wild.kick) == 0 })
	}
}

func (h *harness) certified(host string) bool {
	return slices.ContainsFunc(h.rt.Certificates(), func(c node.Certificate) bool { return slices.Equal(c.Names, []string{host}) })
}

func (h *harness) domainOf(ref ServiceRef, host string) apitypes.Domain {
	h.t.Helper()
	doms, err := h.c.ListDomains(h.ctx, testSystem, ref)
	if err != nil {
		h.t.Fatal(err)
	}
	i := slices.IndexFunc(doms, func(d apitypes.Domain) bool { return d.Hostname == host })
	if i < 0 {
		h.t.Fatalf("no domain %s in %+v", host, doms)
	}
	return doms[i]
}

// A proved name at a private address gets a certificate for just that
// name through the platform's zone that holds it. It survives a restart,
// and goes with the domain.
func TestHomeNameCertificate(t *testing.T) {
	h, cf, connect := homeHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{Image: "app:1"})
	h.deploy(web, "app:1")
	if _, err := h.c.AddDomain(h.ctx, testSystem, web, apitypes.AddDomainRequest{Hostname: homeHost}); err != nil {
		t.Fatal(err)
	}
	h.until("the way to a certificate", func() bool {
		d := h.domainOf(web, homeHost)
		return d.Status == apitypes.DomainError && strings.Contains(d.StatusReason, "dock dns add")
	})
	if n := h.ca.obtained(); n != 0 {
		t.Fatalf("%d orders without a zone", n)
	}
	// Adding it again below then differs from the domain it was.
	if _, err := h.store.DB.ExecContext(h.ctx, "UPDATE domains SET created_at = ?", time.Now().UTC().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}

	connect()
	h.until("the certificate", func() bool { return h.domainOf(web, homeHost).Status == apitypes.DomainActive })
	if left := cf.Named("_acme-challenge." + homeHost); len(left) != 0 {
		t.Errorf("challenge records left behind: %+v", left)
	}
	if ok, err := h.c.AllowCertificate(h.ctx, homeHost); err != nil || ok {
		t.Errorf("Caddy may still ask Let's Encrypt: %v, %v", ok, err)
	}
	h.restart()
	h.until("the certificate after a restart", func() bool { return h.certified(homeHost) })
	if n := h.ca.obtained(); n != 1 {
		t.Errorf("%d orders, want 1", n)
	}

	if err := h.c.RemoveDomain(h.ctx, testSystem, web, homeHost); err != nil {
		t.Fatal(err)
	}
	if h.certified(homeHost) {
		t.Error("the certificate is still served")
	}
	if rows, err := h.store.ListDomainCertificates(h.ctx); err != nil || len(rows) != 0 {
		t.Errorf("kept %+v, %v", rows, err)
	}
	if _, err := h.c.AddDomain(h.ctx, testSystem, web, apitypes.AddDomainRequest{Hostname: homeHost}); err != nil {
		t.Fatal(err)
	}
	h.until("a certificate of its own when it's added again", func() bool { return h.certified(homeHost) && h.ca.obtained() == 2 })
}

// A base domain set on a name with a certificate of its own takes over:
// Caddy refuses every route when two certificates name one host.
func TestHomeNameBecomesBaseDomain(t *testing.T) {
	h, _, connect := homeHarness(t)
	const base = "home.example.com"
	connect()
	web := h.service("web", apitypes.CreateServiceRequest{Image: "app:1"})
	h.deploy(web, "app:1")
	if _, err := h.c.AddDomain(h.ctx, testSystem, web, apitypes.AddDomainRequest{Hostname: base}); err != nil {
		t.Fatal(err)
	}
	h.until("its own certificate", func() bool { return h.certified(base) })
	srv, err := h.store.GetLocalServer(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.UpdateServer(h.ctx, testSystem, srv.Name, apitypes.UpdateServerRequest{BaseDomain: new(base)}); err != nil {
		t.Fatal(err)
	}
	h.until("the wildcard alone", func() bool {
		certs := h.rt.Certificates()
		return len(certs) == 1 && slices.Contains(certs[0].Names, "*."+base)
	})
}

// A certificate that ended while no zone held the name isn't forgotten:
// its organization is told, and connecting the zone again gets another.
func TestHomeNameCertificateExpires(t *testing.T) {
	h, _, connect := homeHarness(t)
	connect()
	web := h.service("web", apitypes.CreateServiceRequest{Image: "app:1"})
	h.deploy(web, "app:1")
	if _, err := h.c.AddDomain(h.ctx, testSystem, web, apitypes.AddDomainRequest{Hostname: homeHost}); err != nil {
		t.Fatal(err)
	}
	h.until("the certificate", func() bool {
		events, err := h.c.ListAudit(h.ctx, testSystem, AuditFilter{Action: "certificate.issue", Limit: 1})
		return err == nil && len(events) == 1 && h.certified(homeHost)
	})
	h.c.cf.mu.Lock()
	zones := h.c.cf.zones
	h.c.cf.zones = nil
	h.c.cf.mu.Unlock()
	ended := time.Now().UTC().Add(-time.Second)
	if _, err := h.store.DB.ExecContext(h.ctx, "UPDATE domain_certificates SET not_before = ?, not_after = ?", ended.Add(-h.ca.lifetime), ended); err != nil {
		t.Fatal(err)
	}
	h.until("its end", func() bool {
		h.c.hostCerts.Pass(h.ctx, true)
		return !h.certified(homeHost)
	})
	rows, err := h.store.ListDomainCertificates(h.ctx)
	if err != nil || len(rows) != 1 || rows[0].Chain == "" {
		t.Fatalf("forgot it: %+v, %v", rows, err)
	}
	if a := h.openAlert("domain-certificate:"+strconv.FormatInt(rows[0].DomainID, 10), true); !strings.Contains(a.Message, "so https fails there") {
		t.Errorf("alert %+v", a)
	}
	h.c.cf.mu.Lock()
	h.c.cf.zones = zones
	h.c.cf.mu.Unlock()
	h.c.kickWildcards()
	h.until("another", func() bool { return h.certified(homeHost) })
}

// turnsHost refuses every order and notes whose it was. paused is a
// domain whose provider wants no calls now.
type turnsHost struct {
	hostcerts.Host
	paused string
	asked  []string
}

func (h *turnsHost) Needs(context.Context, hostcerts.Domain) (bool, error) { return true, nil }
func (h *turnsHost) Zoned(int64, string) bool                              { return true }
func (h *turnsHost) Check(context.Context, hostcerts.Domain)               {}
func (h *turnsHost) Order(_ context.Context, _ int64, names []string, _ int64) (acmedns.Certificate, *hostcerts.Failure) {
	h.asked = append(h.asked, names[0])
	if names[0] == h.paused {
		return acmedns.Certificate{}, &hostcerts.Failure{Paused: new(now().Add(time.Hour))}
	}
	return acmedns.Certificate{}, &hostcerts.Failure{Reason: "no"}
}

// Organizations take turns, and a paused provider takes none.
func TestHomeNameCertificatesTakeTurns(t *testing.T) {
	h, _, _ := homeHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{Image: "app:1"})
	h.deploy(web, "app:1")
	org, err := h.store.CreateOrg(h.ctx, store.CreateOrgParams{Slug: "other", Name: "Other"})
	if err != nil {
		t.Fatal(err)
	}
	other := testSystem.InOrg(org.ID)
	if _, err := h.c.SetOrgEnvironment(h.ctx, other, "production", apitypes.SetOrgEnvironmentRequest{AnyServer: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.CreateProject(h.ctx, other, apitypes.CreateProjectRequest{Name: "blog"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.CreateService(h.ctx, other, EnvRef{"blog", "production"}, apitypes.CreateServiceRequest{Name: "web", Image: "app:1"}); err != nil {
		t.Fatal(err)
	}
	add := func(a Actor, ref ServiceRef, host string) {
		t.Helper()
		if _, err := h.c.AddDomain(h.ctx, a, ref, apitypes.AddDomainRequest{Hostname: host}); err != nil {
			t.Fatal(err)
		}
		if d, err := h.c.CheckDomainNow(h.ctx, a, ref, host); err != nil || d.Status != apitypes.DomainError {
			t.Fatalf("%+v, %v", d, err)
		}
	}
	add(testSystem, web, "a.home.example.com")
	add(testSystem, web, "b.home.example.com")
	add(testSystem, web, "c.home.example.com")
	add(other, ServiceRef{"blog", "production", "web"}, "d.home.example.com")

	host := &turnsHost{paused: "a.home.example.com"}
	s := hostcerts.New(hostcerts.Deps{Store: h.store, Log: h.c.log, Host: host, Alerts: h.c.alerting, Box: h.c.box, Sealed: sealedDomainCertKey})
	s.Pass(h.ctx, false)
	s.Pass(h.ctx, false)
	if want := []string{"a.home.example.com", "b.home.example.com", "d.home.example.com"}; !slices.Equal(host.asked, want) {
		t.Errorf("asked for %v, want %v", host.asked, want)
	}
}

// Nothing is ordered for a home name that works without Dock's help, as
// behind a proxy with its own certificate, or that points at another
// machine.
func TestHomeNameCertificateOnlyWhereMissing(t *testing.T) {
	for name, check := range map[string]node.DomainCheck{
		"served by a proxy": {ResolvedIPs: []string{"192.168.1.30"}, DNSOK: true, Private: true, CertificateOK: true},
		"another machine":   {ResolvedIPs: []string{"10.0.0.5"}, Private: true, Error: "it points elsewhere"},
	} {
		t.Run(name, func(t *testing.T) {
			h, _, connect := homeHarness(t)
			h.rt.SetDomainCheck(func(string) node.DomainCheck { return check })
			web := h.service("web", apitypes.CreateServiceRequest{Image: "app:1"})
			h.deploy(web, "app:1")
			if _, err := h.c.AddDomain(h.ctx, testSystem, web, apitypes.AddDomainRequest{Hostname: homeHost}); err != nil {
				t.Fatal(err)
			}
			if d, err := h.c.CheckDomainNow(h.ctx, testSystem, web, homeHost); err != nil || !d.Private {
				t.Fatalf("%+v, %v", d, err)
			}
			connect()
			h.c.hostCerts.Pass(h.ctx, true)
			if n := h.ca.obtained(); n != 0 {
				t.Errorf("%d orders, want none", n)
			}
		})
	}
}

// Nothing is ordered for a name its organization hasn't proved, whoever's
// zone holds it and wherever it points.
func TestHomeNameCertificateNeedsProof(t *testing.T) {
	h, _, connect := homeHarness(t)
	connect()
	web := h.service("web", apitypes.CreateServiceRequest{Image: "app:1"})
	h.deploy(web, "app:1")
	member := Actor{Name: "ci", Kind: "token", OrgID: 1, Scope: apitypes.ScopeAdmin}
	if _, err := h.c.AddDomain(h.ctx, member, web, apitypes.AddDomainRequest{Hostname: homeHost}); err != nil {
		t.Fatal(err)
	}
	d, err := h.c.CheckDomainNow(h.ctx, member, web, homeHost)
	if err != nil {
		t.Fatal(err)
	}
	if d.Verified || d.Private || d.Status != apitypes.DomainWaitingForDNS {
		t.Fatalf("unproved: %+v", d)
	}
	h.c.hostCerts.Pass(h.ctx, true)
	if n := h.ca.obtained(); n != 0 || h.certified(homeHost) {
		t.Fatalf("%d orders for an unproved name", n)
	}

	h.dns.set("_dock-challenge."+homeHost, d.Verification.Value)
	if _, err := h.c.CheckDomainNow(h.ctx, member, web, homeHost); err != nil {
		t.Fatal(err)
	}
	h.until("the certificate once proved", func() bool { return h.certified(homeHost) })
}

// A zone Dock can't write to is named on the domain, and a retry after
// the fix gets the certificate.
func TestHomeNameCertificateFails(t *testing.T) {
	h, cf, connect := homeHarness(t)
	fail := func(f func(*http.Request) (int, int)) {
		cf.Mu.Lock()
		cf.Fail = f
		cf.Mu.Unlock()
	}
	fail(func(r *http.Request) (int, int) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/dns_records") {
			return http.StatusForbidden, 0
		}
		return 0, 0
	})
	connect()
	web := h.service("web", apitypes.CreateServiceRequest{Image: "app:1"})
	h.deploy(web, "app:1")
	if _, err := h.c.AddDomain(h.ctx, testSystem, web, apitypes.AddDomainRequest{Hostname: homeHost}); err != nil {
		t.Fatal(err)
	}
	h.until("the failure", func() bool {
		d := h.domainOf(web, homeHost)
		return d.Status == apitypes.DomainError && strings.Contains(d.StatusReason, "a platform operator has to fix it")
	})
	const second = "wiki.home.example.com"
	if _, err := h.c.AddDomain(h.ctx, testSystem, web, apitypes.AddDomainRequest{Hostname: second}); err != nil {
		t.Fatal(err)
	}
	h.until("the second one's failure", func() bool { return strings.Contains(h.domainOf(web, second).StatusReason, "platform operator") })
	if n := h.ca.obtained(); n != 2 {
		t.Errorf("%d orders, want one for each name: a new one retries nothing", n)
	}
	fail(nil)
	if _, err := h.c.RetryCloudflare(h.ctx, testSystem); err != nil {
		t.Fatal(err)
	}
	h.until("the certificate", func() bool { return h.domainOf(web, homeHost).Status == apitypes.DomainActive })
}

// A tenant's name under the base domain says that its wildcard failed, not
// which of the platform's connections it is and how to mend it.
func TestHomeNameUnderBrokenBaseDomain(t *testing.T) {
	h, cf, connect := homeHarness(t, "apps.test")
	cf.Mu.Lock()
	cf.Fail = func(r *http.Request) (int, int) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/dns_records") {
			return http.StatusForbidden, 0
		}
		return 0, 0
	}
	cf.Mu.Unlock()
	connect()
	web := h.service("web", apitypes.CreateServiceRequest{Image: "app:1"})
	h.deploy(web, "app:1")
	if _, err := h.c.AddDomain(h.ctx, testSystem, web, apitypes.AddDomainRequest{Hostname: "wiki.apps.test"}); err != nil {
		t.Fatal(err)
	}
	h.until("the failure", func() bool {
		if _, err := h.c.CheckDomainNow(h.ctx, testSystem, web, "wiki.apps.test"); err != nil {
			t.Fatal(err)
		}
		return h.domainOf(web, "wiki.apps.test").Status == apitypes.DomainError
	})
	if d := h.domainOf(web, "wiki.apps.test"); d.StatusReason != "No certificate, so https fails: "+platformZoneBroken {
		t.Errorf("says %q", d.StatusReason)
	}
}

// Dock orders nothing for a name the base domain's wildcard covers.
func TestHomeNameUnderBaseDomain(t *testing.T) {
	h, _, connect := homeHarness(t, "apps.test")
	web := h.service("web", apitypes.CreateServiceRequest{Image: "app:1"})
	h.deploy(web, "app:1")
	connect()
	h.until("the wildcard", func() bool { return len(h.rt.Certificates()) == 1 })
	if _, err := h.c.AddDomain(h.ctx, testSystem, web, apitypes.AddDomainRequest{Hostname: "wiki.apps.test"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.CheckDomainNow(h.ctx, testSystem, web, "wiki.apps.test"); err != nil {
		t.Fatal(err)
	}
	h.c.hostCerts.Pass(h.ctx, true)
	if n := h.ca.obtained(); n != 1 {
		t.Errorf("%d orders, want the wildcard's only", n)
	}
}

// A certificate that can't be renewed stays served, and its organization
// is told after three failures.
func TestHomeNameCertificateRenewalFails(t *testing.T) {
	h, _, connect := homeHarness(t)
	h.ca.mu.Lock()
	h.ca.backdate, h.ca.succeed = 89*24*time.Hour, 1
	h.ca.mu.Unlock()
	connect()
	web := h.service("web", apitypes.CreateServiceRequest{Image: "app:1"})
	h.deploy(web, "app:1")
	if _, err := h.c.AddDomain(h.ctx, testSystem, web, apitypes.AddDomainRequest{Hostname: homeHost}); err != nil {
		t.Fatal(err)
	}
	for failed := int64(1); failed <= 3; failed++ {
		h.until("a failed renewal", func() bool {
			rows, err := h.store.ListDomainCertificates(h.ctx)
			return err == nil && len(rows) == 1 && rows[0].Attempts == failed
		})
		if failed < 3 {
			if _, err := h.c.RetryCloudflare(h.ctx, testSystem); err != nil {
				t.Fatal(err)
			}
		}
	}
	rows, err := h.store.ListDomainCertificates(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if a := h.openAlert("domain-certificate:"+strconv.FormatInt(rows[0].DomainID, 10), true); !strings.Contains(a.Message, "the CA is down") {
		t.Errorf("alert %+v", a)
	}
	if !h.certified(homeHost) || h.domainOf(web, homeHost).Status != apitypes.DomainActive {
		t.Error("the certificate it has is no longer served")
	}
}

// The zone with the longest name is used, the org's own on a tie, and
// never another org's.
func TestCertZone(t *testing.T) {
	h := newHarness(t)
	zone := func(id string, org int64, name string) cfZone {
		return cfZone{ZoneID: id, Name: name, org: org}
	}
	h.c.cf.mu.Lock()
	h.c.cf.zones = []cfZone{
		zone("other", 2, "app.home.example.com"),
		zone("platform", 0, "home.example.com"),
		zone("own", 1, "example.com"),
		zone("own-tie", 1, "tie.test"),
		zone("platform-tie", 0, "tie.test"),
		zone("other-only", 2, "elsewhere.test"),
	}
	h.c.cf.mu.Unlock()
	for host, want := range map[string]string{
		homeHost: "platform", "www.example.com": "own", "app.tie.test": "own-tie", "app.elsewhere.test": "",
	} {
		got := ""
		if cf, _ := h.c.certZone(1, host); cf != nil {
			got = cf.ZoneID
		}
		if got != want {
			t.Errorf("%s through %q, want %q", host, got, want)
		}
	}
}
