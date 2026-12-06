// Command check answers "is my change good?" in one run, for people and
// agents alike. Against the merge base with origin/main (committed,
// staged, unstaged and untracked files) it:
//
//  1. formats the changed Go files (gofmt, goimports) and, when the UI or
//     the site changed, runs their pnpm format;
//  2. regenerates what the change makes stale: sqlc's code, the OpenAPI
//     spec, the UI's API client, the analytics recorder, the feature map,
//     the ADR index;
//  3. runs golangci-lint on the changed packages, go vet on them and
//     their importers, and the scripts/ci checks;
//  4. tests the changed packages and the packages that import them, the
//     tree-wide checks in scripts/ci/checks, the Caddy and analytics
//     modules when they changed, and pnpm check for the UI and the site.
//
// Each step prints one line, ok or FAIL, and a failing step the tail of
// its output; the exit status is non-zero when one failed. Which parts a
// change reaches comes from scripts/ci/changes.sh, as in CI.
//
//	make check            # the change against origin/main
//	make check FULL=1     # everything
//	make check BASE=REV   # the change against another base
//	make lint             # the static part, everything (CI's lint job)
//	make hooks            # a pre-push hook that runs make check
//
// With DOCK_HEAVY_LOCK set it holds that lock while it runs, and
// `check lock CMD...` runs a command under it (lock.go). `check renumber`
// and `check sync-main` are scripts/dev/renumber and scripts/dev/sync-main
// (renumber.go, syncmain.go); `check adr-index` writes the ADR index
// (adrindex.go).
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "lock":
			os.Exit(lockCommand(os.Args[2:]))
		case "hooks":
			if err := installHook(mustRoot()); err != nil {
				fmt.Fprintln(os.Stderr, "FAIL: hooks:", err)
				os.Exit(1)
			}
			return
		case "adr-index":
			if _, err := writeADRIndex(filepath.Join(mustRoot(), adrDir)); err != nil {
				fmt.Fprintln(os.Stderr, "FAIL: adr-index:", err)
				os.Exit(1)
			}
			return
		case "renumber":
			os.Exit(renumberCommand(os.Args[2:]))
		case "sync-main":
			os.Exit(syncMainCommand(os.Args[2:]))
		case "go-reads":
			if err := printGoReads(mustRoot()); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			return
		}
	}
	var o options
	flag.BoolVar(&o.full, "full", false, "check everything, whatever changed")
	flag.StringVar(&o.base, "base", "", "compare with this revision instead of the merge base with origin/main")
	flag.BoolVar(&o.staticOnly, "static-only", false, "run only the static checks (lint, vet, scripts/ci)")
	flag.Parse()
	os.Exit(run(o))
}

// options are check's flags.
type options struct {
	full       bool
	base       string
	staticOnly bool
}

// mustRoot returns the repository's top directory, or exits.
func mustRoot() string {
	root, err := git(".", "rev-parse", "--show-toplevel")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	return root
}

// run checks the change (or everything) and returns the exit status.
func run(o options) int {
	root := mustRoot()
	release, err := heavyLock(os.Getenv(lockEnv), os.Stdout)
	if err != nil {
		fmt.Println("FAIL:", err)
		return 1
	}
	defer release()
	// What check runs must not wait for the lock check holds.
	_ = os.Unsetenv(lockEnv)

	if err := os.Chdir(root); err != nil {
		fmt.Println("FAIL:", err)
		return 1
	}

	start := time.Now()
	c := &checker{installed: map[string]bool{}}
	var ch change
	if !o.full {
		if ch, err = findChange(root, o.base); err != nil {
			fmt.Println("FAIL:", err)
			return 1
		}
		if len(ch.files) == 0 {
			fmt.Printf("ok: nothing changed against %s\n", ch.label)
			return 0
		}
		fmt.Printf("%s changed against %s\n", count(ch.files, "file"), ch.label)
	}
	g, err := loadGraph(root, root)
	if err != nil {
		fmt.Println("FAIL:", err)
		return 1
	}
	p := fullPlan()
	if o.full {
		// no-binaries.sh still checks the branch and the uncommitted files,
		// when there is a base to compare with (a shallow CI clone has
		// none; CI runs it on its own).
		base, label, err := resolveBase(root, o.base)
		switch {
		case err == nil:
			p.base, p.main = base, label
		case o.base != "":
			fmt.Println("FAIL:", err)
			return 1
		}
	} else {
		p = changePlan(ch, g)
	}
	if o.staticOnly {
		c.static(p)
	} else {
		rewrote := c.format(p)
		rewrote = append(rewrote, c.generate(p, g)...)
		if len(rewrote) > 0 && !o.full {
			// What format and generate rewrote (sqlc's code for a query
			// edit, files a new Biome setting reformats) is part of the
			// change: lint and test it and what imports it.
			if ch, err = ch.with(root, rewrote); err != nil {
				fmt.Println("FAIL:", err)
				return 1
			}
			p = changePlan(ch, g)
		}
		c.static(p)
		c.test(p)
	}
	took := time.Since(start).Round(100 * time.Millisecond)
	if len(c.failed) > 0 {
		fmt.Printf("FAIL: %s (%s)\n", strings.Join(c.failed, ", "), took)
		return 1
	}
	fmt.Printf("ok: all checks passed (%s)\n", took)
	return 0
}

