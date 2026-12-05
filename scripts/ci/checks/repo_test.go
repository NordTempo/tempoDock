package checks

import (
	"bytes"
	"go/ast"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// repoRoot is the repository root, seen from this package.
var repoRoot = filepath.Join("..", "..", "..")

// goTestFiles calls fn with every _test.go file under internal, cmd and
// scripts (third_party is patched upstream code), path relative to the root.
func goTestFiles(t *testing.T, fn func(rel string, src []byte)) {
	t.Helper()
	for _, dir := range []string{"internal", "cmd", "scripts"} {
		err := filepath.WalkDir(filepath.Join(repoRoot, dir), func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, "_test.go") {
				return err
			}
			src, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(repoRoot, p)
			if err != nil {
				return err
			}
			fn(filepath.ToSlash(rel), src)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

// notInPerf are the packages whose benchmarks make perf leaves out on
// purpose, with why. They are run by hand.
var notInPerf = map[string]string{
	"internal/node/remote": "loopback TLS throughput: allocations move about 3% between runs with how TLS records fall, past the gate's noise",
}

// TestEveryBenchmarkRunsInPerf fails for a benchmark `make perf` never
// runs, or runs without measuring well. scripts/perf runs the benchmarks
// of each package that has a *_bench_test.go file (with -benchmem), so a
// benchmark in another package has no budget at all. A benchmark loops
// with b.Loop (or b.RunParallel), which keeps the compiler from dropping
// the work and times only the loop; `for range b.N` does neither.
func TestEveryBenchmarkRunsInPerf(t *testing.T) {
	benchPkgs := map[string]bool{}
	type bench struct{ pkg, pos string }
	var benches []bench
	n := 0
	goTestFiles(t, func(rel string, src []byte) {
		pkg := filepath.Dir(rel)
		if strings.HasSuffix(rel, "_bench_test.go") {
			benchPkgs[pkg] = true
		}
		if !bytes.Contains(src, []byte("func Benchmark")) && !bytes.Contains(src, []byte("b.N")) {
			return
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, rel, src, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && strings.HasPrefix(fd.Name.Name, "Benchmark") && fd.Recv == nil {
				n++
				benches = append(benches, bench{pkg, rel + ": " + fd.Name.Name})
			}
		}
		ast.Inspect(f, func(node ast.Node) bool {
			var over ast.Expr
			switch s := node.(type) {
			case *ast.RangeStmt:
				over = s.X
			case *ast.ForStmt:
				if c, ok := s.Cond.(*ast.BinaryExpr); ok {
					over = c.Y
				}
			}
			if sel, ok := over.(*ast.SelectorExpr); ok && sel.Sel.Name == "N" {
				if id, ok := sel.X.(*ast.Ident); ok && id.Name == "b" {
					t.Errorf("%s: loop with `for b.Loop()` instead of over b.N: it times only the loop and keeps the work from being optimized away",
						fset.Position(node.Pos()))
				}
			}
			return true
		})
	})
	if n < 50 {
		t.Fatalf("found %d benchmarks; is the scan still reading the test files?", n)
	}
	for pkg := range notInPerf {
		if benchPkgs[pkg] {
			t.Errorf("notInPerf names %s, which make perf now runs: remove it", pkg)
		}
	}
	for _, b := range benches {
		if _, skip := notInPerf[b.pkg]; !benchPkgs[b.pkg] && !skip {
			t.Errorf("%s: make perf never runs it, since %s has no *_bench_test.go: move the package's benchmarks into one "+
				"and record their baseline (make perf-baseline PERF_FLAGS=-rerecord=PATTERN), or, if their numbers are too noisy "+
				"to gate, name the package in notInPerf with why", b.pos, b.pkg)
		}
	}
}

// TestIntegrationTestsAreTagged fails for a test file whose name and build
// tag disagree: one named *integration_test.go runs only with real Docker,
// so it needs //go:build integration (or make test runs it without
// Docker), and one with the tag is named so, which is how people and
// TestUnitTestsDontSleep tell them apart.
func TestIntegrationTestsAreTagged(t *testing.T) {
	goTestFiles(t, func(rel string, src []byte) {
		named := strings.HasSuffix(rel, "integration_test.go")
		tagged := needsIntegration(t, rel, src)
		switch {
		case named && !tagged:
			t.Errorf("%s: add //go:build integration as its first line; make test-integration runs it against real Docker", rel)
		case tagged && !named:
			t.Errorf("%s has //go:build integration: name it *_integration_test.go", rel)
		}
	})
}

// needsIntegration reports whether a file's build constraint leaves it
// out of the build without the integration tag whatever the other tags
// are (platform, cgo, ...), and in it with the tag for some of them.
func needsIntegration(t *testing.T, rel string, src []byte) bool {
	var expr constraint.Expr
	for _, line := range strings.Split(string(src), "\n") {
		if strings.HasPrefix(line, "package ") {
			break
		}
		if constraint.IsGoBuild(line) {
			e, err := constraint.Parse(line)
			if err != nil {
				t.Errorf("%s: %v", rel, err)
				return false
			}
			expr = e
		}
	}
	if expr == nil {
		return false
	}
	var others []string
	expr.Eval(func(tag string) bool {
		if tag != "integration" && !slices.Contains(others, tag) {
			others = append(others, tag)
		}
		return false
	})
	withTag := false
	for set := range 1 << len(others) {
		builds := func(integration bool) bool {
			return expr.Eval(func(tag string) bool {
				if tag == "integration" {
					return integration
				}
				return set&(1<<slices.Index(others, tag)) != 0
			})
		}
		if builds(false) {
			return false
		}
		withTag = withTag || builds(true)
	}
	return withTag
}

// TestEveryActionIsPinned fails for a workflow step that uses an action by
// tag or branch: a tag can be moved to other code, a commit SHA can't.
// It also keeps caches out of release.yml, which builds from clean
// downloads so a poisoned cache can't reach a signed release: no
// actions/cache, no local action (ours put Go's caches on the runner
// host), setup-go with `cache: false` and no `cache:` input set to
// anything else. What a `run:` script does there is left to review.
func TestEveryActionIsPinned(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(repoRoot, ".github", "workflows", "*.y*ml"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no workflows found: %v", err)
	}
	uses := regexp.MustCompile(`^\s*(?:-\s+)?uses:\s*([^\s#]+)`)
	pinned := regexp.MustCompile(`@[0-9a-f]{40}$`)
	for _, f := range files {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		name := filepath.Base(f)
		lines := strings.Split(string(src), "\n")
		for i, line := range lines {
			m := uses.FindStringSubmatch(line)
			if m == nil {
				continue
			}
			m[1] = strings.Trim(m[1], `"'`)
			local := strings.HasPrefix(m[1], "./")
			if !local && !pinned.MatchString(m[1]) {
				t.Errorf("%s:%d: pin %s to a full commit SHA, with the tag in a comment (uses: owner/action@<sha> # v1.2.3)", name, i+1, m[1])
			}
			if name != "release.yml" {
				continue
			}
			if local {
				t.Errorf("release.yml:%d: release jobs use no local actions (ours cache on the runner host); use the pinned action itself", i+1)
			}
			if c := stepCache(lines[i+1:]); c != "" && c != "false" {
				t.Errorf("release.yml:%d: release jobs use no caches; drop `cache: %s`", i+1, c)
			}
			if strings.Contains(m[1], "actions/cache") {
				t.Errorf("release.yml:%d: release jobs use no caches; download clean instead", i+1)
			}
			if !local && strings.Contains(m[1], "actions/setup-go") && stepCache(lines[i+1:]) != "false" {
				t.Errorf("release.yml:%d: setup-go caches by default; give it `cache: false`", i+1)
			}
		}
	}
}

// stepCache is the cache: input of the step starting after a uses:
// line, or "" when it sets none.
func stepCache(rest []string) string {
	for _, l := range rest {
		s := strings.TrimSpace(l)
		if strings.HasPrefix(s, "- ") {
			return ""
		}
		if v, ok := strings.CutPrefix(s, "cache:"); ok {
			return strings.Trim(strings.TrimSpace(v), `"'`)
		}
	}
	return ""
}
