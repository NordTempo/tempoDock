package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// sync-main (scripts/dev/sync-main) rebases the branch onto origin/main
// and settles what a rebase between parallel branches usually stops on:
//
//  1. fetches main and rebases onto it; a conflict in a generated file
//     (sqlc's code, the OpenAPI spec, the UI's schema, the feature map,
//     the ADR index, the recorder) takes main's side, to be regenerated;
//  2. stops on any other conflict with the list of files: resolve them,
//     git add them, and run it again to go on;
//  3. after the rebase, moves the branch's colliding numbers past main's
//     (renumber), regenerates, and commits what those two changed;
//  4. prints main's new commits that touch files the branch changes.

const upstream = "origin/main"

// generatedFiles are generated files without a "Code generated ... DO NOT
// EDIT." header.
var generatedFiles = []string{
	"web/openapi.json",
	"web/src/api/schema.d.ts",
	"docs/feature-map.md",
	adrDir + "/README.md",
	"internal/analytics/ingest/recorder/r.js",
}

// syncMainCommand runs `check sync-main`.
func syncMainCommand(args []string) int {
	if len(args) > 0 {
		fmt.Fprintln(os.Stderr, "usage: scripts/dev/sync-main (again after resolving a conflict it stopped on)")
		return 2
	}
	root := mustRoot()
	if err := os.Chdir(root); err != nil {
		fmt.Fprintln(os.Stderr, "sync-main:", err)
		return 1
	}
	if err := syncMain(root); err != nil {
		if !errors.As(err, new(errStopped)) {
			fmt.Fprintln(os.Stderr, "sync-main:", err)
		}
		return 1
	}
	return 0
}

// errStopped is a conflict left for the person or agent to resolve; its
// message is already printed.
type errStopped struct{}

func (errStopped) Error() string { return "stopped on conflicts" }

func syncMain(root string) error {
	state, err := gitPath(root, "dock-sync-main")
	if err != nil {
		return err
	}
	if !rebasing(root) {
		if out, _ := git(root, "status", "--porcelain", "--untracked-files=no"); out != "" {
			return fmt.Errorf("uncommitted changes: commit them first")
		}
		if out, err := gitCombined(root, "fetch", "-q", "origin", "main"); err != nil {
			return fmt.Errorf("git fetch origin main: %w: %s", err, out)
		}
		before, err := git(root, "merge-base", "HEAD", upstream)
		if err != nil {
			return err
		}
		if err := os.WriteFile(state, []byte(before+"\n"), 0o644); err != nil {
			return err
		}
		fmt.Printf("sync-main: rebasing onto %s\n", upstream)
		if out, err := gitCombined(root, "rebase", upstream); err != nil && !rebasing(root) {
			return fmt.Errorf("git rebase %s: %w: %s", upstream, err, out)
		}
	} else {
		fmt.Println("sync-main: going on with the rebase")
	}
	if err := settleRebase(root); err != nil {
		return err
	}

	changed, err := renumber(root, upstream, os.Stdout)
	if err != nil {
		return err
	}
	ch, err := findChange(root, "")
	if err != nil {
		return err
	}
	g, err := loadGraph(root, root)
	if err != nil {
		return err
	}
	c := &checker{installed: map[string]bool{}}
	if len(ch.files) > 0 {
		c.generate(changePlan(ch, g), g)
	}
	if len(c.failed) > 0 {
		return fmt.Errorf("regenerating failed; fix it, then commit")
	}
	if _, err := git(root, "add", "-u"); err != nil {
		return err
	}
	if _, err := git(root, "diff", "--cached", "--quiet"); err != nil {
		msg := "chore: regenerate after syncing with main"
		if changed {
			msg = "chore: renumber and regenerate after syncing with main"
		}
		if out, err := gitCombined(root, "commit", "-q", "-m", msg); err != nil {
			return fmt.Errorf("git commit: %w: %s", err, out)
		}
		fmt.Println("sync-main: committed " + msg)
	}

	before, _ := os.ReadFile(state)
	_ = os.Remove(state)
	return printMainCommits(root, strings.TrimSpace(string(before)))
}

