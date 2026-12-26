package mcp_test

import (
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// list_errors counts issues per service only when no project is named or
// implied by the token: those counts cover the whole organization.
func TestListErrorsFacets(t *testing.T) {
	f := newFixture(t)
	if _, err := f.store.DB.ExecContext(t.Context(), `
		INSERT INTO error_issues (org_id, project_id, environment_id, service_id, fingerprint, source, title, count, first_seen, last_seen)
		SELECT p.org_id, p.id, e.id, s.id, s.name, 'logs', 'failed', 1, datetime('now'), datetime('now')
		FROM services s JOIN environments e ON e.id = s.environment_id JOIN projects p ON p.id = e.project_id`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		token          string
		args           map[string]any
		issues, facets int
	}{
		{"admin", nil, 3, 3},
		{"admin", map[string]any{"project": "shop"}, 2, 0},
		{"shop-all", nil, 2, 0},
	} {
		var l apitypes.ErrorList
		res := call(t, f.connect(tc.token, nil), "list_errors", tc.args)
		res.decode(t, &l)
		if len(l.Issues) != tc.issues || len(l.Facets) != tc.facets {
			t.Errorf("%s %v: %d issues and %d facets, want %d and %d (%s)", tc.token, tc.args, len(l.Issues), len(l.Facets), tc.issues, tc.facets, res.summary)
		}
	}
}
