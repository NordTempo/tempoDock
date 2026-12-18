package certificates

import (
	"crypto/x509"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/core/certificates/certtest"
)

// TestParseUpload: what an upload must be, the chain put in order, and
// whether it is public.
func TestParseUpload(t *testing.T) {
	p := certtest.New(t)
	at := time.Now()
	leaf, key := p.Issue([]string{"App.Example.com", "*.example.com"}, at.Add(-time.Hour), at.Add(90*24*time.Hour))
	keyPEM := certtest.Key(t, key)

	// Out of order, root included: leaf first after, every certificate kept.
	got, err := parseUpload(certtest.Certs(p.Root, p.Inter, leaf), keyPEM, at, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := certtest.Certs(leaf, p.Inter, p.Root); string(got.chainPEM) != want {
		t.Error("chain not put in order leaf, intermediate, root")
	}
	if !slices.Equal(got.names, []string{"app.example.com", "*.example.com"}) || got.issuer != "Test Issuing CA" || got.public {
		t.Errorf("parsed %v from %q, public %v", got.names, got.issuer, got.public)
	}
	// An issuer's control characters never reach a terminal.
	evil := &certtest.PKI{T: t}
	evil.Inter, evil.InterKey = p.Sign("Evil\x1b[2J CA\n", nil, true, nil, nil, at.Add(-time.Hour), at.Add(time.Hour))
	evilLeaf, evilKey := evil.Issue([]string{"evil.example.com"}, at.Add(-time.Hour), at.Add(time.Hour))
	if got, err := parseUpload(certtest.Certs(evilLeaf), certtest.Key(t, evilKey), at, nil); err != nil || got.issuer != "Evil[2J CA" {
		t.Errorf("issuer with control characters: %q, %v", got.issuer, err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(p.Root)
	if got, err := parseUpload(certtest.Certs(leaf, p.Inter), keyPEM, at, roots); err != nil || !got.public {
		t.Errorf("chaining to a trusted root: public %v, %v", got.public, err)
	}

	// No extended key usage means any use, a private CA's included.
	anyUse, anyUseKey := p.Sign("any.example.com", []string{"any.example.com"}, false, p.Inter, p.InterKey, at.Add(-time.Hour), at.Add(time.Hour), []x509.ExtKeyUsage{}...)
	if _, err := parseUpload(certtest.Certs(anyUse, p.Inter), certtest.Key(t, anyUseKey), at, nil); err != nil {
		t.Errorf("a leaf without extended key usage: %v", err)
	}

	other, otherKey := p.Issue([]string{"other.example.com"}, at.Add(-time.Hour), at.Add(time.Hour))
	expired, expiredKey := p.Issue([]string{"old.example.com"}, at.Add(-48*time.Hour), at.Add(-time.Hour))
	future, futureKey := p.Issue([]string{"new.example.com"}, at.Add(time.Hour), at.Add(48*time.Hour))
	nameless, namelessKey := p.Issue(nil, at.Add(-time.Hour), at.Add(time.Hour))
	dotted, dottedKey := p.Issue([]string{"shop.example.com."}, at.Add(-time.Hour), at.Add(time.Hour))
	oldCA, oldKey := p.Sign("Old Issuing CA", nil, true, p.Root, p.RootKey, at.Add(-48*time.Hour), at.Add(-time.Hour))
	underOld, underOldKey := p.Sign("under.example.com", []string{"under.example.com"}, false, oldCA, oldKey, at.Add(-time.Hour), at.Add(time.Hour))
	// Named like a self-signed root, but signed by another CA of that name:
	// still an intermediate, and expired.
	twinRoot, twinRootKey := p.Sign("Twin CA", nil, true, nil, nil, at.Add(-48*time.Hour), at.Add(48*time.Hour))
	twin, twinKey := p.Sign("Twin CA", nil, true, twinRoot, twinRootKey, at.Add(-48*time.Hour), at.Add(-time.Hour))
	underTwin, underTwinKey := p.Sign("twin.example.com", []string{"twin.example.com"}, false, twin, twinKey, at.Add(-time.Hour), at.Add(time.Hour))
	client, clientKey := p.Sign("client.example.com", []string{"client.example.com"}, false, p.Inter, p.InterKey, at.Add(-time.Hour), at.Add(time.Hour), x509.ExtKeyUsageClientAuth)
	clientCA, clientCAKey := p.Sign("Client Issuing CA", nil, true, p.Root, p.RootKey, at.Add(-time.Hour), at.Add(time.Hour), x509.ExtKeyUsageClientAuth)
	underClient, underClientKey := p.Sign("uc.example.com", []string{"uc.example.com"}, false, clientCA, clientCAKey, at.Add(-time.Hour), at.Add(time.Hour))
	for _, c := range []struct{ name, chain, key, want string }{
		{"a client authentication leaf", certtest.Certs(client, p.Inter), certtest.Key(t, clientKey), "doesn't include server authentication"},
		{"a client authentication intermediate", certtest.Certs(underClient, clientCA), certtest.Key(t, underClientKey), "Client Issuing CA may not issue server certificates"},
		{"an expired intermediate", certtest.Certs(underOld, oldCA), certtest.Key(t, underOldKey), "Old Issuing CA isn't valid now"},
		{"an expired intermediate named like its issuer", certtest.Certs(underTwin, twin), certtest.Key(t, underTwinKey), "Twin CA isn't valid now"},
		{"key of another certificate", certtest.Certs(leaf, p.Inter), certtest.Key(t, otherKey), "doesn't belong to any certificate"},
		{"a certificate outside the chain", certtest.Certs(leaf, other), keyPEM, "the certificate for other.example.com, which didn't issue"},
		{"expired", certtest.Certs(expired), certtest.Key(t, expiredKey), "expired on"},
		{"not valid yet", certtest.Certs(future), certtest.Key(t, futureKey), "isn't valid until"},
		{"no DNS names", certtest.Certs(nameless), certtest.Key(t, namelessKey), "names no DNS hostname"},
		{"only a name with a trailing dot", certtest.Certs(dotted), certtest.Key(t, dottedKey), "names no DNS hostname"},
		{"a key in the chain", certtest.Certs(leaf) + keyPEM, keyPEM, "holds a private key"},
		{"no certificate", "hello", keyPEM, "no PEM certificate"},
		{"encrypted key", certtest.Certs(leaf), "-----BEGIN ENCRYPTED PRIVATE KEY-----\nAAAA\n-----END ENCRYPTED PRIVATE KEY-----\n", "is encrypted"},
		{"a certificate as the key", certtest.Certs(leaf), certtest.Certs(leaf), "holds a certificate"},
	} {
		if _, err := parseUpload(c.chain, c.key, at, nil); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
}

// TestStages: when the alerts are due.
func TestStages(t *testing.T) {
	at := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	day := 24 * time.Hour
	for _, c := range []struct {
		left  time.Duration
		stage int64
		next  time.Time
	}{
		{90 * day, stageFine, at.Add(60 * day)},
		{30 * day, stageWarned, at.Add(23 * day)},
		{7 * day, stageCritical, at.Add(7 * day)},
		{time.Second, stageCritical, at.Add(time.Second)},
		{0, stageExpired, time.Time{}},
	} {
		end := at.Add(c.left)
		if got := stage(end, at); got != c.stage {
			t.Errorf("%v left: stage %d, want %d", c.left, got, c.stage)
		}
		if got := nextStage(end, at); !got.Equal(c.next) {
			t.Errorf("%v left: next %v, want %v", c.left, got, c.next)
		}
	}
}
