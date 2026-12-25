package core

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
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

	// In the background a failed lookup leaves it working, and a new
	// record that opens it to everyone or a lost certificate is noticed.
	row, err := h.c.store.GetDomainByHostname(h.ctx, host)
	if err != nil {
		t.Fatal(err)
	}
	if rows, err := h.c.store.ListPendingDomains(h.ctx); err != nil || len(rows) != 1 || rows[0].ID != row.ID {
		t.Fatalf("keeps checking %+v, %v", rows, err)
	}
	bare := home
	bare.CertificateOK = false
	open := node.DomainCheck{ResolvedIPs: []string{"203.0.113.10"}, DNSOK: true, CertificateOK: true}
	for _, tc := range []struct {
		check   node.DomainCheck
		changed bool
	}{{home, false}, {node.DomainCheck{Error: "no such name"}, false}, {bare, true}, {open, true}} {
		answer = tc.check
		if got := h.c.changedAtHome(h.ctx, row); got != tc.changed {
			t.Errorf("changed after %+v = %v", tc.check, got)
		}
	}
	if d = check(open); d.Private || d.Status != apitypes.DomainActive {
		t.Errorf("a public address stays private: %+v", d)
	}
}

// What a private name without a certificate is told depends on who else
// can get it one: the base domain's wildcard, a platform operator, or an
// upload alone.
func TestPrivateReason(t *testing.T) {
	h := newHarness(t)
	const upload = "pload one that names it"
	for name, tc := range map[string]struct {
		host, base string
		upload     bool
		has        []string
		hasNot     string
	}{
		"no base domain":          {host: "app.home.example.com", upload: true, has: []string{"connect the DNS provider that holds home.example.com", "--base-domain home.example.com", "Or u" + upload}},
		"under the base domain":   {host: "app.apps.test", base: "apps.test", upload: true, has: []string{"holds apps.test", "Or u" + upload}, hasNot: "--base-domain"},
		"outside the base":        {host: "app.home.example.com", base: "apps.test", upload: true, has: []string{"U" + upload}, hasNot: "operator"},
		"a zone's own name":       {host: "example.com", upload: true, has: []string{"U" + upload}, hasNot: "operator"},
		"Dock's own":              {host: "dock.home.example.com", base: "apps.test", has: []string{"--base-domain home.example.com"}, hasNot: upload},
		"Dock's own, on a zone's": {host: "example.com", has: []string{"--base-domain example.com"}, hasNot: upload},
	} {
		got := h.c.privateReason(tc.host, serverIngress{baseDomain: tc.base}, tc.upload)
		for _, want := range tc.has {
			if !strings.Contains(got, want) {
				t.Errorf("%s: %q lacks %q", name, got, want)
			}
		}
		if tc.hasNot != "" && strings.Contains(got, tc.hasNot) {
			t.Errorf("%s: %q says %q", name, got, tc.hasNot)
		}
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

// A name that works at home isn't checked again right after a restart, one
// a check found wanting is soon looked at again, and one removed and added
// again is checked at once, not when the one before it was due.
func TestDomainSchedule(t *testing.T) {
	start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	row := func(status apitypes.DomainStatus, added time.Time) store.Domain {
		return store.Domain{Status: string(status), CreatedAt: added, VerifiedAt: &added}
	}
	var b domainSchedule
	due := func(what string, want time.Time) {
		t.Helper()
		if !b.next.Equal(want) {
			t.Errorf("%s: due at %s, want %s", what, b.next, want)
		}
	}
	now := start
	b.saw(row(apitypes.DomainActive, start), false, now)
	due("works, after a restart", now.Add(domainCheckMax))
	b.checked(true, now)
	due("still works", now.Add(domainCheckMax))
	b.saw(row(apitypes.DomainError, start), false, now)
	due("stopped working", now.Add(domainCheckMin))
	for want := domainCheckMin; want < domainCheckMax; want *= 2 {
		b.checked(false, now)
		due("still doesn't", now.Add(want))
	}
	now = now.Add(time.Second)
	b.saw(row(apitypes.DomainWaitingForDNS, now), false, now)
	due("added again", time.Time{})
	b.checked(false, now)
	due("waits for DNS", now.Add(domainCheckMin))
	b.saw(row(apitypes.DomainWaitingForDNS, start.Add(time.Second)), true, now)
	due("its route is loaded", time.Time{})
	b.checked(false, now)
	due("just after that", now.Add(domainBurstEvery))
}