// plan is what to check. A nil list of Go directories means all of them.
type plan struct {
	full bool
	base string // the commit compared with, for no-binaries.sh; empty when there is none
	main string // main's tip (origin/main, or BASE), for numbering.sh; empty when there is none

	files     []string // changed files
	goFiles   []string // changed Go files that exist, to format
	lintDirs  []string // packages to lint
	testDirs  []string // packages to vet and test
	goCode    bool
	web, site bool
	caddy     bool // cmd/dock-caddy, its own module
	analytics bool // cmd/dock-analytics, its own module (CGO)
}

// fullPlan checks everything.
func fullPlan() plan {
	return plan{full: true, goCode: true, web: true, site: true, caddy: true, analytics: true}
}

// changePlan checks what ch touches: the changed packages are linted, and
// they and their importers vetted and tested.
func changePlan(ch change, g *graph) plan {
	p := plan{base: ch.base, main: ch.label, files: ch.files, goCode: ch.goCode, web: ch.web, site: ch.site}
	for _, f := range ch.files {
		switch {
		case strings.HasPrefix(f, "cmd/dock-caddy/"):
			p.caddy = true
		case strings.HasPrefix(f, "cmd/dock-analytics/"), strings.HasPrefix(f, "internal/analytics/"):
			p.analytics = true
		}
		if strings.HasSuffix(f, ".go") && !strings.HasPrefix(f, "third_party/") && exists(f) {
			p.goFiles = append(p.goFiles, f)
		}
	}
	dirs, all := g.changedPackages(ch.files)
	if all || slices.Contains(ch.files, ".golangci.yml") {
		return p // nil lintDirs and testDirs: all packages
	}
	p.lintDirs = dirs
	p.testDirs = g.affected(dirs)
	if !slices.Contains(p.testDirs, "scripts/ci/checks") {
		// The tree-wide checks (TestEvery*) read Go, the UI's source and
		// docs/performance.md: any change can break one.
		p.testDirs = append(p.testDirs, "scripts/ci/checks")
	}
	if len(p.lintDirs) == 0 {
		p.lintDirs = []string{}
	}
	return p
}

// touched reports whether the change includes a file under one of prefixes
// (a directory ending in /, or a whole path).
func (p plan) touched(prefixes ...string) bool {
	if p.full {
		return true
	}
	for _, f := range p.files {
		for _, pre := range prefixes {
			if f == pre || strings.HasSuffix(pre, "/") && strings.HasPrefix(f, pre) {
				return true
			}
		}
	}
	return false
}

// pkgArgs returns go command package patterns for dirs, or ./... for nil.
func pkgArgs(dirs []string) []string {
	if dirs == nil {
		return []string{"./..."}
	}
	args := make([]string, len(dirs))
	for i, d := range dirs {
		args[i] = "./" + d
	}
	return args
}

