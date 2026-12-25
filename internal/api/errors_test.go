package api

import (
	"encoding/json"
	"net/http"
	"testing"
)

// The errors list has its facets unless the caller says it doesn't show
// them.
func TestErrorsFacets(t *testing.T) {
	f := newFixture(t)
	for query, want := range map[string]bool{"": true, "?facets=true": true, "?facets=false": false} {
		r, b := f.do("read", "GET", Prefix+"/errors"+query, nil)
		var got struct{ Facets json.RawMessage }
		if err := json.Unmarshal(b, &got); err != nil || r.StatusCode != http.StatusOK || (string(got.Facets) != "null") != want {
			t.Errorf("GET /errors%s: %d, facets %s (%v), want them: %t", query, r.StatusCode, got.Facets, err, want)
		}
	}
}
