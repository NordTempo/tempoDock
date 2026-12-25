// Command check answers "is my change good?" in one run, for people and
// agents alike. Against the merge base with origin/main (committed,
// staged, unstaged and untracked files) it:
//
//  1. formats the changed Go files (gofmt, goimports) and, when the UI,
//     the site or the phone app changed, runs their pnpm format;
//  2. regenerates what the change makes stale: sqlc's code, the OpenAPI
//     spec, the UI's API client, the analytics recorder, the feature map,
//     the ADR index;
//  3. runs golangci-lint on the changed packages, go vet on them and
//     their importers, and the scripts/ci checks;
//  4. tests the changed packages and the packages that import them, the
//     tree-wide checks in scripts/ci/checks, the Caddy and analytics
//     modules when they changed, and pnpm check for the UI, the site and
//     the phone app.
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
// With DOCK_HEAVY_LOCK set it holds that lock for the Go tests, the heavy
// part (golangci-lint queues behind another run by itself), and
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

type options struct {
	full       bool
	base       string
	staticOnly bool
}

func mustRoot() string {
	root, err := git(".", "rev-parse", "--show-toplevel")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	return root
}

func run(o options) int {
	root := mustRoot()
	lock := os.Getenv(lockEnv)
	_ = os.Unsetenv(lockEnv)

	if err := os.Chdir(root); err != nil {
		fmt.Println("FAIL:", err)
		return 1
	}

	start := time.Now()
	c := &checker{installed: map[string]bool{}}
	var ch change
	var err error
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

			if ch, err = ch.with(root, rewrote); err != nil {
				fmt.Println("FAIL:", err)
				return 1
			}
			p = changePlan(ch, g)
		}
		c.static(p)
		c.node(p)
		release, err := heavyLock(lock, os.Stdout)
		if err != nil {
			fmt.Println("FAIL:", err)
			return 1
		}
		c.test(p)
		release()
	}
	took := time.Since(start).Round(100 * time.Millisecond)
	if len(c.failed) > 0 {
		fmt.Printf("FAIL: %s (%s)\n", strings.Join(c.failed, ", "), took)
		return 1
	}
	if !o.staticOnly {
		if o.full {
			ch, _ = findChange(root, o.base)
		}
		if s := realServers(ch.files); len(s) > 0 {
			fmt.Printf("next: real servers: this touches %s; run e2e/affected.sh and put its table in the pull request\n", strings.Join(s, " "))
		}
	}
	fmt.Printf("ok: all checks passed (%s)\n", took)
	return 0
}

// realServers are the e2e scenarios e2e/affected.sh runs for a change to
// files; none when it can't say.
func realServers(files []string) []string {
	cmd := exec.Command("e2e/affected.sh", "--list")
	cmd.Env = append(os.Environ(), "FILES=-")
	cmd.Stdin = strings.NewReader(strings.Join(files, "\n") + "\n")
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	return strings.Fields(string(out))
}

type plan struct {
	full bool
	base string
	main string

	files     []string
	goFiles   []string
	lintDirs  []string
	testDirs  []string
	goCode    bool
	web, site bool
	mobile    bool
	caddy     bool
	analytics bool
}

func fullPlan() plan {
	return plan{full: true, goCode: true, web: true, site: true, mobile: true, caddy: true, analytics: true}
}

func changePlan(ch change, g *graph) plan {
	p := plan{base: ch.base, main: ch.label, files: ch.files, goCode: ch.goCode, web: ch.web, site: ch.site, mobile: ch.mobile}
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
		return p
	}
	p.lintDirs = dirs
	p.testDirs = g.affected(dirs)
	if !slices.Contains(p.testDirs, "scripts/ci/checks") {

		p.testDirs = append(p.testDirs, "scripts/ci/checks")
	}
	if len(p.lintDirs) == 0 {
		p.lintDirs = []string{}
	}
	return p
}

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

func (c *checker) format(p plan) []string {
	if len(p.goFiles) == 0 && !p.full && !p.web && !p.site && !p.mobile {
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

func (c *checker) generate(p plan, g *graph) []string {
	sqlc := p.touched("internal/store/queries/", "internal/store/migrations/", "internal/store/sqlc.yaml")
	openapi := openapiStale(p, g)
	clispec := p.touched("internal/cli/", "web/cli.json")
	schema := p.touched("web/openapi.json", "web/src/api/schema.d.ts")
	recorder := p.touched("web/src/recorder/", "web/vite.recorder.config.ts", "web/pnpm-lock.yaml", "web/package.json")
	featuremap := p.web
	adrIndex := p.touched(adrDir + "/")
	if !sqlc && !openapi && !clispec && !schema && !recorder && !featuremap && !adrIndex {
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
		if clispec {
			if err := c.cmd(l, ".", "go", "run", "./cmd/dock", "cli-spec", "-o", "web/cli.json"); err != nil {
				return "", err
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

		c.step("vet", func(l *bytes.Buffer) (string, error) {
			return count(p.testDirs, "package"), c.cmd(l, ".", append([]string{"go", "vet", "-tags", "integration"}, pkgArgs(p.testDirs)...)...)
		})
	}
	if p.full {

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
			{"scripts/ci/pr-size_test.sh"},
		}
		if p.base != "" {
			scripts = append(scripts, []string{"scripts/ci/no-binaries.sh", p.base})
		}
		if p.main != "" {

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
	if p.base != "" {
		c.step("pr size", func(l *bytes.Buffer) (string, error) {
			cmd := exec.Command("sh", "scripts/ci/pr-size.sh", p.base)
			cmd.Env = append(os.Environ(), "GITHUB_EVENT_NAME=")
			cmd.Stderr = l
			out, err := cmd.Output()
			if err != nil {
				l.Write(out)
				return "", err
			}
			var report string
			for line := range strings.Lines(string(out)) {
				if r, ok := strings.CutPrefix(strings.TrimSpace(line), "pr size: "); ok {
					report = r
				}
				if strings.HasPrefix(line, "pr-size: over the limit") {
					report += "; over it, split the PR or add a '## Why one PR' section to its description"
				}
			}
			return report, nil
		})
	}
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
}

func (c *checker) node(p plan) {
	for _, dir := range c.nodeDirs(p) {
		c.step(dir, func(l *bytes.Buffer) (string, error) {
			return "pnpm check", c.pnpm(l, dir, "check")
		})
	}
}

func (c *checker) nodeDirs(p plan) []string {
	var dirs []string
	if p.web {
		dirs = append(dirs, "web")
	}
	if p.site {
		dirs = append(dirs, "site")
	}
	if p.mobile {
		dirs = append(dirs, "mobile")
	}
	return dirs
}

func count(dirs []string, noun string) string {
	switch {
	case dirs == nil:
		return "all " + noun + "s"
	case len(dirs) == 1:
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", len(dirs), noun)
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func isExit(err error) bool {
	_, ok := errors.AsType[*exec.ExitError](err)
	return ok
}
