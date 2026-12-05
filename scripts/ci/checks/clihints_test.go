package checks

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestEveryCliHintQuotesForTheShell fails on a `dock` command in the UI
// that quotes a value with JSON.stringify: a CLI hint is pasted into a
// shell, where `$` and backticks inside double quotes still expand.
func TestEveryCliHintQuotesForTheShell(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	err := filepath.WalkDir(filepath.Join(root, "web", "src"), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".tsx") && !strings.HasSuffix(p, ".ts") {
			return err
		}
		src, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for i, line := range strings.Split(string(src), "\n") {
			if strings.Contains(line, "`dock ") && strings.Contains(line, "JSON.stringify(") {
				rel, _ := filepath.Rel(root, p)
				t.Errorf("%s:%d quotes a CLI hint's value with JSON.stringify; use shellQuote (web/src/ui/shellQuote.ts)", filepath.ToSlash(rel), i+1)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
