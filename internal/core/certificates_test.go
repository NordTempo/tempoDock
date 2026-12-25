package core

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/alerts"
	"github.com/NordTempo/tempoDock/internal/core/certificates/certtest"
	"github.com/NordTempo/tempoDock/internal/node"
)

// uploaded is the uploaded certificate the fake server loaded for host.
func uploaded(rt interface{ Certificates() []node.Certificate }, host string) (node.Certificate, bool) {
	for _, c := range rt.Certificates() {
		if c.Uploaded && slices.Contains(c.Names, host) {
			return c, true
		}
	}
	return node.Certificate{}, false
}

// TestUploadedCertificate: an upload serves the org's verified domains its
// names cover, by exact hostname, and nothing else; the control plane's
// Caddy gets no on-demand certificate for them; a renewal takes over at
// once and removing it goes back to the old one.
func TestUploadedCertificate(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	p := certtest.New(t)
	web := h.service("web", apitypes.CreateServiceRequest{Image: "app:1", Port: 8080})
	h.deploy(web, "app:1")
	for _, host := range []string{"shop.example.com", "deep.shop.example.com", "elsewhere.test"} {
		if _, err := h.c.AddDomain(h.ctx, testSystem, web, apitypes.AddDomainRequest{Hostname: host}); err != nil {
			t.Fatal(err)
		}
	}
	chain, key := p.Leaf([]string{"*.example.com"}, time.Now().Add(-time.Hour), time.Now().Add(200*24*time.Hour))
	if _, err := h.c.AddCertificate(h.ctx, testSystem, apitypes.AddCertificateRequest{Chain: chain, Key: key, Domain: "elsewhere.test"}); err == nil || !strings.Contains(err.Error(), "not elsewhere.test") {
		t.Fatalf("upload checked against another domain: %v", err)
	}
	first, err := h.c.AddCertificate(h.ctx, testSystem, apitypes.AddCertificateRequest{Chain: chain, Key: key, Domain: "shop.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if first.Status != apitypes.CertificateActive || len(first.Domains) != 1 || first.Domains[0].Hostname != "shop.example.com" || first.Domains[0].Service != "web" {
		t.Fatalf("uploaded %+v", first)
	}
	got, ok := uploaded(h.rt, "shop.example.com")
	if !ok || !slices.Equal(got.Names, []string{"shop.example.com"}) || !strings.Contains(string(got.KeyPEM), "PRIVATE KEY") {
		t.Fatalf("served %+v (%v)", got.Names, ok)
	}
	if allow, err := h.c.AllowCertificate(h.ctx, "shop.example.com"); err != nil || allow {
		t.Errorf("on demand for a covered domain: %v %v", allow, err)
	}
	if allow, _ := h.c.AllowCertificate(h.ctx, "deep.shop.example.com"); !allow {
		t.Error("a name two labels under the wildcard lost its on-demand certificate")
	}
	ds, err := h.c.ListDomains(h.ctx, testSystem, web)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range ds {
		if (d.Certificate != nil) != (d.Hostname == "shop.example.com") {
			t.Errorf("%s shows certificate %+v", d.Hostname, d.Certificate)
		}
	}
	if _, err := h.c.AddCertificate(h.ctx, testSystem, apitypes.AddCertificateRequest{Chain: chain, Key: key}); err == nil || !strings.Contains(err.Error(), "uploaded already") {
		t.Errorf("the same certificate twice: %v", err)
	}

	// A renewal that ends later takes over; the first is then unused.
	chain2, key2 := p.Leaf([]string{"shop.example.com"}, time.Now().Add(-time.Hour), time.Now().Add(400*24*time.Hour))
	second, err := h.c.AddCertificate(h.ctx, testSystem, apitypes.AddCertificateRequest{Chain: chain2, Key: key2})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := uploaded(h.rt, "shop.example.com"); string(got.ChainPEM) != chain2 {
		t.Error("the renewal isn't served")
	}
	list, err := h.c.ListCertificates(h.ctx, testSystem)
	if err != nil || len(list) != 2 || list[0].ID != second.ID || list[1].Status != apitypes.CertificateUnused {
		t.Fatalf("list %+v %v", list, err)
	}
	if err := h.c.RemoveCertificate(h.ctx, testSystem, second.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := uploaded(h.rt, "shop.example.com"); string(got.ChainPEM) != chain {
		t.Error("removing the renewal didn't go back to the first")
	}

	// A renewal whose route apply fails isn't shown on the domain until a
	// later apply carries it: the worker tries again.
	shown := func() int64 {
		t.Helper()
		ds, err := h.c.ListDomains(h.ctx, testSystem, web)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range ds {
			if d.Hostname == "shop.example.com" && d.Certificate != nil {
				return d.Certificate.ID
			}
		}
		return 0
	}
	h.rt.FailApplyRoutes(errors.New("caddy: load refused"))
	chain3, key3 := p.Leaf([]string{"shop.example.com"}, time.Now().Add(-time.Hour), time.Now().Add(500*24*time.Hour))
	third, err := h.c.AddCertificate(h.ctx, testSystem, apitypes.AddCertificateRequest{Chain: chain3, Key: key3})
	if err != nil {
		t.Fatal(err)
	}
	if got := shown(); got != first.ID {
		t.Errorf("after a failed apply the domain shows certificate %d, want %d (what the server has)", got, first.ID)
	}
	h.rt.FailApplyRoutes(nil)
	h.c.kickWildcards()
	eventually(t, "the renewal after the apply is retried", func() bool { return shown() == third.ID })
	if err := h.c.RemoveCertificate(h.ctx, testSystem, third.ID); err != nil {
		t.Fatal(err)
	}

	// Kept across a restart, key opened again.
	h.restart()
	eventually(t, "the upload after a restart", func() bool { _, ok := uploaded(h.rt, "shop.example.com"); return ok })
	if err := h.c.RemoveCertificate(h.ctx, testSystem, first.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := uploaded(h.rt, "shop.example.com"); ok {
		t.Error("a removed certificate is still served")
	}
}

// TestUploadedCertificateExpiry: expiry alerts open only for a
// certificate that serves domains, critical within 7 days, and resolve
// when a renewal covers its domains; an expired one stops being served
// and says so.
func TestUploadedCertificateExpiry(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	p := certtest.New(t)
	web := h.service("web", apitypes.CreateServiceRequest{Image: "app:1", Port: 8080})
	h.deploy(web, "app:1")
	if _, err := h.c.AddDomain(h.ctx, testSystem, web, apitypes.AddDomainRequest{Hostname: "shop.example.com"}); err != nil {
		t.Fatal(err)
	}
	add := func(names []string, until time.Time) apitypes.Certificate {
		t.Helper()
		chain, key := p.Leaf(names, time.Now().Add(-time.Hour), until)
		c, err := h.c.AddCertificate(h.ctx, testSystem, apitypes.AddCertificateRequest{Chain: chain, Key: key})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}

	unused := add([]string{"nothing.example.org"}, time.Now().Add(5*24*time.Hour))
	soon := add([]string{"shop.example.com"}, time.Now().Add(3*24*time.Hour))
	if soon.Status != apitypes.CertificateExpiring {
		t.Errorf("status %s", soon.Status)
	}
	a := h.openAlert(certAlertKey(soon.ID), true)
	if a.Severity != string(apitypes.SeverityCritical) || a.OrgID == nil || !strings.Contains(a.Message, "shop.example.com") {
		t.Errorf("alert %+v", a)
	}
	h.openAlert(certAlertKey(unused.ID), false)

	// A renewal covers it: resolved, and the renewal is far from expiry.
	renewal := add([]string{"shop.example.com"}, time.Now().Add(300*24*time.Hour))
	h.openAlert(certAlertKey(soon.ID), false)
	h.openAlert(certAlertKey(renewal.ID), false)
	if err := h.c.RemoveCertificate(h.ctx, testSystem, renewal.ID); err != nil {
		t.Fatal(err)
	}
	h.openAlert(certAlertKey(soon.ID), true)
	if err := h.c.RemoveCertificate(h.ctx, testSystem, soon.ID); err != nil {
		t.Fatal(err)
	}
	h.openAlert(certAlertKey(soon.ID), false)

	// One that ends in three seconds (as TestWildcardExpires) stops being
	// served when it does.
	short := add([]string{"shop.example.com"}, time.Now().Add(3*time.Second))
	if _, ok := uploaded(h.rt, "shop.example.com"); !ok {
		t.Fatal("not served before it expires")
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, ok := uploaded(h.rt, "shop.example.com"); !ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the expired certificate is still served")
		}
		time.Sleep(10 * time.Millisecond)
	}
	eventually(t, "the expired alert", func() bool {
		a, ok := h.c.alerting.Open(certAlertKey(short.ID))
		return ok && strings.Contains(a.Title, "expired")
	})
	if allow, _ := h.c.AllowCertificate(h.ctx, "shop.example.com"); !allow {
		t.Error("an expired upload still keeps its domain from on-demand certificates")
	}
}

// Uploads serve every project's domains, so they take domains edit on
// the whole org (certificates.manage): one project's is not enough, and
// a viewer can't.
func TestCertificatesNeedTheWholeOrg(t *testing.T) {
	t.Parallel()
	h := newTakeHarness(t)
	p := certtest.New(t)
	chain, key := p.Leaf([]string{"shop.example.com"}, time.Now().Add(-time.Hour), time.Now().Add(90*24*time.Hour))
	add := func(a Actor) error {
		_, err := h.c.AddCertificate(h.ctx, a, apitypes.AddCertificateRequest{Chain: chain, Key: key})
		return err
	}
	if _, err := h.c.GrantMember(h.ctx, h.ada, h.vi.Email, apitypes.GrantRequest{Role: "domains:edit", Project: "shop"}); err != nil {
		t.Fatal(err)
	}
	if err := add(h.again(h.vi)); err == nil {
		t.Fatal("domains edit on one project uploaded a certificate")
	}
	if _, err := h.c.ListCertificates(h.ctx, h.again(h.vi)); err == nil {
		t.Fatal("domains edit on one project listed the org's certificates")
	}
	if _, err := h.c.GrantMember(h.ctx, h.ada, h.vi.Email, apitypes.GrantRequest{Role: "domains:edit"}); err != nil {
		t.Fatal(err)
	}
	if err := add(h.again(h.vi)); err != nil {
		t.Fatalf("domains edit on the org: %v", err)
	}
}

// The worker resolves an expiry alert whose certificate is gone, as when
// its raise crossed its removal.
func TestGoneCertificateAlertResolves(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.c.alerting.Signal(h.ctx, alerts.Signal{Key: certAlertKey(999), Kind: apitypes.AlertCertificate, Severity: apitypes.SeverityWarning, Title: "Certificate for gone.example.com expires", OrgID: 1})
	// The worker's first pass may already have swept it; kicked, the next
	// pass surely does. Either way it ends resolved.
	h.c.kickWildcards()
	h.openAlert(certAlertKey(999), false)
}

// A chain ends when a needed intermediate does, before its leaf: that end
// is what is stored, shown and alerted on (stages run from not_after).
func TestCertificateEndsWithItsChain(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	p := certtest.New(t)
	web := h.service("web", apitypes.CreateServiceRequest{Image: "app:1", Port: 8080})
	h.deploy(web, "app:1")
	if _, err := h.c.AddDomain(h.ctx, testSystem, web, apitypes.AddDomainRequest{Hostname: "shop.example.com"}); err != nil {
		t.Fatal(err)
	}
	at := time.Now()
	soon := at.Add(5 * 24 * time.Hour).Truncate(time.Second)
	inter, interKey := p.Sign("Short Issuing CA", nil, true, p.Root, p.RootKey, at.Add(-time.Hour), soon)
	leaf, key := p.Sign("shop.example.com", []string{"shop.example.com"}, false, inter, interKey, at.Add(-time.Hour), at.Add(300*24*time.Hour))
	c, err := h.c.AddCertificate(h.ctx, testSystem, apitypes.AddCertificateRequest{Chain: certtest.Certs(leaf, inter), Key: certtest.Key(t, key)})
	if err != nil {
		t.Fatal(err)
	}
	if !c.NotAfter.Equal(soon) || c.Status != apitypes.CertificateExpiring {
		t.Errorf("uploaded: ends %v, %s; want %v, expiring", c.NotAfter, c.Status, soon)
	}
	// Within 7 days of the intermediate's end: critical, though the leaf
	// has 300 days.
	if a := h.openAlert(certAlertKey(c.ID), true); a.Severity != string(apitypes.SeverityCritical) {
		t.Errorf("alert severity %s, want critical", a.Severity)
	}
}

// certAlertKey is the key of certificate id's expiry alert.
func certAlertKey(id int64) string { return "certificate:" + itoa(id) }
