package checks

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// TestEveryParallelTestKeepsToItself fails for a test that calls
// t.Parallel and changes what the tests beside it read: a package's
// variable (its own package's or another's), directly or through the test
// helpers it calls, or that counts the process's goroutines. Such a test
// leaves t.Parallel out, and Go runs it before the parallel ones; a value
// every test wants is set in an init.
func TestEveryParallelTestKeepsToItself(t *testing.T) {
	dirs := map[string]bool{}
	goTestFiles(t, func(rel string, src []byte) {
		if strings.Contains(string(src), "t.Parallel()") {
			dirs[filepath.Dir(rel)] = true
		}
	})
	if len(dirs) == 0 {
		t.Fatal("found no parallel tests")
	}
	for dir := range dirs {
		paths, err := filepath.Glob(filepath.Join(repoRoot, dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		files := map[string]string{}
		for _, p := range paths {
			src, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			files[filepath.Base(p)] = string(src)
		}
		for _, problem := range sharedWrites(t, files) {
			t.Errorf("%s: %s", dir, problem)
		}
	}
}

// sharedWrites names the parallel tests in a package's files (by name)
// that change shared state, with what they change.
func sharedWrites(t *testing.T, files map[string]string) []string {
	t.Helper()
	fset := token.NewFileSet()
	parsed := map[string]*ast.File{}
	vars := map[string]bool{}
	for name, src := range files {
		f, err := parser.ParseFile(fset, name, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		parsed[name] = f
		for _, d := range f.Decls {
			if g, ok := d.(*ast.GenDecl); ok && g.Tok == token.VAR {
				for _, s := range g.Specs {
					for _, n := range s.(*ast.ValueSpec).Names {
						vars[n.Name] = n.Name != "_"
					}
				}
			}
		}
	}

	type function struct {
		writes, calls []string
		parallel      bool
	}
	funcs := map[string]*function{}
	for name, f := range parsed {
		if !strings.HasSuffix(name, "_test.go") {
			continue
		}
		imports := map[string]bool{}
		for _, i := range f.Imports {
			p, _ := strconv.Unquote(i.Path.Value)
			p = p[strings.LastIndex(p, "/")+1:]
			if i.Name != nil {
				p = i.Name.Name
			}
			imports[p] = true
		}
		// shared is the package variable e is, or is a part of.
		shared := func(e ast.Expr) string {
			for {
				switch x := e.(type) {
				case *ast.IndexExpr:
					e = x.X
				case *ast.ParenExpr:
					e = x.X
				case *ast.SelectorExpr:
					if id, ok := x.X.(*ast.Ident); ok && id.Obj == nil && imports[id.Name] {
						return id.Name + "." + x.Sel.Name
					}
					e = x.X
				case *ast.Ident:
					if vars[x.Name] && (x.Obj == nil || f.Scope.Lookup(x.Name) == x.Obj) {
						return x.Name
					}
					return ""
				default:
					return ""
				}
			}
		}
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil || fd.Name.Name == "init" || fd.Name.Name == "TestMain" {
				continue
			}
			key := fd.Name.Name
			if fd.Recv != nil {
				key = "." + key
			}
			fn := funcs[key]
			if fn == nil {
				fn = &function{}
				funcs[key] = fn
			}
			wrote := func(e ast.Expr) {
				if v := shared(e); v != "" {
					fn.writes = append(fn.writes, "sets "+v)
				}
			}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.AssignStmt:
					if x.Tok != token.DEFINE {
						for _, l := range x.Lhs {
							wrote(l)
						}
					}
				case *ast.IncDecStmt:
					wrote(x.X)
				case *ast.CallExpr:
					switch {
					case isCall(x, "t", "Parallel"):
						fn.parallel = true
					case isCall(x, "runtime", "NumGoroutine"):
						fn.writes = append(fn.writes, "counts the process's goroutines")
					}
					switch c := x.Fun.(type) {
					case *ast.Ident:
						fn.calls = append(fn.calls, c.Name)
					case *ast.SelectorExpr:
						fn.calls = append(fn.calls, "."+c.Sel.Name)
					}
				}
				return true
			})
		}
	}

	var problems []string
	for name, fn := range funcs {
		if !fn.parallel || !strings.HasPrefix(name, "Test") {
			continue
		}
		seen := map[string]bool{}
		var walk func(string)
		walk = func(n string) {
			f := funcs[n]
			if f == nil || seen[n] {
				return
			}
			seen[n] = true
			for _, w := range f.writes {
				problems = append(problems, name+" calls t.Parallel and "+w+" (in "+strings.TrimPrefix(n, ".")+")")
			}
			for _, c := range f.calls {
				walk(c)
			}
		}
		walk(name)
	}
	slices.Sort(problems)
	return slices.Compact(problems)
}

func TestSharedWritesFollowsHelpers(t *testing.T) {
	got := sharedWrites(t, map[string]string{
		"a.go": "package a\nvar wait, other int",
		"a_test.go": `package a
import ("runtime"; "testing"; "x/version")
type h struct{}
func init() { wait = 1 }
func helper() { version.Version = "v2" }
func (h) slow() { once.Do(func() { wait = 2 }) }
func TestDirect(t *testing.T) { t.Parallel(); wait++ }
func TestHelper(t *testing.T) { t.Parallel(); helper() }
func TestMethod(t *testing.T) { t.Parallel(); h{}.slow() }
func TestCounts(t *testing.T) { t.Parallel(); _ = runtime.NumGoroutine() }
func TestSerial(t *testing.T) { wait = 3 }
func TestLocal(t *testing.T) { t.Parallel(); wait := 1; wait = 2; var other struct{ n int }; other.n = 1; _ = wait }
`,
	})
	want := []string{
		"TestCounts calls t.Parallel and counts the process's goroutines (in TestCounts)",
		"TestDirect calls t.Parallel and sets wait (in TestDirect)",
		"TestHelper calls t.Parallel and sets version.Version (in helper)",
		"TestMethod calls t.Parallel and sets wait (in slow)",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
