package core

import (
	"go/ast"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"
)

// TestEveryAuditActionHasWords fails for an audit action core records
// that the UI has no words for: Activity would show its raw key. It finds
// every call to a Core method named audit* that takes an action, reads the
// action when it is a literal, and looks it up in the words table of
// web/src/features/audit/AuditTable.tsx.
func TestEveryAuditActionHasWords(t *testing.T) {
	t.Parallel()
	src, err := os.ReadFile(filepath.Join("..", "..", "web", "src", "features", "audit", "AuditTable.tsx"))
	if err != nil {
		t.Fatal(err)
	}
	words := map[string]bool{}
	for _, m := range wordKey.FindAllStringSubmatch(string(src), -1) {
		words[m[1]] = true
	}
	if len(words) < 100 {
		t.Fatalf("read %d words from AuditTable.tsx; is words still a map from \"area.verb\" keys?", len(words))
	}

	fset, funcs := coreFuncs(t)
	// The argument index of action in each audit method.
	actionAt := map[string]int{}
	for _, fd := range funcs {
		if fd.Recv == nil || !auditMethod.MatchString(fd.Name.Name) {
			continue
		}
		i := 0
		for _, f := range fd.Type.Params.List {
			for _, n := range f.Names {
				if n.Name == "action" {
					actionAt[fd.Name.Name] = i
				}
				i++
			}
		}
	}
	if actionAt["audit"] != 2 {
		t.Fatalf("audit takes action at %d; the scan is broken", actionAt["audit"])
	}

	found := 0
	for _, fd := range funcs {
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			at, ok := actionAt[sel.Sel.Name]
			if !ok || at >= len(call.Args) {
				return true
			}
			lit, ok := call.Args[at].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true // passed on from a caller, whose literal is checked there
			}
			action, _ := strconv.Unquote(lit.Value)
			found++
			if !words[action] {
				t.Errorf("%s: audit action %q has no words in web/src/features/audit/AuditTable.tsx: "+
					"add [label, past] to its words so Activity shows it in plain words", fset.Position(lit.Pos()), action)
			}
			return true
		})
	}
	for verb := range errorVerbs {
		if !words["error."+verb] {
			t.Errorf("audit action %q has no words in web/src/features/audit/AuditTable.tsx", "error."+verb)
		}
	}
	if found < 200 {
		t.Fatalf("found only %d audit calls; the scan is broken", found)
	}
}

// auditMethod names the Core methods that record an audit event.
var auditMethod = regexp.MustCompile(`^audit[A-Z]?\w*$`)

// wordKey matches a key of AuditTable.tsx's words: `"area.verb": [`.
var wordKey = regexp.MustCompile(`(?m)^\s+"?([a-z0-9_]+\.[a-z0-9_.]+)"?:\s*\[`)
