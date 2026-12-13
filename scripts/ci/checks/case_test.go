package checks

import (
	"os/exec"
	"strings"
	"testing"
)

// TestEveryPathDiffersByMoreThanCase fails for two tracked files whose
// paths match once case and a script extension are ignored, such as
// board.ts and Board.tsx: on macOS's case-insensitive file system an
// import of "./board" can't tell them apart, so the web build breaks
// there and nowhere else.
func TestEveryPathDiffersByMoreThanCase(t *testing.T) {
	out, err := exec.Command("git", "-C", repoRoot, "ls-files").Output()
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]string{}
	for _, path := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		key := strings.ToLower(path)
		for _, ext := range []string{".tsx", ".ts", ".jsx", ".js"} {
			if trimmed, ok := strings.CutSuffix(key, ext); ok {
				key = trimmed
				break
			}
		}
		if other, ok := seen[key]; ok {
			t.Errorf("%s and %s differ only in case (or a script extension); rename one, macOS can't tell them apart", other, path)
		}
		seen[key] = path
	}
}
