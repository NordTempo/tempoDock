package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestEveryReadLoopFinishes keeps read loops from closing rows without
// asking why they stopped: rows.Close drops the error that ended
// rows.Next early, so a cut-off read would pass for a whole one.
func TestEveryReadLoopFinishes(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			if strings.Contains(line, "err := rows.Close(); err != nil") {
				t.Errorf("%s:%d checks rows.Close alone; use finish(rows), which reports rows.Err too", f, i+1)
			}
		}
	}
}
