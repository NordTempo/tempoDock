package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Tool versions, as CI installs them (.github/workflows/ci.yml). A copy on
// PATH is used when its version matches; otherwise go run builds this one.
const (
	golangciVersion = "2.15.0"
	sqlcVersion     = "1.31.1"
)

// tailLines is how much of a failing step's output check prints.
const tailLines = 40

// checker runs steps from the repository root, prints their results and
// keeps which failed.
type checker struct {
	failed    []string
	installed map[string]bool // pnpm projects whose node_modules are current
}

// step runs fn as the step called name and prints ok or FAIL, what fn
// says it covered and its time; a failure also gets the tail of fn's log.
func (c *checker) step(name string, fn func(l *bytes.Buffer) (string, error)) {
	var l bytes.Buffer
	start := time.Now()
	detail, err := fn(&l)
	took := time.Since(start).Round(100 * time.Millisecond).String()
	if detail != "" {
		took = detail + ", " + took
	}
	if err == nil {
		fmt.Printf("ok: %s (%s)\n", name, took)
		return
	}
	c.failed = append(c.failed, name)
	fmt.Printf("FAIL: %s (%s)\n", name, took)
	for _, line := range tail(l.String(), tailLines) {
		fmt.Println("    " + line)
	}
	if !isExit(err) {
		fmt.Println("    " + err.Error())
	}
}

// cmd runs args in dir (relative to the root) with its output in l.
func (c *checker) cmd(l *bytes.Buffer, dir string, args ...string) error {
	fmt.Fprintf(l, "$ %s\n", strings.Join(args, " "))
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir = dir
	cmd.Stdout, cmd.Stderr = l, l
	return cmd.Run()
}

// pnpm runs a package script in dir, installing its dependencies first
// when node_modules is missing or older than the lockfile.
func (c *checker) pnpm(l *bytes.Buffer, dir, script string) error {
	if _, err := exec.LookPath("pnpm"); err != nil {
		return errors.New("pnpm not found: install Node 24, then corepack enable pnpm")
	}
	if !c.installed[dir] {
		if stale(filepath.Join(dir, "node_modules/.modules.yaml"), filepath.Join(dir, "pnpm-lock.yaml"), filepath.Join(dir, "package.json")) {
			if err := c.cmd(l, dir, "pnpm", "install", "--frozen-lockfile"); err != nil {
				return err
			}
		}
		c.installed[dir] = true
	}
	return c.cmd(l, dir, "pnpm", "run", "--silent", script)
}

// stale reports whether out is missing or older than one of ins.
func stale(out string, ins ...string) bool {
	o, err := os.Stat(out)
	if err != nil {
		return true
	}
	for _, in := range ins {
		if i, err := os.Stat(in); err == nil && i.ModTime().After(o.ModTime()) {
			return true
		}
	}
	return false
}

// dirty returns the files that differ from the index or are untracked,
// with a hash of their content, so a step can tell which it rewrote.
func (c *checker) dirty() map[string]string {
	names, err := gitNames(".", "ls-files", "-z", "--modified", "--others", "--exclude-standard")
	if err != nil {
		return nil
	}
	// A name with a line break can't go through --stdin-paths; findChange
	// refuses those before any step runs.
	files := slices.DeleteFunc(names, func(f string) bool { return !exists(f) || strings.ContainsAny(f, "\n\r") })
	if len(files) == 0 {
		return nil
	}
	cmd := exec.Command("git", "hash-object", "--stdin-paths")
	cmd.Stdin = strings.NewReader(strings.Join(files, "\n") + "\n")
	hashes, err := cmd.Output()
	if err != nil {
		return nil
	}
	m := map[string]string{}
	for i, h := range lines(string(hashes)) {
		if i < len(files) {
			m[files[i]] = h
		}
	}
	return m
}

// rewrittenSet returns the files whose content differs between two dirty
// snapshots: changed or newly dirty, and dirty ones a step made match the
// index again.
func rewrittenSet(before, after map[string]string) map[string]bool {
	set := map[string]bool{}
	for f, h := range after {
		if before[f] != h {
			set[f] = true
		}
	}
	for f := range before {
		if _, ok := after[f]; !ok && exists(f) {
			set[f] = true
		}
	}
	return set
}

// describeRewritten lists the files a step rewrote, for its ok line.
func describeRewritten(files []string) string {
	switch {
	case len(files) == 0:
		return ""
	case len(files) > 5:
		return fmt.Sprintf("rewrote %s and %d more", strings.Join(files[:5], ", "), len(files)-5)
	}
	return "rewrote " + strings.Join(files, ", ")
}

// noise is output that says nothing about a failure: passing packages,
// packages without tests, passing tests run with -v.
var noise = regexp.MustCompile(`^(ok  \t|\?   \t|=== (RUN|PAUSE|CONT)|--- PASS|PASS$)`)

// tail returns the last n lines of out that aren't noise.
func tail(out string, n int) []string {
	var keep []string
	sc := bufio.NewScanner(strings.NewReader(out))
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		if line := sc.Text(); !noise.MatchString(line) {
			keep = append(keep, line)
		}
	}
	if len(keep) > n {
		keep = append([]string{fmt.Sprintf("... (%d lines before)", len(keep)-n)}, keep[len(keep)-n:]...)
	}
	return keep
}

// golangciLint returns the command for golangci-lint at CI's version.
func golangciLint() ([]string, error) {
	return tool("golangci-lint", "version", " "+golangciVersion+" ", "github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v"+golangciVersion)
}

// sqlcTool returns the command for sqlc at the version the generated
// code names.
func sqlcTool() ([]string, error) {
	return tool("sqlc", "version", "v"+sqlcVersion, "github.com/sqlc-dev/sqlc/cmd/sqlc@v"+sqlcVersion)
}

// tool returns name when the copy on PATH prints want for `name
// version`, or else go run of pkg (built once, then cached by Go).
func tool(name, versionArg, want, pkg string) ([]string, error) {
	if path, err := exec.LookPath(name); err == nil {
		if out, err := exec.Command(path, versionArg).Output(); err == nil && strings.Contains(string(out), want) {
			return []string{path}, nil
		}
	}
	return []string{"go", "run", pkg}, nil
}

// printGoReads lists the tracked files Go reads besides Go source, in
// every module of the repository: what packages embed, and what tests
// open by a path relative to their directory. A directory read stands as
// "DIR/any-file": a change to any file in it, a new one too, must count
// as Go. changes_test.sh checks that changes.sh counts each as Go.
func printGoReads(root string) error {
	mods, err := git(root, "ls-files", "*go.mod")
	if err != nil {
		return err
	}
	tracked, err := git(root, "ls-files")
	if err != nil {
		return err
	}
	files := lines(tracked)
	var reads []string
	for _, mod := range lines(mods) {
		g, err := loadGraph(root, filepath.Join(root, filepath.Dir(mod)))
		if err != nil {
			return err
		}
		for _, r := range g.reads {
			reads = append(reads, r...)
		}
	}
	slices.Sort(reads)
	var out []string
	for _, r := range slices.Compact(reads) {
		i, _ := slices.BinarySearch(files, r)
		for ; i < len(files); i++ {
			if files[i] == r {
				out = append(out, r)
				break
			}
			if strings.HasPrefix(files[i], r+"/") {
				out = append(out, r+"/any-file")
				break
			}
			if files[i] > r+"/\xff" {
				break
			}
		}
	}
	slices.Sort(out)
	for _, f := range slices.Compact(out) {
		fmt.Println(f)
	}
	return nil
}
