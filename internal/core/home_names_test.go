package core

import (
	"slices"
	"strings"
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/node"
)

// A name at a private address works on the server's own network only. It
// says so and what it lacks, raises no alert, gets no uptime check, and
// one at another machine's address says both right ones.
func TestPrivateDomain(t *testing.T) {
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{Image: "app:1"})
	h.deploy(web, "app:1")
	const host = "app.home.example.com"
	var answer node.DomainCheck
	h.rt.SetDomainCheck(func(string) node.DomainCheck { return answer })
	check := func(c node.DomainCheck) apitypes.Domain {
		t.Helper()
		answer = c
		d, err := h.c.CheckDomainNow(h.ctx, testSystem, web, host)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	home := node.DomainCheck{ResolvedIPs: []string{"192.168.1.20"}, DNSOK: true, Private: true}
	answer = home
	if _, err := h.c.AddDomain(h.ctx, testSystem, web, apitypes.AddDomainRequest{Hostname: host}); err != nil {
		t.Fatal(err)
	}

	d := check(home)
	if !d.HomeOnly() || d.Status != apitypes.DomainError || !strings.Contains(d.StatusReason, "Let's Encrypt can't reach a private address") {
		t.Errorf("without a certificate: %+v", d)
	}
	h.c.reconcileAlerts(h.ctx, now())
	h.openAlert("domain:"+host, false)
	if left, err := h.c.UncheckedDomains(h.ctx, testSystem, web); err != nil || slices.Contains(left.Hostnames, host) {
		t.Errorf("offers an uptime check that can't work: %+v, %v", left, err)
	}

	d = check(node.DomainCheck{ResolvedIPs: []string{"10.0.0.5"}, Private: true, LocalIP: "192.168.1.20", Error: "it points elsewhere"})
	if d.HomeOnly() || d.Status != apitypes.DomainWaitingForDNS || d.LocalIP != "192.168.1.20" ||
		d.StatusReason != "it points elsewhere; point it at 192.168.1.20 for your network, or at 203.0.113.10 for everyone" {
		t.Errorf("at another machine: %+v", d)
	}

	home.CertificateOK = true
	if d = check(home); !d.HomeOnly() || d.Status != apitypes.DomainActive {
		t.Errorf("with a certificate: %+v", d)
	}
	if d = check(node.DomainCheck{ResolvedIPs: []string{"203.0.113.10"}, DNSOK: true, CertificateOK: true}); d.Private {
		t.Errorf("a public address stays private: %+v", d)
	}
}

// An upload serves apps' domains only, so Dock's own address at a private
// name is told of the base domain's certificate.
func TestPrivateAddress(t *testing.T) {
	h := newHarness(t)
	h.rt.SetDomainCheck(func(string) node.DomainCheck {
		return node.DomainCheck{ResolvedIPs: []string{"192.168.1.20"}, DNSOK: true, Private: true}
	})
	for host, want := range map[string]string{
		"dock.home.example.com": "--base-domain home.example.com",
		"dock.apps.test":        "holds apps.test (`dock dns add --platform`), and",
	} {
		a, err := h.c.SetAddress(h.ctx, System, apitypes.SetAddressRequest{Hostname: host})
		if err != nil {
			t.Fatal(err)
		}
		if a.Status != apitypes.DomainError || !strings.Contains(a.StatusReason, want) {
			t.Errorf("%s: %s, %s", host, a.Status, a.StatusReason)
		}
	}
}
