package main

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// testGraph is a small module: core imports store, api imports core,
// cli's tests import api, docs/guide embeds its markdown, and mail embeds
// its templates directory.
func testGraph() *graph {
	pkgs := []*pkg{
		{ImportPath: "m/store", Dir: "internal/store"},
		{ImportPath: "m/core", Dir: "internal/core", Imports: []string{"m/store"}},
		{ImportPath: "m/api", Dir: "internal/api", Imports: []string{"m/core", "fmt"}},
		{ImportPath: "m/cli", Dir: "internal/cli", XTestImports: []string{"m/api"}},
		{ImportPath: "m/guide", Dir: "docs/guide"},
		{ImportPath: "m/mail", Dir: "internal/mail", EmbedPatterns: []string{"all:templates"}, TestEmbedPatterns: []string{"*.golden"}},
	}
	g := &graph{pkgs: map[string]*pkg{}, reads: map[string][]string{
		"docs/guide":   {"docs/guide/agents.md"},
		"internal/cli": {"web/src/routes"},
	}, replaced: []string{"third_party/huma"}}
	for _, p := range pkgs {
		g.pkgs[p.Dir] = p
	}
	return g
}

func TestAffectedPackages(t *testing.T) {
	g := testGraph()
	for _, tc := range []struct {
		name     string
		files    []string
		changed  []string
		affected []string
	}{
		{"a Go file: its package and direct importers", []string{"internal/store/x.go"},
			[]string{"internal/store"}, []string{"internal/core", "internal/store"}},
		{"importers by tests count", []string{"internal/api/a_test.go"},
			[]string{"internal/api"}, []string{"internal/api", "internal/cli"}},
		{"an embedded file", []string{"docs/guide/agents.md"},
			[]string{"docs/guide"}, []string{"docs/guide"}},
		{"a file under a directory a test reads", []string{"web/src/routes/_app.tsx"},
			[]string{"internal/cli"}, []string{"internal/cli"}},
		{"testdata", []string{"internal/core/testdata/plan.json"},
			[]string{"internal/core"}, []string{"internal/api", "internal/core"}},
		{"a Go fixture in testdata", []string{"internal/core/testdata/fixture.go"},
			[]string{"internal/core"}, []string{"internal/api", "internal/core"}},
		{"assembly go build compiles into the package", []string{"internal/store/sum_amd64.s"},
			[]string{"internal/store"}, []string{"internal/core", "internal/store"}},
		{"a deleted file an embed pattern names", []string{"internal/mail/templates/invite.html"},
			[]string{"internal/mail"}, []string{"internal/mail"}},
		{"a deleted file a test's embed glob names", []string{"internal/mail/invite.golden"},
			[]string{"internal/mail"}, []string{"internal/mail"}},
		{"nothing Go reads", []string{"web/src/app.tsx", "README.md", "Makefile"}, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed, all := g.changedPackages(tc.files)
			if all {
				t.Fatal("all packages, want some")
			}
			if !slices.Equal(changed, tc.changed) {
				t.Errorf("changed %v, want %v", changed, tc.changed)
			}
			if got := g.affected(changed); !slices.Equal(got, tc.affected) {
				t.Errorf("affected %v, want %v", got, tc.affected)
			}
		})
	}
	for _, f := range []string{
		"go.sum",
		"third_party/huma/huma.go", // go.mod replaces Huma with it
		"internal/gone/gone.go",    // a package deleted: its importers break
	} {
		if _, all := g.changedPackages([]string{f}); !all {
			t.Errorf("%s: want all packages", f)
		}
	}
}

