package vulns

import "testing"

func TestHidden(t *testing.T) {
	ig := Ignores{
		{VulnID: "CVE-1", ServiceID: 7, ProjectID: 1},
		{VulnID: "CVE-2", Package: "zlib"},
	}
	a, b := Use{Project: 1, Service: 7}, Use{Project: 1, Service: 8}
	for _, c := range []struct {
		vuln, pkg string
		uses      []Use
		want      bool
	}{
		{"CVE-1", "x", []Use{a}, true},
		{"CVE-1", "x", []Use{a, b}, false},
		{"CVE-2", "zlib", []Use{a, b}, true},
		{"CVE-2", "openssl", []Use{a}, false},
		{"CVE-3", "x", []Use{a}, false},
		{"CVE-1", "x", nil, false},
	} {
		if got := ig.Hidden(c.vuln, c.pkg, c.uses); got != c.want {
			t.Errorf("hidden(%s, %s, %v) = %v", c.vuln, c.pkg, c.uses, got)
		}
	}
}
