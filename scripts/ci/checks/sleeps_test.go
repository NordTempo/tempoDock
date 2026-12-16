package checks

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// sleepBudget is the number of time.Sleep calls left in unit tests
// outside a synctest bubble and outside a polling loop. TestUnitTestsDontSleep
// fails above it, and below it so that a removed sleep lowers it and no
// new one slips into the gap. Those left (2026-12-03) are mostly checks
// that nothing more happens for a while (no probe after a check is
// removed, no call during a rate limit), fakes slow on purpose and
// delayed cancels; a few still let a goroutine start
// (internal/node/caddy/wake_test.go, internal/node/remote/dial_test.go)
// and are to be replaced with a barrier.
const sleepBudget = 26

// TestUnitTestsDontSleep counts time.Sleep in unit tests (integration
// tests, behind //go:build integration, run against real Docker and may
// wait for it). A test that sleeps for something to happen fails on a slow
// runner and wastes time on a fast one. A sleep inside synctest.Test is
// fake time and costs nothing, and one in a loop polls a condition up to a
// deadline (as eventually does), so neither counts.
func TestUnitTestsDontSleep(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	var found []string
	for _, dir := range []string{"internal", "cmd", "scripts"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, "_test.go") {
				return err
			}
			src, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			if bytes.Contains(src, []byte("//go:build integration")) {
				return nil
			}
			rel, err := filepath.Rel(root, p)
			if err != nil {
				return err
			}
			found = append(found, realSleeps(t, filepath.ToSlash(rel), src)...)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	switch {
	case len(found) > sleepBudget:
		t.Errorf("%d time.Sleep calls in unit tests, over the budget of %d:\n  %s\n"+
			"A test that sleeps for something to happen fails on a loaded runner and is slow on an idle one. "+
			"Wait for the thing itself: a channel or barrier the code closes, a bus event, eventually(...) or h.settled() in core, "+
			"or run the test in synctest.Test, where time.Sleep is fake time. "+
			"A fake server that delays its reply on purpose may sleep: raise sleepBudget in scripts/ci/checks/sleeps_test.go and say why in the PR.",
			len(found), sleepBudget, strings.Join(found, "\n  "))
	case len(found) < sleepBudget:
		t.Errorf("%d time.Sleep calls in unit tests, under the budget of %d: lower sleepBudget in scripts/ci/checks/sleeps_test.go to %d.",
			len(found), sleepBudget, len(found))
	}
}

// realSleeps returns the position of every time.Sleep in src that isn't
// inside a function literal passed to synctest.Test or synctest.Run.
func realSleeps(t *testing.T, name string, src []byte) []string {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	var stack []ast.Node
	ast.Inspect(f, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		stack = append(stack, n)
		if isCall(n, "time", "Sleep") && !inBubble(stack) && !inLoop(stack) {
			found = append(found, fmt.Sprint(fset.Position(n.Pos())))
		}
		return true
	})
	return found
}

// inBubble reports whether the node at the top of stack runs in a
// synctest bubble: inside a function literal that is an argument of
// synctest.Test or synctest.Run.
func inBubble(stack []ast.Node) bool {
	for i := len(stack) - 1; i > 0; i-- {
		if _, ok := stack[i].(*ast.FuncLit); ok && (isCall(stack[i-1], "synctest", "Test") || isCall(stack[i-1], "synctest", "Run")) {
			return true
		}
	}
	return false
}

// inLoop reports whether the node at the top of stack is in a loop of
// its own function that polls: one with a condition, or one that can
// leave early (a break or return), so it checks something again after
// each sleep, up to a deadline, the way eventually does. A loop that only
// repeats a fixed wait isn't one.
func inLoop(stack []ast.Node) bool {
	for _, s := range slices.Backward(stack) {
		switch n := s.(type) {
		case *ast.ForStmt:
			if n.Cond != nil || exits(n.Body) {
				return true
			}
		case *ast.RangeStmt:
			if exits(n.Body) {
				return true
			}
		case *ast.FuncLit, *ast.FuncDecl:
			return false
		}
	}
	return false
}

// exits reports whether body has a break or return of its own (not in a
// nested function literal).
func exits(body *ast.BlockStmt) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			found = true
		case *ast.BranchStmt:
			found = found || n.Tok == token.BREAK
		}
		return !found
	})
	return found
}

// isCall reports whether n is a call of pkg.name.
func isCall(n ast.Node, pkg, name string) bool {
	call, ok := n.(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != name {
		return false
	}
	x, ok := sel.X.(*ast.Ident)
	return ok && x.Name == pkg
}