func TestPkgReads(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "internal", "core")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	src := `package core
var a = "../../web/src/routes"
var b = filepath.Join("..", "..", "docs", "guide")
var c = filepath.Join("..", "..", "..")
var d = "../../.."
func f() {
	root := filepath.Join(UP, UP)
	filepath.WalkDir(filepath.Join(root, "web", "src"), nil)
	filepath.Join(unknown, "docs")
}
`
	// UP keeps this file's own scan (go-reads) from reading web/src.
	src = strings.ReplaceAll(src, "UP", `".."`)
	if err := os.WriteFile(filepath.Join(dir, "x_test.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	reads, err := pkgReads(root, &pkg{Dir: "internal/core", TestGoFiles: []string{"x_test.go"}, EmbedFiles: []string{"seed/a.sql"}})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"docs/guide", "internal/core/seed/a.sql", "web/src", "web/src/routes"}
	if !slices.Equal(reads, want) {
		t.Errorf("reads %v, want %v", reads, want)
	}
}

// TestToolVersionsMatchCI keeps make check's golangci-lint and sqlc at the
// versions CI installs.
func TestToolVersionsMatchCI(t *testing.T) {
	ci, err := os.ReadFile("../../.github/workflows/ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"golangci/golangci-lint v" + golangciVersion + " ", "sqlc-dev/sqlc v" + sqlcVersion + " "} {
		if !strings.Contains(string(ci), want) {
			t.Errorf("ci.yml installs no %q: set golangciVersion and sqlcVersion in scripts/check/runner.go to CI's versions", strings.TrimSpace(want))
		}
	}
}

// TestGeneratorsAreKnown fails when a //go:generate directive appears that
// make check's generate step doesn't run.
func TestGeneratorsAreKnown(t *testing.T) {
	known := []string{
		"internal/store/store.go://go:generate sqlc generate",
		"web/embed.go://go:generate go run ../cmd/dock openapi -o openapi.json",
		"web/embed.go://go:generate go run ../cmd/dock cli-spec -o cli.json",
		"scripts/check/adrindex.go://go:generate go run . adr-index",
	}
	out, err := git("../..", "grep", "--untracked", "--full-name", "-e", "^//go:generate ", "--", "*.go", ":!third_party")
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range lines(out) {
		if !slices.Contains(known, d) {
			t.Errorf("%s: make check doesn't run this generator: add it to generate in scripts/check/main.go and to known here", d)
		}
	}
}

func TestRewrittenSet(t *testing.T) {
	before := map[string]string{"graph.go": "staged", "main.go": "a"}
	after := map[string]string{"main.go": "b", "lock.go": "c"}
	// graph.go went back to its staged content: no longer dirty, rewritten.
	got := slices.Sorted(maps.Keys(rewrittenSet(before, after)))
	if want := []string{"graph.go", "lock.go", "main.go"}; !slices.Equal(got, want) {
		t.Errorf("rewritten %v, want %v", got, want)
	}
}

// TestGraphSeesIntegrationImports: a change to a test helper reaches the
// integration tests that import it, which vet compiles (they need Docker
// to run).
func TestGraphSeesIntegrationImports(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	g, err := loadGraph(root, root)
	if err != nil {
		t.Fatal(err)
	}
	got := g.affected([]string{"internal/data/mysql/mysqltest"})
	if !slices.Contains(got, "internal/data/mysql/wire") {
		t.Errorf("affected %v, want internal/data/mysql/wire (its integration_test.go imports mysqltest)", got)
	}
}

// TestRewritesJoinThePlan: a Biome setting alone reaches no Go package,
// but a file the formatter rewrites with it can be one a Go test reads.
func TestRewritesJoinThePlan(t *testing.T) {
	g := testGraph()
	ch := change{files: []string{"web/biome.json"}}
	if p := changePlan(ch, g); slices.Contains(p.testDirs, "internal/cli") {
		t.Fatalf("before the rewrite: tests %v, want no internal/cli", p.testDirs)
	}
	ch, err := ch.with("../..", []string{"web/src/routes/_app.tsx"})
	if err != nil {
		t.Fatal(err)
	}
	if p := changePlan(ch, g); !slices.Contains(p.testDirs, "internal/cli") {
		t.Errorf("after the rewrite: tests %v, want internal/cli (its test reads web/src/routes)", p.testDirs)
	}
}

// TestOpenapiStale: the spec is regenerated for Go code internal/api
// links and for Huma, which go.mod replaces with third_party/huma.
func TestOpenapiStale(t *testing.T) {
	g := testGraph()
	for f, want := range map[string]bool{
		"internal/store/x.go":        true,
		"internal/store/x_test.go":   false,
		"internal/cli/x.go":          false,
		"third_party/huma/schema.go": true,
		"web/src/app.tsx":            false,
	} {
		if got := openapiStale(plan{files: []string{f}}, g); got != want {
			t.Errorf("%s: %v, want %v", f, got, want)
		}
	}
}

// TestTreeWideChecksRunOnAnyChange: scripts/ci/checks reads
// docs/performance.md and web/src, so a change to either alone runs it.
func TestTreeWideChecksRunOnAnyChange(t *testing.T) {
	for _, f := range []string{"docs/performance.md", "web/src/features/help/topics.ts"} {
		p := changePlan(change{files: []string{f}}, testGraph())
		if !slices.Contains(p.testDirs, "scripts/ci/checks") {
			t.Errorf("%s: tests %v, want scripts/ci/checks", f, p.testDirs)
		}
	}
}
