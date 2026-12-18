package checks

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestNoNumberedParamAfterSlice fails for a query that takes a numbered
// parameter (?2) after an sqlc.slice. sqlc spreads the slice where it
// stands, so with more than one value ?2 is the slice's second value and
// not the parameter. Put the slice last in the query.
func TestNoNumberedParamAfterSlice(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(repoRoot, "internal", "store", "*.sql.go"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no generated queries: %v", err)
	}
	query := regexp.MustCompile("(?s)const \\w+ = `-- name: (\\w+)(.*?)`")
	numbered := regexp.MustCompile(`\?\d`)
	for _, f := range files {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, q := range query.FindAllSubmatch(src, -1) {
			body := string(q[2])
			if i := strings.Index(body, "/*SLICE:"); i >= 0 && numbered.MatchString(body[i:]) {
				t.Errorf("%s: %s takes a numbered parameter after its sqlc.slice; put the slice last", filepath.Base(f), q[1])
			}
		}
	}
}
