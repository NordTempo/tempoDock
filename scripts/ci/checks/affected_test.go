package checks

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// TestEveryAffectedLineIsReal fails for a line of e2e/affected.txt whose
// pattern no longer matches a file, or that names a scenario the nightly
// run (SUITE in e2e/nightly.sh) or, for scripts outside it, e2e/ doesn't
// have: after a file moves, its change would silently skip real servers.
func TestEveryAffectedLineIsReal(t *testing.T) {
	read := func(name string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(repoRoot, "e2e", name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	_, suite, _ := strings.Cut(read("nightly.sh"), "\nSUITE=(\n")
	suite, _, _ = strings.Cut(suite, "\n)")
	nightly := strings.Fields(suite)
	if len(nightly) == 0 {
		t.Fatal("no SUITE in e2e/nightly.sh")
	}
	files := strings.Split(git(t, "ls-files", "-z", "--cached", "--others", "--exclude-standard"), "\x00")
	for line := range strings.Lines(read("affected.txt")) {
		fields := strings.Fields(line)
		if len(fields) == 0 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		pattern := regexp.MustCompile("^" + strings.ReplaceAll(regexp.QuoteMeta(fields[0]), `\*`, ".*") + "$")
		if !slices.ContainsFunc(files, func(f string) bool { return !strings.HasSuffix(f, "_test.go") && pattern.MatchString(f) }) {
			t.Errorf("e2e/affected.txt: no file matches %s; point it at where that code went", fields[0])
		}
		if len(fields) == 1 {
			t.Errorf("e2e/affected.txt: %s names no scenario", fields[0])
		}
		for _, s := range fields[1:] {
			script, _, _ := strings.Cut(s, "/")
			inSuite := func(n string) bool { return strings.HasPrefix(n, script+"/") }
			_, err := os.Stat(filepath.Join(repoRoot, "e2e", script+".sh"))
			if err != nil || slices.ContainsFunc(nightly, inSuite) && !slices.Contains(nightly, s) {
				t.Errorf("e2e/affected.txt: %s has no scenario %s", fields[0], s)
			}
		}
	}
}
