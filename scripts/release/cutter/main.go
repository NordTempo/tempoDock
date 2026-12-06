// Command cutter is scripts/release/cut: it cuts a release of Tempo Dock
// in two runs, asking nothing on the way and refusing unless every check
// passes.
//
//	scripts/release/cut [--version vX.Y.Z] [--sha SHA] [--dry-run]
//	scripts/release/cut --version vX.Y.Z --sha SHA --notes FILE [--dry-run]
//
// The first run fetches every tag (other sessions release too), picks the
// commit (main's newest whose ci run on main passed, by
// scripts/release/wait-for-ci.sh) and the version (a feat since the last
// tag bumps the minor version, fixes alone the patch), and drafts the
// notes from the commits' pull requests into a file. It prints the file
// and the command for the second run.
//
// The second run, with the notes rewritten as prose, tags the commit,
// pushes the tag and checks it with ls-remote (GitHub's ruleset prints
// "creations being restricted" while the admin bypass lets the tag
// through), waits for release.yml, applies the notes and checks the
// release against scripts/release/assets. A failed release.yml run gets
// no notes: re-run its failed jobs. A run interrupted or failed after the
// push is run again with the same flags: a tag already on the commit is
// taken as pushed. Drafts live in the user's cache, one per version and
// commit; the repository is origin's.
//
// --dry-run makes every check and changes nothing on GitHub.
package main

import (
	"bytes"
	"cmp"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

type options struct {
	version, sha, notes string
	dryRun              bool
}

// cutter is a cut's view of the world: git in the checkout, gh, and
// whether main's ci passed for a commit. Tests replace gh and ciPassed.
type cutter struct {
	out  io.Writer
	repo string // owner/name on GitHub
	git  func(args ...string) (string, error)
	gh   func(args ...string) (string, error)
	// ciPassed says why ci hasn't passed on main for sha, nil when it has;
	// the string is its one-line report either way.
	ciPassed func(sha string) (string, error)
	sleep    func(time.Duration)
	failures int
}

// printf writes to the run's output; a failed write has nowhere to go.
func (c *cutter) printf(format string, a ...any) { _, _ = fmt.Fprintf(c.out, format, a...) }

func (c *cutter) ok(format string, a ...any) { c.printf("ok: "+format+"\n", a...) }

func (c *cutter) fail(format string, a ...any) {
	c.failures++
	c.printf("FAIL: "+format+"\n", a...)
}

func main() {
	var o options
	flag.StringVar(&o.version, "version", "", "version to release, vX.Y.Z (default: from the commits since the last tag)")
	flag.StringVar(&o.sha, "sha", "", "commit on main to release (default: main's newest whose ci passed)")
	flag.StringVar(&o.notes, "notes", "", "the release notes, rewritten from the draft; without it the run stops after the draft")
	flag.BoolVar(&o.dryRun, "dry-run", false, "check everything and change nothing on GitHub")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: scripts/release/cut [--version vX.Y.Z] [--sha SHA] [--notes FILE] [--dry-run]")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() > 0 {
		flag.Usage()
		os.Exit(2)
	}
	root, err := run("", "git", "rev-parse", "--show-toplevel")
	if err != nil {
		fmt.Fprintln(os.Stderr, "FAIL: run it in Dock's checkout:", err)
		os.Exit(1)
	}
	c := &cutter{
		out:   os.Stdout,
		git:   func(args ...string) (string, error) { return run(root, "git", args...) },
		gh:    func(args ...string) (string, error) { return run(root, "gh", args...) },
		sleep: time.Sleep,
	}
	// The repository is origin's: the tag goes there, so the workflow,
	// the release and its notes are looked for there too.
	url, err := c.git("remote", "get-url", "origin")
	if c.repo = githubRepo(url); err != nil || c.repo == "" {
		fmt.Fprintf(os.Stderr, "FAIL: origin (%s) isn't a GitHub repository\n", url)
		os.Exit(1)
	}
	// The tag goes to origin's push URLs: each must be the same repository.
	push, err := c.git("remote", "get-url", "--push", "--all", "origin")
	for u := range strings.SplitSeq(push, "\n") {
		if err != nil || githubRepo(u) != c.repo {
			fmt.Fprintf(os.Stderr, "FAIL: origin fetches from %s but pushes to %s\n", c.repo, u)
			os.Exit(1)
		}
	}
	if env := os.Getenv("GITHUB_REPOSITORY"); env != "" && env != c.repo {
		fmt.Fprintf(os.Stderr, "FAIL: GITHUB_REPOSITORY is %s but origin is %s\n", env, c.repo)
		os.Exit(1)
	}
	c.ciPassed = func(sha string) (string, error) {
		cmd := exec.Command(filepath.Join(root, "scripts/release/wait-for-ci.sh"), sha, "0")
		cmd.Env = append(os.Environ(), "GITHUB_REPOSITORY="+c.repo)
		out, err := cmd.CombinedOutput()
		// Its first sentence; the rest speaks to the workflow it gates.
		line, _, _ := strings.Cut(strings.TrimPrefix(string(out), "::error::"), "\n")
		line, _, _ = strings.Cut(line, ". ")
		return line, err
	}
	if err := c.cut(o); err != nil {
		c.fail("%v", err)
	}
	if c.failures > 0 {
		os.Exit(1)
	}
}

