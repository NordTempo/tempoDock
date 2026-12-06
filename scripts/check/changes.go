package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
)

// change is what the work in progress touches: the files that differ from
// the base (committed, staged, unstaged or untracked) and which parts of
// the repository they reach, as scripts/ci/changes.sh decides for CI.
type change struct {
	base              string // the commit the files are compared with
	label             string // how to name it: origin/main, or BASE
	files             []string
	goCode, web, site bool
}

// findChange compares the working tree with base, or by default with its
// merge base with origin/main (then upstream/main, then main).
func findChange(root, base string) (change, error) {
	base, label, err := resolveBase(root, base)
	if err != nil {
		return change{}, err
	}
	// -z: names as they are, not quoted ("caf\303\251.go").
	diff, err := gitNames(root, "diff", "-z", "--name-only", "--no-renames", base)
	if err != nil {
		return change{}, err
	}
	untracked, err := gitNames(root, "ls-files", "-z", "--others", "--exclude-standard")
	if err != nil {
		return change{}, err
	}
	files := slices.Concat(diff, untracked)
	slices.Sort(files)
	for _, f := range files {
		// changes.sh, as CI runs it, and git hash-object read names a line
		// each; no-binaries.sh refuses such a name too.
		if strings.ContainsAny(f, "\n\r") {
			return change{}, fmt.Errorf("%q: a file name with a line break; rename it", f)
		}
	}
	c := change{base: base, label: label, files: slices.Compact(files)}
	if len(c.files) == 0 {
		return c, nil
	}
	c.goCode, c.web, c.site, err = classify(root, c.files)
	return c, err
}

// with returns the change with files added (what format and generate
// rewrote), classified again.
func (c change) with(root string, files []string) (change, error) {
	c.files = slices.Compact(slices.Sorted(slices.Values(slices.Concat(c.files, files))))
	var err error
	c.goCode, c.web, c.site, err = classify(root, c.files)
	return c, err
}

// resolveBase returns the commit to compare with and how to name it:
// base when given, or else the merge base with origin/main (then
// upstream/main, then main).
func resolveBase(root, base string) (commit, label string, err error) {
	if base != "" {
		if _, err := git(root, "rev-parse", "--verify", "--quiet", base+"^{commit}"); err != nil {
			return "", "", fmt.Errorf("BASE=%s is not a commit", base)
		}
		return base, base, nil
	}
	for _, ref := range []string{"origin/main", "upstream/main", "main"} {
		if mb, err := git(root, "merge-base", "HEAD", ref); err == nil {
			return mb, ref, nil
		}
	}
	return "", "", errors.New("no origin/main to compare with: git fetch origin main, or pass BASE=<rev>; FULL=1 checks everything")
}

// classify runs scripts/ci/changes.sh on files: whether they reach Go,
// the UI and the landing page.
func classify(root string, files []string) (goCode, web, site bool, err error) {
	cmd := exec.Command("sh", "scripts/ci/changes.sh")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "CHANGES_FILES=-", "GITHUB_OUTPUT=/dev/stdout")
	cmd.Stdin = strings.NewReader(strings.Join(files, "\n") + "\n")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return false, false, false, fmt.Errorf("scripts/ci/changes.sh: %w: %s", err, stderr.String())
	}
	for _, l := range lines(string(out)) {
		k, v, _ := strings.Cut(l, "=")
		switch k {
		case "go":
			goCode = v == "true"
		case "web":
			web = v == "true"
		case "site":
			site = v == "true"
		}
	}
	return goCode, web, site, nil
}

// git runs a git command in dir and returns its trimmed output.
func git(dir string, args ...string) (string, error) {
	out, err := gitRaw(dir, args...)
	return strings.TrimSpace(out), err
}

// gitNames runs a git command that lists names with -z and returns them
// as they are (a name may start with a space or a line break).
func gitNames(dir string, args ...string) ([]string, error) {
	out, err := gitRaw(dir, args...)
	return nulFields(out), err
}

// gitRaw runs a git command in dir and returns its output.
func gitRaw(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return string(out), nil
}

// nulFields splits git's -z output into its names.
func nulFields(s string) []string {
	return slices.DeleteFunc(strings.Split(s, "\x00"), func(f string) bool { return f == "" })
}

// lines splits output into its non-empty lines.
func lines(s string) []string {
	return slices.DeleteFunc(strings.Split(s, "\n"), func(l string) bool { return l == "" })
}
