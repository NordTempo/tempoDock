package checks

import (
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
			f, err := parser.ParseFile(fset, p, src, 0)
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
// followed up to the next assignment to the same variable, told apart
// from others of the same name by the parser's scopes.
func unfinishedReads(body *ast.BlockStmt) []*ast.Ident {
	type assign struct {
		name  *ast.Ident
		query bool
	}
	var assigns []assign
	ast.Inspect(body, func(n ast.Node) bool {
		if a, ok := n.(*ast.AssignStmt); ok {
			for _, l := range a.Lhs {
				if id, ok := l.(*ast.Ident); ok && id.Obj != nil {
					assigns = append(assigns, assign{id, isQuery(a.Rhs[0])})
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
		is := func(e ast.Expr) bool {
			id, ok := e.(*ast.Ident)
			return ok && id.Obj == a.name.Obj
		}
		end := body.End()
		for _, later := range assigns[i+1:] {
			if is(later.name) {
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
				if sel, ok := n.Fun.(*ast.SelectorExpr); ok && is(sel.X) {
					next = next || sel.Sel.Name == "Next" && len(n.Args) == 0
					asked = asked || sel.Sel.Name == "Err"
				}
				asked = asked || slices.ContainsFunc(n.Args, is)
			case *ast.ReturnStmt:
				asked = asked || slices.ContainsFunc(n.Results, is)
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

func TestUnfinishedReadsFollowsTheVariable(t *testing.T) {
	cases := map[string]struct {
		body string
		want int
	}{
		"never asked":          {"rows, _ := db.Query(q); for rows.Next() {}", 1},
		"asked":                {"rows, _ := db.Query(q); for rows.Next() {}; return rows.Err()", 0},
		"handed on":            {"rows, _ := db.Query(q); for rows.Next() {}; return finish(rows)", 0},
		"inner rows assigned":  {"rows, _ := db.Query(q); for rows.Next() {}; { rows := 0; rows = 1; _ = rows }; return rows.Err()", 0},
		"replaced by :=":       {"rows, _ := db.Query(q); for rows.Next() {}; rows, err := db.Query(q); _ = err; return rows.Err()", 1},
		"replaced by =":        {"rows, _ := db.Query(q); for rows.Next() {}; rows, _ = db.Query(q); return rows.Err()", 1},
		"next with a dest arg": {"rows, _ := db.Query(q); for rows.Next(dest) == nil {}", 0},
	}
	for name, c := range cases {
		f, err := parser.ParseFile(token.NewFileSet(), "x.go", "package x\nfunc f() error {"+c.body+"}", 0)
		if err != nil {
			t.Fatal(err)
		}
		if got := unfinishedReads(f.Decls[0].(*ast.FuncDecl).Body); len(got) != c.want {
			t.Errorf("%s: got %d unfinished reads, want %d", name, len(got), c.want)
		}
	}
}