var shellSafeRE = regexp.MustCompile(`^[\w@%+=:,./-]+$`)

// shellQuote quotes s for a POSIX shell when it needs it.
func shellQuote(s string) string {
	if shellSafeRE.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

var githubRE = regexp.MustCompile(`^(?:https://github\.com/|git@github\.com:|ssh://git@github\.com/)([\w.-]+/[\w.-]+?)(?:\.git)?/?$`)

// githubRepo reads owner/name from a GitHub remote URL; "" for another.
func githubRepo(url string) string {
	if m := githubRE.FindStringSubmatch(url); m != nil {
		return m[1]
	}
	return ""
}

// run runs name with args in dir and returns its trimmed stdout; the
// error carries stderr.
func run(dir, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return strings.TrimSpace(string(out)), fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(string(out)), nil
}

// cut runs every check, then drafts the notes or, with o.notes, publishes.
// A failed check is its error; failures after the push are counted in
// c.failures, so each is reported and the rest still run.
func (c *cutter) cut(o options) error {
	if _, err := c.git("fetch", "--quiet", "--force", "--tags", "origin", "+refs/heads/main:refs/remotes/origin/main"); err != nil {
		return err
	}
	// The remote's tags, not the checkout's: a tag left behind by a failed
	// push must not count.
	refs, err := c.git("ls-remote", "--tags", "origin")
	if err != nil {
		return err
	}
	tagged := remoteTags(refs)
	// A tag for the wanted version on the wanted commit is a cut that got
	// as far as the push: it goes on from there.
	var want version
	resumeSHA := ""
	if o.version != "" {
		var ok bool
		if want, ok = parseVersion(o.version); !ok {
			return fmt.Errorf("--version %q isn't a release version like v0.81.0", o.version)
		}
		resumeSHA = tagged[o.version]
	}
	// A resumed release counts from the release before it, whatever was
	// released since.
	var names []string
	for n := range tagged {
		if v, ok := parseVersion(n); ok && (resumeSHA == "" || v.compare(want) < 0) {
			names = append(names, n)
		}
	}
	tags := releaseTags(names)
	if len(tags) == 0 {
		return errors.New("no release tags on origin")
	}
	last := tags[0]
	shown := make([]string, 0, 3)
	all := releaseTags(slices.Collect(maps.Keys(tagged)))
	for _, t := range all[:min(3, len(all))] {
		shown = append(shown, t.String())
	}
	c.ok("newest tags on origin: %s", strings.Join(shown, ", "))

	sha, err := c.pickSHA(o, last)
	if err != nil {
		return err
	}
	if resumeSHA != "" && resumeSHA != sha {
		return fmt.Errorf("%s exists, on %.9s, not %.9s: pick another version", o.version, resumeSHA, sha)
	}

	// Subject and body: a BREAKING CHANGE footer counts as a "!".
	log, err := c.git("log", "--format=%s%x1f%b%x1e", last.String()+".."+sha)
	if err != nil {
		return err
	}
	var commits []commit
	for rec := range strings.SplitSeq(log, "\x1e") {
		if subject, body, _ := strings.Cut(strings.TrimSpace(rec), "\x1f"); subject != "" {
			commits = append(commits, parseCommit(subject, body))
		}
	}
	if len(commits) == 0 {
		return fmt.Errorf("nothing to release: %.9s has no commits since %s", sha, last)
	}
	next := nextVersion(last, commits)
	v := next
	if o.version != "" {
		if want.compare(last) <= 0 {
			return fmt.Errorf("%s isn't newer than %s", want, last)
		}
		if want.compare(next) < 0 {
			c.printf("note: the commits since %s make %s; releasing %s as asked\n", last, next, want)
		}
		v = want
	}
	c.ok("%d commits since %s (%s): %s", len(commits), last, countTypes(commits), v)

	assets, err := c.assets(sha, v)
	if err != nil {
		return err
	}

	if o.notes == "" {
		// Per user and per commit: a draft is never another's, or another
		// commit's.
		cache, err := os.UserCacheDir()
		if err != nil {
			return err
		}
		path := filepath.Join(cache, "dock-release", fmt.Sprintf("notes-%s-%.9s.md", v, sha))
		if err := c.writeDraft(path, v, last, sha, commits); err != nil {
			return err
		}
		c.printf("next: rewrite the notes, then\n  scripts/release/cut --version %s --sha %s --notes %s\n", v, sha, shellQuote(path))
		return nil
	}
	notes, err := os.ReadFile(o.notes)
	switch {
	case err != nil:
		return err
	case len(bytes.TrimSpace(notes)) == 0:
		return fmt.Errorf("%s is empty", o.notes)
	case bytes.Contains(notes, []byte(placeholder)):
		return fmt.Errorf("%s still has its %s line: replace it with prose", o.notes, placeholder)
	}
	c.ok("notes: %s", o.notes)
	// gh gets these checked bytes, whatever happens to the file meanwhile.
	snapshot, err := os.CreateTemp("", "dock-release-notes-*.md")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(snapshot.Name()) }()
	if _, err := snapshot.Write(notes); err != nil {
		return err
	}
	if err := snapshot.Close(); err != nil {
		return err
	}
	// gh runs in the checkout's root; a relative TMPDIR would point it elsewhere.
	snapshotPath, err := filepath.Abs(snapshot.Name())
	if err != nil {
		return err
	}

	if o.dryRun {
		if resumeSHA != "" {
			c.printf("would go on from the push of %s, already on %.9s\n", v, sha)
			// Read-only: what a resumed run would find.
			c.verify(v, assets)
		} else {
			c.printf("would tag %s on %.9s and push it\n", v, sha)
		}
		c.printf("would wait for release.yml, apply %s and check the release's %d assets\n", o.notes, len(assets))
		return nil
	}
	if resumeSHA == "" {
		if err := c.pushTag(v, sha); err != nil {
			return err
		}
	} else {
		c.ok("%s is on origin at %.9s already: going on from the push", v, sha)
	}
	c.publish(v, snapshotPath, assets)
	if c.failures == 0 {
		c.printf("released %s: https://github.com/%s/releases/tag/%s\n", v, c.repo, v)
	}
	return nil
}

