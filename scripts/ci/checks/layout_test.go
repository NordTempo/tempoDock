package checks

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// coreRootFiles is how many non-test Go files internal/core holds beside
// its feature packages. It only goes down.
const coreRootFiles = 220

// TestCoreGrowsInFeaturePackages fails when a Go file is added to
// internal/core itself, and asks for the count to be lowered when one
// left it. A feature goes in a package of its own, as
// internal/core/uptime does: core keeps authorization and the audit log,
// the package the logic, and the package's Host interface is what it
// calls back into core for.
func TestCoreGrowsInFeaturePackages(t *testing.T) {
	entries, err := os.ReadDir(filepath.Join(repoRoot, "internal", "core"))
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".go") && !strings.HasSuffix(e.Name(), "_test.go") {
			n++
		}
	}
	switch {
	case n > coreRootFiles:
		t.Errorf("internal/core has %d Go files, %d at most: put the new code in a feature package, internal/core/<feature>/ (internal/core/uptime shows how: an exported Service, Deps and a Host interface core implements), or in an existing file", n, coreRootFiles)
	case n < coreRootFiles:
		t.Errorf("internal/core has %d Go files, fewer than %d: lower coreRootFiles in scripts/ci/checks/layout_test.go to %d so it stays there", n, coreRootFiles, n)
	}
}

// maxFileLines is the most lines a hand-written Go file may have.
const maxFileLines = 1500

// bigFiles are the files over maxFileLines from before the cap, at their
// size then. They may shrink, not grow; one under the cap leaves the list.
var bigFiles = map[string]int{
	"internal/node/fake/fake.go":                1933,
	"internal/apitypes/apitypes.go":             1895,
	"internal/core/env_move.go":                 1759,
	"internal/cli/analytics.go":                 1733,
	"internal/analytics/fakestore/fakestore.go": 1726,
	"internal/node/runtime.go":                  1563,
}

// TestNoGodFiles fails for a hand-written Go file (tests included) over
// maxFileLines. Agents append to big files rather than find the code a
// home, so a file that size splits along what it does, usually into a
// feature package.
func TestNoGodFiles(t *testing.T) {
	for _, dir := range []string{"internal", "cmd", "scripts"} {
		err := filepath.WalkDir(filepath.Join(repoRoot, dir), func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") {
				return err
			}
			src, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			if bytes.Contains(src[:min(len(src), 200)], []byte("Code generated")) {
				return nil
			}
			rel, err := filepath.Rel(repoRoot, p)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			lines := bytes.Count(src, []byte("\n"))
			most, listed := bigFiles[rel]
			switch {
			case listed && lines > most:
				t.Errorf("%s has %d lines, %d before: it may only shrink; move code out to a file or package of its own", rel, lines, most)
			case listed && lines <= maxFileLines:
				t.Errorf("%s has %d lines, under the cap of %d: drop it from bigFiles in scripts/ci/checks/layout_test.go", rel, lines, maxFileLines)
			case listed && lines < most:
				t.Errorf("%s has %d lines, %d before: lower its entry in bigFiles in scripts/ci/checks/layout_test.go to %d", rel, lines, most, lines)
			case !listed && lines > maxFileLines:
				t.Errorf("%s has %d lines, more than %d: split it by what it does, into files or a package of its own", rel, lines, maxFileLines)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for rel := range bigFiles {
		if _, err := os.Stat(filepath.Join(repoRoot, rel)); err != nil {
			t.Errorf("%s in bigFiles is gone: drop it from scripts/ci/checks/layout_test.go", rel)
		}
	}
}
