package core

import (
	"strings"
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// Generated hostnames share only their readable prefix: two for the same
// service differ, so knowing one says nothing about the next.
func TestGeneratedHostnamesAreUnguessable(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	name := strings.Repeat("w", 32)
	web := h.service(name, apitypes.CreateServiceRequest{})
	seen := map[string]bool{}
	for range 5 {
		gen, err := h.c.GenerateDomain(h.ctx, testSystem, web)
		if err != nil {
			t.Fatal(err)
		}
		host := gen.Domain.Hostname
		label := strings.TrimSuffix(host, ".apps.test")
		if seen[host] || len(label) > 63 || !generatedLike(label[:strings.LastIndex(label, "-")], "apps.test").MatchString(host) || !strings.HasPrefix(label, name+"-") {
			t.Fatalf("generated %q (seen before: %v)", host, seen[host])
		}
		seen[host] = true
	}
}
