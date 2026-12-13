package checks

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestEveryPathDiffersByMoreThanCase fails for two tracked files whose
// paths match once case and a script extension are ignored, such as
// board.ts and Board.tsx: on macOS's case-insensitive file system an
// import of "./board" can't tell them apart, so the web build breaks
// there and nowhere else. It stats the index and every directory it
// lists, so go test reruns it when a file is added, renamed or staged.
func TestEveryPathDiffersByMoreThanCase(t *testing.T) {
	index := strings.TrimSpace(git(t, "rev-parse", "--path-format=absolute", "--git-path", "index"))
	stat(t, index)
	seen := map[string]string{}
	dirs := map[string]bool{}
	for path := range strings.SplitSeq(strings.TrimSuffix(git(t, "ls-files", "-z"), "\x00"), "\x00") {
		if dir := filepath.Dir(path); !dirs[dir] {
			dirs[dir] = true
			stat(t, filepath.Join(repoRoot, dir))
		}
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

// git runs git on repoRoot's own repository and index and returns its output.
func git(t *testing.T, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", repoRoot}, args...)...)
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		switch name {
		case "GIT_DIR", "GIT_INDEX_FILE", "GIT_WORK_TREE", "GIT_COMMON_DIR":
		default:
			cmd.Env = append(cmd.Env, kv)
		}
	}
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func stat(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
}