// format runs the formatters on what changed.
func (c *checker) format(p plan) []string {
	if len(p.goFiles) == 0 && !p.full && !p.web && !p.site {
		return nil
	}
	var files []string
	c.step("format", func(l *bytes.Buffer) (string, error) {
		before := c.dirty()
		if p.full || len(p.goFiles) > 0 {
			lint, err := golangciLint()
			if err != nil {
				return "", err
			}
			if err := c.cmd(l, ".", append(lint, append([]string{"fmt"}, p.goFiles...)...)...); err != nil {
				return "", err
			}
		}
		// Biome's format also applies its safe fixes; what it can't fix
		// fails pnpm check below, so its exit status is left to that.
		for _, dir := range c.nodeDirs(p) {
			if err := c.pnpm(l, dir, "format"); err != nil && !isExit(err) {
				return "", err
			}
		}
		files = slices.Sorted(maps.Keys(rewrittenSet(before, c.dirty())))
		return describeRewritten(files), nil
	})
	return files
}

// openapiStale reports whether the change can alter web/openapi.json: Go
// code internal/api links, or a module go.mod replaces with a local
// directory (Huma, which writes the spec).
func openapiStale(p plan, g *graph) bool {
	if p.full {
		return true
	}
	apiDeps := g.deps("internal/api")
	for _, f := range p.files {
		if !strings.HasSuffix(f, ".go") || strings.HasSuffix(f, "_test.go") {
			continue
		}
		if apiDeps[path.Dir(f)] || slices.ContainsFunc(g.replaced, func(r string) bool { return strings.HasPrefix(f, r+"/") }) {
			return true
		}
	}
	return false
}

// generate regenerates what the change makes stale and returns the files
// it rewrote.
func (c *checker) generate(p plan, g *graph) []string {
	sqlc := p.touched("internal/store/queries/", "internal/store/migrations/", "internal/store/sqlc.yaml")
	openapi := openapiStale(p, g)
	schema := p.touched("web/openapi.json", "web/src/api/schema.d.ts")
	recorder := p.touched("web/src/recorder/", "web/vite.recorder.config.ts", "web/pnpm-lock.yaml", "web/package.json")
	featuremap := p.web
	adrIndex := p.touched(adrDir + "/")
	if !sqlc && !openapi && !schema && !recorder && !featuremap && !adrIndex {
		return nil
	}
	var files []string
	c.step("generate", func(l *bytes.Buffer) (string, error) {
		before := c.dirty()
		if sqlc {
			tool, err := sqlcTool()
			if err != nil {
				return "", err
			}
			if err := c.cmd(l, "internal/store", append(tool, "generate")...); err != nil {
				return "", err
			}
		}
		if openapi {
			if err := c.cmd(l, ".", "go", "run", "./cmd/dock", "openapi", "-o", "web/openapi.json"); err != nil {
				return "", err
			}
			if _, changed := rewrittenSet(before, c.dirty())["web/openapi.json"]; changed {
				schema = true
			}
		}
		if adrIndex {
			if _, err := writeADRIndex(adrDir); err != nil {
				return "", err
			}
		}
		for _, gen := range []struct {
			run    bool
			script string
		}{{schema, "gen:api"}, {recorder, "build:recorder"}, {featuremap, "gen:featuremap"}} {
			if !gen.run {
				continue
			}
			if err := c.pnpm(l, "web", gen.script); err != nil {
				return "", err
			}
		}
		files = slices.Sorted(maps.Keys(rewrittenSet(before, c.dirty())))
		if len(files) > 0 {
			return describeRewritten(files), nil
		}
		return "up to date", nil
	})
	return files
}

