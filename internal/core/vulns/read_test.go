package vulns

import (
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

func TestFixGroupsAndVersions(t *testing.T) {
	for _, c := range []struct {
		a, b string
		less bool
	}{
		{"1.36.1-r29", "1.36.1-r31", true},
		{"0.9", "0.12", true},
		{"4.21.2", "4.19.2", false},
		{"1.0", "1.0.1", true},
	} {
		if got := versionLess(c.a, c.b); got != c.less {
			t.Errorf("versionLess(%q, %q) = %v", c.a, c.b, got)
		}
	}
	fs := []apitypes.Finding{
		{ID: "A", Severity: apitypes.VulnHigh, Package: "openssl", Version: "1", System: true, FixedIn: "1.2"},
		{ID: "B", Severity: apitypes.VulnCritical, Package: "openssl", Version: "1", System: true, FixedIn: "1.10", KEV: true},
		{ID: "C", Severity: apitypes.VulnCritical, Package: "left-pad", Version: "1"},
	}
	g := FixGroups(fs)
	if len(g) != 2 || g[0].Kind != apitypes.FixRebuild || g[1].Kind != apitypes.FixNone {
		t.Fatalf("groups = %+v", g)
	}
	p := g[0].Packages[0]
	if p.FixedIn != "1.10" || p.Worst != apitypes.VulnCritical || !p.KEV || len(p.Findings) != 2 {
		t.Fatalf("package = %+v", p)
	}
}
