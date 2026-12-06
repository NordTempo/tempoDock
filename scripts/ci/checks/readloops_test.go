package checks

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestEveryReadLoopFinishes fails for rows read with rows.Next whose
// rows.Err is never asked before the variable takes another query's rows
// or the function ends. rows.Next stops at an error as it stops at the
// end, and rows.Close doesn't report it, so a read cut off by an error
// would pass for a whole one. Handing the rows to another function
// (finish(rows), a scan helper) or returning them counts as asking.
func TestEveryReadLoopFinishes(t *testing.T) {
	fset := token.NewFileSet()
	for _, dir := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join(repoRoot, dir), func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return err
			}
			src, err := os.ReadFile(p)
			if err != nil || !strings.Contains(string(src), ".Next()") {
				return err
			}
			f, err := parser.ParseFile(fset, p, src, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(repoRoot, p)
			if err != nil {
				return err
			}
			for _, decl := range f.Decls {
				if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil {
					for _, q := range unfinishedReads(fn.Body) {
						t.Errorf("%s:%d: %s is read with %[3]s.Next() but %[3]s.Err() is never checked before it is replaced or the function returns; check it, or end the loop with finish(%[3]s) where the package has one",
							filepath.ToSlash(rel), fset.Position(q.Pos()).Line, q.Name)
					}
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

// unfinishedReads returns the variables in body assigned a query's rows
// that are read with Next but not asked Err (see
// TestEveryReadLoopFinishes), each at the assignment. A query's rows are
// followed up to the next plain = to the same name.
func unfinishedReads(body *ast.BlockStmt) []*ast.Ident {
	type assign struct {
		name  *ast.Ident
		query bool
		// redeclares is a :=, which may declare a new variable in an
		// inner block rather than replace this one.
		redeclares bool
	}
	var assigns []assign
	ast.Inspect(body, func(n ast.Node) bool {
		if a, ok := n.(*ast.AssignStmt); ok {
			for _, l := range a.Lhs {
				if id, ok := l.(*ast.Ident); ok && id.Name != "_" {
					assigns = append(assigns, assign{id, isQuery(a.Rhs[0]), a.Tok == token.DEFINE})
				}
			}
		}
		return true
	})
	var out []*ast.Ident
	for i, a := range assigns {
		if !a.query {
			continue
		}
		end := body.End()
		for _, later := range assigns[i+1:] {
			if later.name.Name == a.name.Name && !later.redeclares {
				end = later.name.Pos()
				break
			}
		}
		next, asked := false, false
		ast.Inspect(body, func(n ast.Node) bool {
			if n == nil || n.End() <= a.name.Pos() || n.Pos() >= end {
				return n == nil || n.Pos() < end
			}
			switch n := n.(type) {
			case *ast.CallExpr:
				switch method(n, a.name.Name) {
				case "Next":
					next = next || len(n.Args) == 0
				case "Err":
					asked = true
				}
				for _, arg := range n.Args {
					if id, ok := arg.(*ast.Ident); ok && id.Name == a.name.Name {
						asked = true
					}
				}
			case *ast.ReturnStmt:
				for _, r := range n.Results {
					if id, ok := r.(*ast.Ident); ok && id.Name == a.name.Name {
						asked = true
					}
				}
			}
			return true
		})
		if next && !asked {
			out = append(out, a.name)
		}
	}
	return out
}

// isQuery reports whether e calls a Query or QueryContext method with a
// query to run (url.URL.Query takes none).
func isQuery(e ast.Expr) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	return ok && (sel.Sel.Name == "Query" && len(call.Args) >= 1 || sel.Sel.Name == "QueryContext" && len(call.Args) >= 2)
}

// method returns the name of the method call calls on the variable
// name, or "".
func method(call *ast.CallExpr, name string) string {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	if id, ok := sel.X.(*ast.Ident); ok && id.Name == name {
		return sel.Sel.Name
	}
	return ""
}