// remoteTags reads git ls-remote --tags into tag name -> commit, peeled
// for annotated tags.
func remoteTags(refs string) map[string]string {
	tags := map[string]string{}
	for line := range strings.SplitSeq(refs, "\n") {
		sha, ref, ok := strings.Cut(line, "\t")
		name, isTag := strings.CutPrefix(ref, "refs/tags/")
		if !ok || !isTag {
			continue
		}
		if peeled, ok := strings.CutSuffix(name, "^{}"); ok {
			tags[peeled] = sha
		} else if _, seen := tags[name]; !seen {
			tags[name] = sha
		}
	}
	return tags
}

// pickSHA is the commit to release: o.sha, which must be on main with ci
// passed there, or main's newest commit since last whose ci passed.
func (c *cutter) pickSHA(o options, last version) (string, error) {
	if o.sha != "" {
		sha, err := c.git("rev-parse", "--verify", o.sha+"^{commit}")
		if err != nil {
			return "", fmt.Errorf("--sha %s isn't a commit here", o.sha)
		}
		if _, err := c.git("merge-base", "--is-ancestor", sha, "origin/main"); err != nil {
			return "", fmt.Errorf("%.9s isn't on main", sha)
		}
		report, err := c.ciPassed(sha)
		if err != nil {
			return "", fmt.Errorf("%.9s: %s", sha, report)
		}
		c.ok("%s", report)
		return sha, nil
	}
	list, err := c.git("rev-list", "--first-parent", "--max-count=30", last.String()+"..origin/main")
	if err != nil {
		return "", err
	}
	for sha := range strings.SplitSeq(list, "\n") {
		if sha == "" {
			break
		}
		report, err := c.ciPassed(sha)
		if err == nil {
			c.ok("%s", report)
			return sha, nil
		}
		c.printf("skipped %.9s: %s\n", sha, report)
	}
	return "", fmt.Errorf("no commit on main since %s (newest 30) has passed ci", last)
}

