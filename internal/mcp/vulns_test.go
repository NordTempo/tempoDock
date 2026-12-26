package mcp_test

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/node"
)

// list_vulnerabilities answers "what is vulnerable and is there a fix"
// once the live image is scanned (ADR 0074). The agent's token is
// limited to staging, which is all it sees.
func TestListVulnerabilities(t *testing.T) {
	f := newFixture(t)
	f.rt.SetScanFindings("nginx", []node.Finding{
		{ID: "CVE-2026-31337", Severity: node.SeverityCritical, Package: "openssl", Version: "3.3.1-r0", Type: "apk", FixedIn: "3.3.2-r0", KEV: true, EPSS: -1},
	})
	s := f.connect("shop-agent", nil)
	call(t, s, "deploy_image", map[string]any{"service": "web", "image": "nginx:1"})
	deadline := time.Now().Add(5 * time.Second)
	var res called
	for {
		res = call(t, s, "list_vulnerabilities", map[string]any{})
		if strings.Contains(res.summary, "CVE-2026-31337") || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.Contains(res.summary, "CVE-2026-31337 critical, known exploited: openssl 3.3.1-r0 in shop/staging/web; fixed in 3.3.2-r0") {
		t.Fatalf("summary = %q", res.summary)
	}
	svc := call(t, s, "list_vulnerabilities", map[string]any{"service": "web"})
	if !strings.Contains(svc.summary, "To fix 1 critical, rebuild on a newer base image") || !strings.Contains(svc.summary, "openssl 3.3.1-r0 to 3.3.2-r0") {
		t.Fatalf("service summary = %q", svc.summary)
	}
	// A service "in production" with an unlimited token: the project's one
	// production environment, without naming it.
	prod := call(t, f.connect("admin", nil), "list_vulnerabilities", map[string]any{"project": "blog", "service": "api", "production_only": true})
	if strings.Contains(prod.summary+prod.json, "pass environment") {
		t.Errorf("production_only with a service = %q", prod.summary)
	}
}

// With a service, min_severity (high by default) and fixable_only pick the
// findings and packages listed; the counts stay the image's, and a package
// keeps the version that fixes all of its findings.
func TestServiceVulnerabilitiesRespectFilters(t *testing.T) {
	f := newFixture(t)
	f.rt.SetScanFindings("nginx", []node.Finding{
		{ID: "CVE-1", Severity: node.SeverityCritical, Package: "openssl", Version: "1.0", Type: "apk", FixedIn: "1.1", EPSS: -1},
		{ID: "CVE-2", Severity: node.SeverityLow, Package: "openssl", Version: "1.0", Type: "apk", FixedIn: "1.2", EPSS: -1},
		{ID: "CVE-3", Severity: node.SeverityHigh, Package: "zlib", Version: "1.0", Type: "apk", EPSS: -1},
		{ID: "CVE-4", Severity: node.SeverityLow, Package: "curl", Version: "1.0", Type: "apk", FixedIn: "1.1", EPSS: -1},
		{ID: "CVE-5", Severity: node.SeverityNegligible, Package: "tar", Version: "1.0", Type: "apk", EPSS: -1},
	})
	s := f.connect("shop-agent", nil)
	call(t, s, "deploy_image", map[string]any{"service": "web", "image": "nginx:1"})
	const counts = "has 1 critical, 1 high, 0 medium and 2 low vulnerabilities; 3 fixable."
	waitFor(t, func() bool {
		return strings.Contains(call(t, s, "list_vulnerabilities", map[string]any{"service": "web"}).summary, counts)
	})
	for name, tc := range map[string]struct {
		args               map[string]any
		findings, packages []string
		says               string
	}{
		"default": {nil, []string{"CVE-1", "CVE-3"}, []string{"openssl 1.2", "zlib "},
			"The data lists 2 of 5 findings (min_severity high, fixable_only false); min_severity low without fixable_only lists them all."},
		"low": {map[string]any{"min_severity": "low"}, []string{"CVE-1", "CVE-2", "CVE-3", "CVE-4", "CVE-5"}, []string{"curl 1.1", "openssl 1.2", "tar ", "zlib "}, ""},
		"fixable": {map[string]any{"fixable_only": true}, []string{"CVE-1"}, []string{"openssl 1.2"},
			"The data lists 1 of 5 findings (min_severity high, fixable_only true)"},
	} {
		t.Run(name, func(t *testing.T) {
			args := map[string]any{"service": "web"}
			maps.Copy(args, tc.args)
			res := call(t, s, "list_vulnerabilities", args)
			var d apitypes.ImageDetail
			res.decode(t, &d)
			var findings, packages []string
			for _, x := range d.Findings {
				findings = append(findings, x.ID)
			}
			for _, g := range d.Fixes {
				if g.Kind == apitypes.FixRebuild && (g.Critical != 1 || g.Low != 2) {
					t.Errorf("rebuild counts = %+v, want the whole group's", g.VulnCounts)
				}
				for _, p := range g.Packages {
					packages = append(packages, p.Package+" "+p.FixedIn)
				}
			}
			slices.Sort(findings)
			slices.Sort(packages)
			if !slices.Equal(findings, tc.findings) || !slices.Equal(packages, tc.packages) {
				t.Errorf("findings %q and packages %q, want %q and %q", findings, packages, tc.findings, tc.packages)
			}
			if !strings.Contains(res.summary, counts) || !strings.Contains(res.summary, tc.says) || (tc.says == "") == strings.Contains(res.summary, "The data lists") {
				t.Errorf("summary = %q", res.summary)
			}
		})
	}
}

// With more findings than Dock looks at, an answer that a filter empties
// never says there are none; a misspelled severity is refused.
func TestListVulnerabilitiesTruncated(t *testing.T) {
	f := newFixture(t)
	findings := make([]node.Finding, 2001)
	for i := range findings {
		findings[i] = node.Finding{ID: fmt.Sprintf("CVE-2020-%d", 10000+i), Severity: node.SeverityCritical, Package: "libc", Version: "1", Type: "deb", EPSS: -1}
	}
	f.rt.SetScanFindings("nginx", findings)
	s := f.connect("shop-agent", nil)
	call(t, s, "deploy_image", map[string]any{"service": "web", "image": "nginx:1"})
	waitFor(t, func() bool {
		return strings.HasPrefix(call(t, s, "list_vulnerabilities", map[string]any{}).summary, "At least 2000 distinct vulnerabilities")
	})
	res := call(t, s, "list_vulnerabilities", map[string]any{"fixable_only": true})
	if strings.Contains(res.summary, "No findings") || !strings.Contains(res.summary, "There are more findings") || !strings.Contains(res.json, `"truncated":true`) {
		t.Errorf("fixable only = %q %s", res.summary, res.json)
	}
	bad := call(t, s, "list_vulnerabilities", map[string]any{"min_severity": "hihg"})
	if !bad.isError || !strings.Contains(bad.summary+bad.json, "critical, high, medium, low") {
		t.Errorf("misspelled severity = %q %s", bad.summary, bad.json)
	}
}
