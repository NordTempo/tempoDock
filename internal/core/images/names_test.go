package images

import (
	"net/netip"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NordTempo/tempoDock/internal/egress"
	"github.com/NordTempo/tempoDock/internal/store"
)

func TestImageRefValidation(t *testing.T) {
	for ref, ok := range map[string]bool{
		"nginx": true, "nginx:1.27": true, "library/nginx": true, "ghcr.io/acme/app:v1": true,
		"registry.example.com:5000/app": true, "docker.io/traefik/whoami@sha256:" + strings.Repeat("ab", 32): true, "8.8.8.8/app": true,
		// Not a reference at all: refused before a release is made. No
		// image is fine.
		"bad image!!": false, "nginx:": false, "ghcr.io/Acme/App": false, "": true,
		"localhost/app": false, "localhost:5000/app": false, "registry.localhost/app": false,
		"127.0.0.1:5000/app": false, "10.1.2.3/app": false, "192.168.1.5:5000/app": false, "172.16.0.1/app": false,
		"169.254.169.254/app": false, "[::1]:5000/app": false, "[fd00::1]/app": false, "0.0.0.0/app": false,
		// Tailscale addresses, and the platform registry under any address.
		"100.100.1.2:5000/app": false, "100.64.0.1/app": false, "100.128.0.1/app": true,
		"registry.example.org/dock/p1_e2_s3@sha256:abc": false, "Registry.Example.Org/x": false,
		// The operator's allow_private lets pulls reach the LAN too.
		"192.168.50.2:5000/app": true, "[fd00::ec2:254]/app": false,
	} {
		g := &egress.Guard{Private: true, Allow: []netip.Prefix{netip.MustParsePrefix("192.168.50.0/24")}}
		if err := ValidateRef(ref, "registry.example.org", g); (err == nil) != ok {
			t.Errorf("ValidateRef(%q) err = %v, want ok %v", ref, err, ok)
		}
	}
}

// Pull tokens are only minted for the deploying project's repositories.
func TestPullAllowed(t *testing.T) {
	s := New(Deps{Store: emptyStore(t)})
	for repo, ok := range map[string]bool{
		"dock/p12_e3_s4": true, "dock/p12_e9_s7": true, // its own, a clone's source
		"dock/p1_e3_s4": false, "dock/p123_e3_s4": false, "dock/p12": false, "other/p12_e3_s4": false,
	} {
		if s.PullAllowed(t.Context(), 12, repo) != ok {
			t.Errorf("PullAllowed(%q) = %v", repo, !ok)
		}
	}
}

// An image is the platform's own for a release of the project its name
// holds, and for no other: a name written into another project's release
// doesn't make the image that project's to remove or to read.
func TestOwnImageIsItsProjects(t *testing.T) {
	s := New(Deps{Registry: "registry.example.org", Store: emptyStore(t)})
	for _, tc := range []struct {
		project int64
		ref     string
		own     bool
	}{
		{1, "dock/p1_e1_s1:1", true},
		{1, "dock/p1_e2_s9:4", true}, // another environment of the project: where a clone's images come from
		{2, "dock/p1_e1_s1:1", false},
		{1, "dock/p11_e1_s1:1", false},
		{1, "nginx:1.27", false},
		{1, "ghcr.io/dock/p1_e1_s1:1", false},
		{1, "registry.example.org/dock/p1_e1_s1@sha256:abc", true},
		{2, "registry.example.org/dock/p1_e1_s1@sha256:abc", false},
	} {
		if got := s.Own(t.Context(), tc.project, tc.ref); got != tc.own {
			t.Errorf("Own(%d, %q) = %v, want %v", tc.project, tc.ref, got, tc.own)
		}
	}
}

func emptyStore(t *testing.T) *store.Store {
	st, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "dock.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}
