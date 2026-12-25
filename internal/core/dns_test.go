package core

import (
	"context"
	"crypto/tls"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/config"
	"github.com/NordTempo/tempoDock/internal/dnsprovider"
)

// memDNS is a DNS provider in memory: its zones, and per name and type
// the values there. With deny set it refuses every call as bad
// credentials do.
type memDNS struct {
	mu      sync.Mutex
	zones   []dnsprovider.Zone
	records map[string]map[string][]string
	deny    bool
	token   string
	// failAfterAdd makes the next Add store its values, then fail as a
	// call whose answer never came back does.
	failAfterAdd bool
	// duringAdd runs once inside the next Add, after it stored its values.
	duringAdd func()
}

func newMemDNS(zones ...string) *memDNS {
	m := &memDNS{records: map[string]map[string][]string{}}
	for _, z := range zones {
		m.zones = append(m.zones, dnsprovider.Zone{ID: "z-" + z, Name: z})
	}
	return m
}

func (m *memDNS) denied(op string) error {
	if m.deny {
		return &dnsprovider.Error{Kind: dnsprovider.Hetzner, Op: op, Status: http.StatusUnauthorized, Message: "invalid token"}
	}
	return nil
}

func (m *memDNS) Zones(context.Context) ([]dnsprovider.Zone, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.zones), m.denied("list zones")
}

func (m *memDNS) Records(_ context.Context, _ dnsprovider.Zone, name string) ([]dnsprovider.Record, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []dnsprovider.Record
	for typ, vs := range m.records[name] {
		out = append(out, dnsprovider.Record{Type: typ, Values: slices.Clone(vs)})
	}
	return out, m.denied("read records")
}

func (m *memDNS) Add(_ context.Context, _ dnsprovider.Zone, name, typ string, values []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.denied("add records"); err != nil {
		return err
	}
	if m.records[name] == nil {
		m.records[name] = map[string][]string{}
	}
	m.records[name][typ] = append(m.records[name][typ], values...)
	if f := m.duringAdd; f != nil {
		m.duringAdd = nil
		f()
	}
	if m.failAfterAdd {
		m.failAfterAdd = false
		return &dnsprovider.Error{Kind: dnsprovider.Hetzner, Op: "add records", Status: http.StatusBadGateway, Message: "bad gateway"}
	}
	return nil
}

func (m *memDNS) Remove(_ context.Context, _ dnsprovider.Zone, name, typ string, values []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.denied("remove records"); err != nil {
		return err
	}
	m.records[name][typ] = slices.DeleteFunc(m.records[name][typ], func(v string) bool { return slices.Contains(values, v) })
	return nil
}

func (m *memDNS) at(name, typ string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.records[name][typ])
}

func (m *memDNS) set(name, typ string, values ...string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.records[name] == nil {
		m.records[name] = map[string][]string{}
	}
	m.records[name][typ] = values
}

// dnsHarness is a harness whose DNS connections all reach m, and the
// platform's Hetzner connection "hz" to it, shared with orgs.
func dnsHarness(t *testing.T, m *memDNS) *harness {
	t.Helper()
	h := newHarness(t)
	h.opts.NewDNSProvider = func(_ dnsprovider.Kind, cr dnsprovider.Credentials) (dnsprovider.Provider, error) {
		m.mu.Lock()
		m.token = cr.Token
		m.mu.Unlock()
		return m, nil
	}
	h.restart()
	if _, err := h.c.AddDNS(h.ctx, testSystem, true, apitypes.CreateDNSConnectionRequest{
		Name: "hz", Provider: dnsprovider.Hetzner, Credentials: apitypes.DNSCredentials{Token: "tok"}, Shared: true,
	}); err != nil {
		t.Fatal(err)
	}
	return h
}

func (h *harness) domainDNS(ref ServiceRef, host string) *apitypes.DomainDNS {
	h.t.Helper()
	doms, err := h.c.ListDomains(h.ctx, testSystem, ref)
	if err != nil {
		h.t.Fatal(err)
	}
	for _, d := range doms {
		if d.Hostname == host {
			return d.DNS
		}
	}
	return nil
}