// static runs the linters and the scripts/ci checks.
func (c *checker) static(p plan) {
	if p.goCode && (p.lintDirs == nil || len(p.lintDirs) > 0) {
		c.step("lint", func(l *bytes.Buffer) (string, error) {
			lint, err := golangciLint()
			if err != nil {
				return "", err
			}
			return count(p.lintDirs, "package"), c.cmd(l, ".", append(lint, append([]string{"run"}, pkgArgs(p.lintDirs)...)...)...)
		})
	}
	if p.goCode && (p.testDirs == nil || len(p.testDirs) > 0) {
		// With the integration tests, which go test leaves out (they need
		// Docker): vet still compiles them against the change.
		c.step("vet", func(l *bytes.Buffer) (string, error) {
			return count(p.testDirs, "package"), c.cmd(l, ".", append([]string{"go", "vet", "-tags", "integration"}, pkgArgs(p.testDirs)...)...)
		})
	}
	if p.full {
		// People build and test on Macs too, where syscall types differ
		// (Statfs_t.Bsize is a uint32): Linux CI alone missed that.
		c.step("vet macos", func(l *bytes.Buffer) (string, error) {
			return "", c.cmd(l, ".", "env", "GOOS=darwin", "GOARCH=arm64", "go", "vet", "./...")
		})
	}
	c.step("ci scripts", func(l *bytes.Buffer) (string, error) {
		scripts := [][]string{
			{"scripts/ci/suppressions.sh"},
			{"scripts/ci/no-adr-refs.sh"},
			{"scripts/ci/no-binaries_test.sh"},
			{"scripts/ci/numbering_test.sh"},
		}
		if p.base != "" {
			scripts = append(scripts, []string{"scripts/ci/no-binaries.sh", p.base})
		}
		if p.main != "" {
			// Against main's tip, not the merge base: what collides is
			// what main took since the branch started.
			scripts = append(scripts, []string{"scripts/ci/numbering.sh", p.main})
		}
		if p.goCode {
			scripts = append(scripts, []string{"scripts/ci/changes_test.sh"}, []string{"make", "--no-print-directory", "analytics-deps"})
		}
		var failed []error
		for _, s := range scripts {
			if err := c.cmd(l, ".", s...); err != nil {
				failed = append(failed, fmt.Errorf("%s: %w", s[0], err))
			}
		}
		return "", errors.Join(failed...)
	})
	if p.caddy {
		c.step("lint caddy", func(l *bytes.Buffer) (string, error) {
			lint, err := golangciLint()
			if err != nil {
				return "", err
			}
			if err := c.cmd(l, "cmd/dock-caddy", append(lint, "run", "./...")...); err != nil {
				return "", err
			}
			return "", c.cmd(l, "cmd/dock-caddy", "go", "vet", "./...")
		})
	}
}

// test runs the tests the change can affect.
func (c *checker) test(p plan) {
	if p.testDirs == nil || len(p.testDirs) > 0 {
		c.step("test", func(l *bytes.Buffer) (string, error) {
			return count(p.testDirs, "package"), c.cmd(l, ".", append([]string{"go", "test"}, pkgArgs(p.testDirs)...)...)
		})
	}
	if p.caddy {
		c.step("test caddy", func(l *bytes.Buffer) (string, error) {
			return "", c.cmd(l, "cmd/dock-caddy", "go", "test", "./...")
		})
	}
	if p.analytics {
		c.step("analytics", func(l *bytes.Buffer) (string, error) {
			lint, err := golangciLint()
			if err != nil {
				return "", err
			}
			dir := "cmd/dock-analytics"
			for _, args := range [][]string{append(lint, "run", "./..."), {"go", "vet", "./..."}, {"go", "test", "./..."}} {
				if err := c.cmd(l, dir, args...); err != nil {
					return "", err
				}
			}
			return "", nil
		})
	}
	for _, dir := range c.nodeDirs(p) {
		c.step(dir, func(l *bytes.Buffer) (string, error) {
			return "pnpm check", c.pnpm(l, dir, "check")
		})
	}
}

// nodeDirs returns the pnpm projects the plan reaches.
func (c *checker) nodeDirs(p plan) []string {
	var dirs []string
	if p.web {
		dirs = append(dirs, "web")
	}
	if p.site {
		dirs = append(dirs, "site")
	}
	return dirs
}

// count describes how many dirs a step covers: "3 packages", or "all
// packages" for nil.
func count(dirs []string, noun string) string {
	switch {
	case dirs == nil:
		return "all " + noun + "s"
	case len(dirs) == 1:
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", len(dirs), noun)
}

// exists reports whether a repository path exists in the working tree.
func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// isExit reports whether err is a command's non-zero exit, as opposed to
// one that couldn't start.
func isExit(err error) bool {
	_, ok := errors.AsType[*exec.ExitError](err)
	return ok
}