// assets is the release's asset list: scripts/release/assets as of sha,
// with {version} filled in.
func (c *cutter) assets(sha string, v version) ([]string, error) {
	src, err := c.git("show", sha+":scripts/release/assets")
	if err != nil {
		// A commit from before the list (until a release has it): the
		// checkout's list.
		local, lerr := c.git("show", ":scripts/release/assets")
		if lerr != nil {
			return nil, fmt.Errorf("no scripts/release/assets at %.9s: %w", sha, err)
		}
		c.printf("note: %.9s predates scripts/release/assets; using the checkout's\n", sha)
		src = local
	}
	return parseAssets(src, v), nil
}

// parseAssets reads scripts/release/assets: a name per line, # comments.
func parseAssets(src string, v version) []string {
	var names []string
	for line := range strings.SplitSeq(src, "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "#") {
			names = append(names, strings.ReplaceAll(line, "{version}", v.String()))
		}
	}
	return names
}

// writeDraft writes the notes' draft to path, unless a draft there was
// rewritten already (it no longer has the placeholder): that one is kept.
func (c *cutter) writeDraft(path string, v, last version, sha string, commits []commit) error {
	if old, err := os.ReadFile(path); err == nil && !bytes.Contains(old, []byte(placeholder)) {
		c.ok("notes kept, already rewritten: %s", path)
		return nil
	}
	var up upgrade
	if added, err := c.git("diff", "--name-only", "--diff-filter=A", last.String(), sha, "--", "internal/store/migrations"); err == nil {
		up.migrations = migrationNumbers(strings.Split(added, "\n"))
	}
	const proto = "internal/node/remote/protocol.go"
	if src, err := c.git("show", sha+":"+proto); err == nil {
		up.protocol = protocolNumber(src)
	}
	if src, err := c.git("show", last.String()+":"+proto); err == nil {
		up.lastProtocol = protocolNumber(src)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path, []byte(draftNotes(v, last, commits, up)), 0o644); err != nil {
		return err
	}
	c.ok("notes drafted: %s (replace its %s line, rewrite the lists as prose)", path, placeholder)
	return nil
}

// missing returns the names in want that got lacks.
func missing(want, got []string) []string {
	return slices.DeleteFunc(slices.Clone(want), func(n string) bool { return slices.Contains(got, n) })
}

// countTypes says how many commits of each type there are: "3 feat, 1 fix".
func countTypes(commits []commit) string {
	counts := map[string]int{}
	var order []string
	for _, c := range commits {
		t := cmp.Or(c.typ, "other")
		if counts[t] == 0 {
			order = append(order, t)
		}
		counts[t]++
	}
	parts := make([]string, 0, len(order))
	for _, t := range order {
		parts = append(parts, fmt.Sprintf("%d %s", counts[t], t))
	}
	return strings.Join(parts, ", ")
}
