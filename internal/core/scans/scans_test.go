package scans

import (
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/node"
)

func TestCountFindings(t *testing.T) {
	for _, tc := range []struct {
		name  string
		found []node.Finding
		want  apitypes.FixKind
	}{
		{"medium only", []node.Finding{{Severity: node.SeverityMedium, FixedIn: "2"}}, ""},
		{"high in an app package", []node.Finding{{Severity: node.SeverityHigh, Type: "npm", FixedIn: "2"}}, apitypes.FixUpgrade},
		{"high, no fix", []node.Finding{{Severity: node.SeverityHigh, Type: "npm"}}, apitypes.FixNone},
		{"critical in a system package", []node.Finding{
			{Severity: node.SeverityCritical, Type: "npm", FixedIn: "2"},
			{Severity: node.SeverityCritical, Type: "apk", FixedIn: "3"},
		}, apitypes.FixRebuild},
		{"the worst severity decides", []node.Finding{
			{Severity: node.SeverityCritical, Type: "npm"},
			{Severity: node.SeverityHigh, Type: "apk", FixedIn: "3"},
		}, apitypes.FixNone},
	} {
		if got := WorstFix(tc.found); got != tc.want {
			t.Errorf("%s: worst fix %q, want %q", tc.name, got, tc.want)
		}
	}
	n := countFindings([]node.Finding{{Severity: node.SeverityHigh, FixedIn: "2", KEV: true}, {Severity: node.SeverityLow}})
	if n.high != 1 || n.low != 1 || n.fixable != 1 || n.kev != 1 {
		t.Fatalf("counts = %+v", n)
	}
}

func TestImageTag(t *testing.T) {
	for ref, want := range map[string]string{
		"postgres:17-alpine@sha256:1": "postgres:17-alpine",
		"postgres@sha256:1":           "",
		"localhost:5000/web":          "",
		"localhost:5000/web:2":        "localhost:5000/web:2",
	} {
		if got := ImageTag(ref); got != want {
			t.Errorf("ImageTag(%q) = %q, want %q", ref, got, want)
		}
	}
}