// TestDNSProviderDomain: a domain from a provider's zone gets an A record
// to the server's address next to the values Dock didn't add, follows the
// address when it changes, and takes only its own value away when
// removed. A name another record points elsewhere is refused.
func TestDNSProviderDomain(t *testing.T) {
	t.Parallel()
	m := newMemDNS("example.com")
	m.set("shop.example.com", "TXT", `"verify=1"`)
	m.set("www.example.com", "A", "198.51.100.7")
	h := dnsHarness(t, m)
	web := h.service("web", apitypes.CreateServiceRequest{Image: "app:1"})

	zones, err := h.c.ListDNSZones(h.ctx, testSystem)
	if err != nil || len(zones) != 1 || zones[0] != (apitypes.DNSZone{Name: "example.com", Provider: "hetzner", Connection: "hz", Platform: true}) {
		t.Fatalf("zones = %+v, %v", zones, err)
	}

	if _, err := h.c.AddDomain(h.ctx, testSystem, web, apitypes.AddDomainRequest{Hostname: "www.example.com", DNS: true}); CodeOf(err) != apitypes.CodeHostnameTaken || !strings.Contains(err.Error(), "198.51.100.7") {
		t.Fatalf("a name pointing elsewhere: %v", err)
	}
	if _, err := h.c.AddDomain(h.ctx, testSystem, web, apitypes.AddDomainRequest{Hostname: "shop.example.com", DNS: true}); err != nil {
		t.Fatal(err)
	}
	h.until("the A record", func() bool {
		d := h.domainDNS(web, "shop.example.com")
		return d != nil && d.Status == apitypes.DNSReady
	})
	if d := h.domainDNS(web, "shop.example.com"); d.Provider != "hetzner" || d.Zone != "example.com" || d.Connection != "hz" {
		t.Errorf("domain DNS = %+v", d)
	}
	if a, txt := m.at("shop.example.com", "A"), m.at("shop.example.com", "TXT"); !slices.Equal(a, []string{"203.0.113.10"}) || len(txt) != 1 {
		t.Fatalf("A %v, TXT %v", a, txt)
	}

	m.set("shop.example.com", "A", "203.0.113.10", "198.51.100.9")
	h.reconfigure(func(c *config.Config) { c.PublicIP = "203.0.113.11" })
	h.until("the new address", func() bool {
		return slices.Equal(m.at("shop.example.com", "A"), []string{"198.51.100.9", "203.0.113.11"})
	})

	if err := h.c.RemoveDomain(h.ctx, testSystem, web, "shop.example.com"); err != nil {
		t.Fatal(err)
	}
	h.until("the record removed", func() bool { return slices.Equal(m.at("shop.example.com", "A"), []string{"198.51.100.9"}) })
	if txt := m.at("shop.example.com", "TXT"); len(txt) != 1 {
		t.Errorf("TXT after removal: %v", txt)
	}
}

// TestDNSProviderAddFailedAfterWriting: a value the provider stored
// before the call failed is still Dock's, and goes with the domain.
func TestDNSProviderAddFailedAfterWriting(t *testing.T) {
	t.Parallel()
	m := newMemDNS("example.com")
	m.failAfterAdd = true
	h := dnsHarness(t, m)
	web := h.service("web", apitypes.CreateServiceRequest{Image: "app:1"})
	if _, err := h.c.AddDomain(h.ctx, testSystem, web, apitypes.AddDomainRequest{Hostname: "shop.example.com", DNS: true}); err != nil {
		t.Fatal(err)
	}
	h.until("the failed attempt", func() bool {
		d := h.domainDNS(web, "shop.example.com")
		return d != nil && strings.Contains(d.Reason, "bad gateway")
	})
	if err := h.c.RemoveDomain(h.ctx, testSystem, web, "shop.example.com"); err != nil {
		t.Fatal(err)
	}
	h.until("the stored value removed", func() bool { return len(m.at("shop.example.com", "A")) == 0 })
}

