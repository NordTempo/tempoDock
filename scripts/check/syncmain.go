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
//     it can regenerate (sqlc's code, the OpenAPI spec, the UI's schema,
//     the feature map, the recorder) takes main's side, to be
//     regenerated, and one in the ADR index keeps the prose of the side
//     that changed it and regenerates the table;
//  2. stops on any other conflict with the list of files: resolve them,
//     git add them, and run it again to go on;
//  3. after the rebase, moves the branch's colliding numbers past main's
//     (renumber), regenerates, and commits what those two changed;
//  4. prints main's new commits that touch files the branch changes.

const upstream = "origin/main"

// generatedFiles are the generated files sync-main regenerates (make
// check's generate step), besides sqlc's code in internal/store. A
// conflict in any other file stops it, generated or not.
var generatedFiles = []string{
	"web/openapi.json",
	"web/src/api/schema.d.ts",
	"docs/feature-map.md",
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
		// Untracked files would feed the generators (an ADR's index row)
		// but stay out of the commit.
		if out, _ := git(root, "status", "--porcelain"); out != "" {
			return fmt.Errorf("uncommitted or untracked files: commit or remove them first (git status)")
		}
		if out, err := gitCombined(root, "fetch", "-q", "origin", "main"); err != nil {
			return fmt.Errorf("git fetch origin main: %w: %s", err, out)
		}
		before, err := git(root, "merge-base", "HEAD", upstream)
		if err != nil {
			return err
		}
		head, err := git(root, "rev-parse", "HEAD")
		if err != nil {
			return err
		}
		// The merge base before, and the branch's head, which git keeps as
		// the rebase's orig-head: a later rebase isn't this one.
		if err := os.WriteFile(state, []byte(before+"\n"+head+"\n"), 0o644); err != nil {
			return err
		}
		fmt.Printf("sync-main: rebasing onto %s\n", upstream)
		if out, err := gitCombined(root, "rebase", upstream); err != nil && !rebasing(root) {
			return fmt.Errorf("git rebase %s: %w: %s", upstream, err, out)
		}
	} else if !ownRebase(root, state) {
		return fmt.Errorf("a rebase sync-main didn't start is in progress: finish it (git rebase --continue) or abort it first")
	} else if out, _ := git(root, "ls-files", "--others", "--exclude-standard"); out != "" {
		// They would end up in the commit below.
		return fmt.Errorf("untracked files: git add the ones the resolution needs, remove the rest:\n%s", out)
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
	// sync-main starts and resumes with no untracked files, so any now are
	// what renumber and the generators wrote (a new query's sqlc file).
	if _, err := git(root, "add", "-A"); err != nil {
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

	saved, _ := os.ReadFile(state)
	_ = os.Remove(state)
	before, _, _ := strings.Cut(string(saved), "\n")
	return printMainCommits(root, before)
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
			if f == adrDir+"/README.md" {
				merged, err := mergeADRIndex(root)
				if err != nil {
					return err
				}
				if merged {
					fmt.Printf("sync-main: %s: merged the prose, regenerated the table\n", f)
				} else {
					real = append(real, f)
				}
				continue
			}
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

// generated reports whether f is a file sync-main regenerates: listed,
// or sqlc's code (its header on main's side or the branch's).
func generated(root, f string) bool {
	if slices.Contains(generatedFiles, f) {
		return true
	}
	if !strings.HasPrefix(f, "internal/store/") || !strings.HasSuffix(f, ".go") {
		return false
	}
	for _, stage := range []string{":2:", ":3:"} {
		head, _ := git(root, "show", stage+f)
		if first, _, _ := strings.Cut(head, "\n"); first == "// Code generated by sqlc. DO NOT EDIT." {
			return true
		}
	}
	return false
}

// mergeADRIndex resolves a conflict in the ADR index when the prose
// around the table merges: the side that changed it wins, and the table
// is generated from the records at this point of the rebase. Prose both
// sides changed is a real conflict, left in place.
func mergeADRIndex(root string) (bool, error) {
	const f, mark = adrDir + "/README.md", "\x00table\x00\n"
	prose := map[string]string{}
	for _, stage := range []string{"1", "2", "3"} {
		src, err := git(root, "show", ":"+stage+":"+f)
		if err != nil {
			return false, nil // added or deleted on one side
		}
		if prose[stage], err = replaceADRTable(src+"\n", mark); err != nil {
			return false, nil
		}
	}
	// A record in conflict can't be read: the index waits for it.
	if _, err := readADRs(filepath.Join(root, adrDir)); err != nil {
		return false, nil
	}
	merged := prose["2"]
	switch {
	case prose["3"] == prose["1"] || prose["3"] == prose["2"]:
	case prose["2"] == prose["1"]:
		merged = prose["3"]
	default:
		return false, nil
	}
	merged = strings.Replace(merged, mark, "| # | Decision | Status |\n", 1)
	if err := os.WriteFile(filepath.Join(root, f), []byte(merged), 0o644); err != nil {
		return false, err
	}
	if _, err := writeADRIndex(filepath.Join(root, adrDir)); err != nil {
		return false, err
	}
	_, err := git(root, "add", "--", f)
	return err == nil, err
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

// ownRebase reports whether the rebase in progress is the one sync-main
// started: its orig-head is the head sync-main saved.
func ownRebase(root, state string) bool {
	saved, err := os.ReadFile(state)
	if err != nil {
		return false
	}
	_, head, _ := strings.Cut(strings.TrimSpace(string(saved)), "\n")
	for _, d := range []string{"rebase-merge", "rebase-apply"} {
		p, err := gitPath(root, d+"/orig-head")
		if err != nil {
			continue
		}
		if orig, err := os.ReadFile(p); err == nil {
			return head != "" && strings.TrimSpace(string(orig)) == head
		}
	}
	return false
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
