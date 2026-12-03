package checks

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// timerCalls are the calls that arm a timer or ticker. afterCaught is
// core's time.AfterFunc with panic recovery (internal/core/caught.go).
var timerCalls = []string{"time.NewTicker", "time.Tick", "time.NewTimer", "time.AfterFunc", "afterCaught"}

// TestEveryTimerIsListed fails for a Go file that arms a timer or ticker
// and isn't named in the Where column of docs/performance.md's table of
// everything periodic: the daemon shares a small server with the apps it
// hosts, and an idle daemon must stay idle. One-shot timeouts are written
// as context.WithTimeout (or time.After in a select) and aren't listed.
func TestEveryTimerIsListed(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	doc, err := os.ReadFile(filepath.Join(root, "docs", "performance.md"))
	if err != nil {
		t.Fatal(err)
	}
	listed := listedFiles(string(doc))
	if len(listed) < 20 {
		t.Fatalf("read %d files from performance.md's timer table; is its Where column still the second?", len(listed))
	}

	for f := range listed {
		if _, err := os.Stat(filepath.Join(root, f)); err != nil {
			t.Errorf("docs/performance.md's timer table names %s, which doesn't exist: point the row at the file that has the timer now, or remove the row with the timer", f)
		}
	}

	var missing []string
	for _, dir := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return err
			}
			rel, err := filepath.Rel(root, p)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			if call := armsTimer(t, p); call != "" && !listed[rel] {
				missing = append(missing, rel+" ("+call+")")
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, m := range missing {
		t.Errorf("%s arms a timer that docs/performance.md doesn't list. An idle daemon does nothing: "+
			"follow Docker events or the event bus, or wait on a channel, instead of waking on a timer. "+
			"If the timer has to stay, say why in a doc comment and add a row to the table under \"Idle means idle\" "+
			"naming this file in `Where`, with its interval, when it runs and what each run costs.", m)
	}
}

// armsTimer returns the first timer call in the Go file at p, or "".
func armsTimer(t *testing.T, p string) string {
	f, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	var found string
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || found != "" {
			return found == ""
		}
		var name string
		switch fn := call.Fun.(type) {
		case *ast.SelectorExpr:
			name = fn.Sel.Name
			if x, ok := fn.X.(*ast.Ident); ok && x.Name == "time" {
				name = "time." + name
			}
		case *ast.Ident:
			name = fn.Name
		}
		if slices.Contains(timerCalls, name) {
			found = name
		}
		return true
	})
	return found
}

// backticked is a code span in a table cell.
var backticked = regexp.MustCompile("`([^`]+)`")

// listedFiles returns the Go files named in the Where column of the
// table's rows: a path from the repository root, or a bare file name in
// the directory of the path before it in the cell
// (`internal/core/retention.go`, `prune.go`).
func listedFiles(doc string) map[string]bool {
	files := map[string]bool{}
	for line := range strings.Lines(doc) {
		cells := strings.Split(line, "|")
		if !strings.HasPrefix(line, "| ") || len(cells) < 4 {
			continue
		}
		dir := ""
		for _, m := range backticked.FindAllStringSubmatch(cells[2], -1) {
			name := m[1]
			if !strings.HasSuffix(name, ".go") {
				continue
			}
			if strings.Contains(name, "/") {
				dir = path.Dir(name)
			} else {
				name = path.Join(dir, name)
			}
			files[name] = true
		}
	}
	return files
}
