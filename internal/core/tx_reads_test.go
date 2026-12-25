package core

import (
	"go/ast"
	"testing"
)

// txReads are the functions that read past their transaction from before
// the check, as caller>callee. It may only shrink.
var txReads = map[string]bool{
	"checkPublicDomain>publicBase": true,
}

// TestTransactionsReadThroughTheirOwn fails for a transaction that calls
// a method of Core that reads or writes through c.store. That takes a
// second of the store's few connections: with enough writers waiting none
// is left, and all stand still until SQLite gives up. Give the callee the
// transaction's *store.Queries.
func TestTransactionsReadThroughTheirOwn(t *testing.T) {
	t.Parallel()
	fset, funcs := coreFuncs(t)
	takesQueries := func(ft *ast.FuncType) bool {
		for _, p := range ft.Params.List {
			if star, ok := p.Type.(*ast.StarExpr); ok {
				if sel, ok := star.X.(*ast.SelectorExpr); ok && sel.Sel.Name == "Queries" {
					return true
				}
			}
		}
		return false
	}
	// calls are the methods of c that n calls, leaving out what runs in a
	// transaction of its own; stores says it uses c.store itself.
	calls := func(n ast.Node) (methods []*ast.SelectorExpr, stores bool) {
		ast.Inspect(n, func(n ast.Node) bool {
			if lit, ok := n.(*ast.FuncLit); ok && takesQueries(lit.Type) {
				return false
			}
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if inner, ok := sel.X.(*ast.SelectorExpr); ok && inner.Sel.Name == "store" && isIdent(inner.X, "c") {
				stores = true
			}
			if isIdent(sel.X, "c") {
				methods = append(methods, sel)
			}
			return true
		})
		return methods, stores
	}
	uses := map[string][]*ast.SelectorExpr{}
	reads := map[string]bool{}
	for _, fd := range funcs {
		if fd.Recv == nil || takesQueries(fd.Type) {
			continue
		}
		methods, stores := calls(fd.Body)
		uses[fd.Name.Name] = append(uses[fd.Name.Name], methods...)
		reads[fd.Name.Name] = reads[fd.Name.Name] || stores
	}
	for grew := true; grew; {
		grew = false
		for name, methods := range uses {
			for _, m := range methods {
				if !reads[name] && reads[m.Sel.Name] {
					reads[name], grew = true, true
				}
			}
		}
	}
	seen := map[string]bool{}
	check := func(caller string, body ast.Node) {
		methods, stores := calls(body)
		if stores {
			t.Errorf("%s: %s uses c.store in a transaction: use the transaction's queries", fset.Position(body.Pos()), caller)
		}
		for _, m := range methods {
			if key := caller + ">" + m.Sel.Name; reads[m.Sel.Name] && !txReads[key] {
				t.Errorf("%s: %s calls %s in a transaction, which uses c.store: give it the transaction's queries", fset.Position(m.Pos()), caller, m.Sel.Name)
			} else if reads[m.Sel.Name] {
				seen[key] = true
			}
		}
	}
	for _, fd := range funcs {
		if takesQueries(fd.Type) {
			check(fd.Name.Name, fd.Body)
		}
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			if lit, ok := n.(*ast.FuncLit); ok && takesQueries(lit.Type) {
				check(fd.Name.Name, lit.Body)
			}
			return true
		})
	}
	for key := range txReads {
		if !seen[key] {
			t.Errorf("%s is gone: take it off txReads", key)
		}
	}
}

func isIdent(e ast.Expr, name string) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == name
}