// TestDNSProviderAddOutlivesItsPass: a value the provider took while the
// daemon was stopping, or while the record was asked for again, is still
// Dock's afterwards and goes with the domain.
func TestDNSProviderAddOutlivesItsPass(t *testing.T) {
	t.Parallel()
	for name, during := range map[string]func(h *harness) func(){
		"daemon stops": func(h *harness) func() { return h.c.cancel },
		"record asked again": func(h *harness) func() {
			c := h.c
			return func() { c.dnsConns.RetryServer(context.Background(), c.localID) }
		},
	} {
		t.Run(name, func(t *testing.T) {
			m := newMemDNS("example.com")
			h := dnsHarness(t, m)
			web := h.service("web", apitypes.CreateServiceRequest{Image: "app:1"})
			m.mu.Lock()
			m.duringAdd = during(h)
			m.mu.Unlock()
			if _, err := h.c.AddDomain(h.ctx, testSystem, web, apitypes.AddDomainRequest{Hostname: "shop.example.com", DNS: true}); err != nil {
				t.Fatal(err)
			}
			h.until("the value added", func() bool { return len(m.at("shop.example.com", "A")) == 1 })
			h.restart()
			if err := h.c.RemoveDomain(h.ctx, testSystem, web, "shop.example.com"); err != nil {
				t.Fatal(err)
			}
			h.until("the value removed", func() bool { return len(m.at("shop.example.com", "A")) == 0 })
		})
	}
}

// TestDNSProviderDenied: once the provider refuses the credentials the
// connection is invalid, its alert opens and its records wait; new
// credentials resume them and resolve the alert.
func TestDNSProviderDenied(t *testing.T) {
	t.Parallel()
	m := newMemDNS("example.com")
	h := dnsHarness(t, m)
	web := h.service("web", apitypes.CreateServiceRequest{Image: "app:1"})
	if _, err := h.c.AddDomain(h.ctx, testSystem, web, apitypes.AddDomainRequest{Hostname: "shop.example.com", DNS: true}); err != nil {
		t.Fatal(err)
	}
	h.until("the A record", func() bool { return len(m.at("shop.example.com", "A")) == 1 })

	m.mu.Lock()
	m.deny = true
	m.mu.Unlock()
	h.reconfigure(func(c *config.Config) { c.PublicIP = "203.0.113.11" })
	conns, _ := h.c.ListDNS(h.ctx, testSystem, true)
	h.until("the connection invalid", func() bool {
		conns, _ = h.c.ListDNS(h.ctx, testSystem, true)
		return conns[0].Status == apitypes.CloudflareInvalid
	})
	if !strings.Contains(conns[0].StatusReason, "dock dns set hz --platform --credentials-stdin") {
		t.Errorf("reason = %q", conns[0].StatusReason)
	}
	h.openAlert("dns:1", true)

	m.mu.Lock()
	m.deny = false
	m.mu.Unlock()
	if _, err := h.c.UpdateDNS(h.ctx, testSystem, true, "hz", apitypes.UpdateDNSConnectionRequest{Credentials: &apitypes.DNSCredentials{Token: "tok2"}}); err != nil {
		t.Fatal(err)
	}
	h.until("the new address", func() bool { return slices.Equal(m.at("shop.example.com", "A"), []string{"203.0.113.11"}) })
	h.openAlert("dns:1", false)
	if m.token != "tok2" {
		t.Errorf("worker signed in with %q", m.token)
	}
}

// TestWildcardFromDNSProvider: a base domain in a provider's zone gets
// its wildcard through TXT records Dock adds there and removes after.
func TestWildcardFromDNSProvider(t *testing.T) {
	t.Parallel()
	m := newMemDNS("apps.test")
	h := dnsHarness(t, m)
	h.until("the certificate", func() bool { return len(h.rt.Certificates()) == 1 })
	got := h.rt.Certificates()[0]
	if !slices.Equal(got.Names, []string{"*.apps.test", "apps.test"}) {
		t.Fatalf("certificate names %v", got.Names)
	}
	if _, err := tls.X509KeyPair(got.ChainPEM, got.KeyPEM); err != nil {
		t.Fatal(err)
	}
	if left := m.at("_acme-challenge.apps.test", "TXT"); len(left) != 0 {
		t.Errorf("challenge records left behind: %v", left)
	}
	if !slices.Equal(h.ca.waited, []string{"apps.test"}) {
		t.Errorf("waited in %v", h.ca.waited)
	}
}