// settleRebase takes main's side of generated files in each conflict and
// goes on, until the rebase is done or stops on a real conflict.
func settleRebase(root string) error {
	for rebasing(root) {
		unmerged, err := gitNames(root, "diff", "-z", "--name-only", "--diff-filter=U")
		if err != nil {
			return err
		}
		var real []string
		for _, f := range unmerged {
			if !generated(root, f) {
				real = append(real, f)
				continue
			}
			if err := takeMain(root, f); err != nil {
				return err
			}
			fmt.Printf("sync-main: %s: took main's side, regenerated below\n", f)
		}
		if len(real) > 0 {
			subject, _ := git(root, "log", "-1", "--format=%h %s", "REBASE_HEAD")
			fmt.Printf("sync-main: stopped on %s; resolve these, git add them, then run scripts/dev/sync-main again:\n", subject)
			for _, f := range real {
				fmt.Println("  " + f)
			}
			return errStopped{}
		}
		args := []string{"-c", "core.editor=true", "rebase", "--continue"}
		if _, err := git(root, "diff", "--cached", "--quiet"); err == nil {
			// Only generated changes, now main's: the commit is empty.
			args = []string{"rebase", "--skip"}
		}
		out, err := gitCombined(root, args...)
		if err != nil && rebasing(root) {
			if u, _ := gitNames(root, "diff", "-z", "--name-only", "--diff-filter=U"); len(u) == 0 {
				return fmt.Errorf("git rebase stopped: %s", out)
			}
		} else if err != nil {
			return fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, out)
		}
	}
	return nil
}

// generated reports whether f is a generated file: listed, or headed by
// Go's "Code generated ... DO NOT EDIT." on main's side or the branch's.
func generated(root, f string) bool {
	if slices.Contains(generatedFiles, f) {
		return true
	}
	for _, stage := range []string{":2:", ":3:"} {
		head, _ := git(root, "show", stage+f)
		first, _, _ := strings.Cut(head, "\n")
		if strings.HasPrefix(first, "// Code generated ") && strings.HasSuffix(first, "DO NOT EDIT.") {
			return true
		}
	}
	return false
}

// takeMain resolves f's conflict with main's side: during a rebase, ours
// is main with the branch's commits replayed so far.
func takeMain(root, f string) error {
	if _, err := git(root, "cat-file", "-e", ":2:"+f); err != nil {
		_, err := git(root, "rm", "-q", "--", f)
		return err
	}
	if _, err := git(root, "checkout", "--ours", "--", f); err != nil {
		return err
	}
	_, err := git(root, "add", "--", f)
	return err
}

// rebasing reports whether a rebase is in progress.
func rebasing(root string) bool {
	for _, d := range []string{"rebase-merge", "rebase-apply"} {
		if p, err := gitPath(root, d); err == nil && exists(p) {
			return true
		}
	}
	return false
}

// printMainCommits prints, one line each, main's commits since before
// (the merge base before the sync) that touch files the branch changes.
func printMainCommits(root, before string) error {
	if before == "" {
		return nil
	}
	files, err := gitNames(root, "diff", "-z", "--name-only", upstream+"...HEAD")
	if err != nil || len(files) == 0 {
		return err
	}
	out, err := gitRaw(root, append([]string{"log", "--format=  %h %s", before + ".." + upstream, "--"}, files...)...)
	if err != nil {
		return err
	}
	if out = strings.TrimRight(out, "\n"); out == "" {
		fmt.Println("sync-main: done; main's new commits touch none of this branch's files")
		return nil
	}
	fmt.Println("sync-main: done; main's new commits that touch this branch's files:")
	fmt.Println(out)
	return nil
}

// gitPath returns the path of name in the git directory: relative to the
// root in a plain checkout, absolute in a worktree.
func gitPath(root, name string) (string, error) {
	p, err := git(root, "rev-parse", "--git-path", name)
	if err != nil || filepath.IsAbs(p) {
		return p, err
	}
	return filepath.Join(root, p), nil
}

// gitCombined runs git in dir and returns its stdout and stderr together.
func gitCombined(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}
