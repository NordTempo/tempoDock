package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestNextVersion(t *testing.T) {
	last := version{0, 80, 2}
	for _, tc := range []struct {
		subjects []string
		want     string
	}{
		{[]string{"fix(core): a (#1)", "docs: b (#2)"}, "v0.80.3"},
		{[]string{"fix(core): a (#1)", "feat(web): b (#2)"}, "v0.81.0"},
		{[]string{"feat: b"}, "v0.81.0"},
		{[]string{"fix(api)!: drop a field (#3)"}, "v0.81.0"}, // breaking while 0.x
		{[]string{"Merge branch 'x'", "chore: c"}, "v0.80.3"},
		{[]string{"feature: not a feat"}, "v0.80.3"},
	} {
		var commits []commit
		for _, s := range tc.subjects {
			commits = append(commits, parseCommit(s, ""))
		}
		if got := nextVersion(last, commits).String(); got != tc.want {
			t.Errorf("%q: got %s, want %s", tc.subjects, got, tc.want)
		}
	}
	footer := parseCommit("fix(api): drop a field (#4)", "Callers move to v2.\n\nBREAKING CHANGE: the field is gone")
	if got := nextVersion(last, []commit{footer}).String(); got != "v0.81.0" {
		t.Errorf("BREAKING CHANGE footer: got %s, want v0.81.0", got)
	}
	if got := nextVersion(version{1, 2, 3}, []commit{parseCommit("feat(cli)!: x", "")}).String(); got != "v2.0.0" {
		t.Errorf("breaking from 1.x: got %s, want v2.0.0", got)
	}
}

func TestReleaseTagsNewestFirst(t *testing.T) {
	got := releaseTags([]string{"v0.9.0", "v0.10.0", "v0.10.0-rc.1", "nightly", "v0.10.1", "v1.0"})
	var names []string
	for _, v := range got {
		names = append(names, v.String())
	}
	if want := []string{"v0.10.1", "v0.10.0", "v0.9.0"}; !slices.Equal(names, want) {
		t.Errorf("got %v, want %v", names, want)
	}
}

func TestDraftNotesGroupsByType(t *testing.T) {
	// Newest first, as git log lists them.
	var commits []commit
	for _, s := range []string{
		"docs: a README header (#7)",
		"perf(core): faster plans (#6)",
		"feat(dev): one command checks (#5)",
		"Revert something",
		"fix(web): no bounce (#4)",
		"feat(analytics): crawler rules (#3)",
		"feat: a map (#2)",
	} {
		commits = append(commits, parseCommit(s, ""))
	}
	got := draftNotes(version{0, 2, 0}, version{0, 1, 0}, commits, upgrade{migrations: []string{"0148", "0152"}, protocol: 44, lastProtocol: 43})
	want := `## Highlights

REPLACE THIS LINE: a few sentences on what v0.2.0 brings, for the people who run Dock. Then rewrite the lists below as prose for them, as earlier releases' notes do.

## Features

- a map (#2)
- analytics: crawler rules (#3)

## Fixes

- web: no bounce (#4)

## Performance

- core: faster plans (#6)

## Docs and repo

- dev: one command checks (#5)
- a README header (#7)

## Other

- Revert something

## Upgrading

- Migrations 0148 to 0152.
- Node protocol 44 (v0.1.0 had 43).
`
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

// TestAssetsFileIsTheReleasesList: scripts/release/assets is the one list
// of a release's assets, and release.yml checks dist/ against it before
// publishing, so the build and the list can't drift apart.
func TestAssetsFileIsTheReleasesList(t *testing.T) {
	src, err := os.ReadFile("../assets")
	if err != nil {
		t.Fatal(err)
	}
	names := parseAssets(string(src), version{1, 2, 3})
	for _, n := range []string{"dock-install-v1.2.3.tar.gz", "SHA256SUMS", "SHA256SUMS.sig", "SHA256SUMS.sshsig"} {
		if !slices.Contains(names, n) {
			t.Errorf("no %s in %v", n, names)
		}
	}
	if len(slices.Compact(slices.Sorted(slices.Values(names)))) != len(names) {
		t.Errorf("a name twice in %v", names)
	}
	wf, err := os.ReadFile("../../../.github/workflows/release.yml")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(wf, []byte("scripts/release/assets")) {
		t.Error("release.yml doesn't check dist/ against scripts/release/assets")
	}
}

// scratch is a checkout with an origin (a bare repository), v0.1.0 tagged
// on its first commit, a feat and a fix after it on main, and a fake gh
// that records its calls and serves release.yml's run and the release.
type scratch struct {
	dir, origin string
	head        string
	ghCalls     [][]string
	notes       string   // what gh release edit was given
	runFails    bool     // release.yml's run fails
	assets      []string // the release's assets, as gh release view lists them
	runPolls    int      // release.yml's run completes after this many polls
}

func newScratch(t *testing.T) *scratch {
	t.Helper()
	s := &scratch{dir: t.TempDir(), origin: t.TempDir()}
	s.must(t, s.origin, "init", "-q", "--bare", "-b", "main")
	s.must(t, s.dir, "init", "-q", "-b", "main")
	s.must(t, s.dir, "config", "user.email", "ci@example.com")
	s.must(t, s.dir, "config", "user.name", "ci")
	s.must(t, s.dir, "remote", "add", "origin", s.origin)
	for _, subject := range []string{"feat: first (#1)", "feat(web): a page (#2)", "fix(core): a crash (#3)"} {
		if subject == "feat(web): a page (#2)" {
			s.must(t, s.dir, "tag", "-a", "v0.1.0", "-m", "v0.1.0")
		}
		_ = os.MkdirAll(filepath.Join(s.dir, "scripts/release"), 0o755)
		if err := os.WriteFile(filepath.Join(s.dir, "scripts/release/assets"), []byte("# list\ndock-{version}.tar.gz\nSHA256SUMS\nSHA256SUMS.sig\nSHA256SUMS.sshsig\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(s.dir, "f"), []byte(subject), 0o644); err != nil {
			t.Fatal(err)
		}
		s.must(t, s.dir, "add", "-A")
		s.must(t, s.dir, "commit", "-q", "-m", subject)
	}
	s.must(t, s.dir, "push", "-q", "origin", "main", "v0.1.0")
	s.head = s.must(t, s.dir, "rev-parse", "HEAD")
	s.assets = []string{"dock-v0.2.0.tar.gz", "SHA256SUMS", "SHA256SUMS.sig", "SHA256SUMS.sshsig"}
	s.runPolls = 2
	return s
}

func (s *scratch) must(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := run(dir, "git", args...)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func (s *scratch) cutter(out *bytes.Buffer) *cutter {
	polls := 0
	return &cutter{
		out:  out,
		repo: "o/r",
		git:  func(args ...string) (string, error) { return run(s.dir, "git", args...) },
		gh: func(args ...string) (string, error) {
			s.ghCalls = append(s.ghCalls, args)
			switch {
			case args[0] == "api" && strings.Contains(args[1], "release.yml/runs"):
				polls++
				switch {
				case polls < s.runPolls:
					return "", nil // no run yet
				case polls == s.runPolls:
					return "in_progress  https://run", nil
				}
				if s.runFails {
					return "completed failure https://run", nil
				}
				return "completed success https://run", nil
			case args[0] == "release" && args[1] == "edit":
				b, err := os.ReadFile(args[len(args)-1])
				s.notes = string(b)
				return "", err
			case args[0] == "release" && args[1] == "view":
				rel := map[string]any{"isDraft": false, "assets": []map[string]string{}}
				for _, n := range s.assets {
					rel["assets"] = append(rel["assets"].([]map[string]string), map[string]string{"name": n})
				}
				b, err := json.Marshal(rel)
				return string(b), err
			}
			return "", nil
		},
		ciPassed: func(sha string) (string, error) { return "ci passed on main for " + sha, nil },
		sleep:    func(time.Duration) {},
	}
}

func (s *scratch) remoteTag(t *testing.T, tag string) string {
	t.Helper()
	refs := s.must(t, s.dir, "ls-remote", "--tags", s.origin)
	return remoteTags(refs)[tag]
}

func writeNotes(t *testing.T, text string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "notes.md")
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestCutPublishes(t *testing.T) {
	s := newScratch(t)
	var out bytes.Buffer
	c := s.cutter(&out)
	notes := writeNotes(t, "## Highlights\n\nA page.\n")
	if err := c.cut(options{notes: notes}); err != nil || c.failures > 0 {
		t.Fatalf("cut: %v\n%s", err, out.String())
	}
	if got := s.remoteTag(t, "v0.2.0"); got != s.head {
		t.Errorf("v0.2.0 on origin is %q, want %s\n%s", got, s.head, out.String())
	}
	if s.notes != "## Highlights\n\nA page.\n" {
		t.Errorf("notes applied: %q, calls %v", s.notes, s.ghCalls)
	}
	if !strings.Contains(out.String(), "ok: release v0.2.0 has its 4 assets") {
		t.Errorf("no asset check in:\n%s", out.String())
	}
}

func TestCutFailsOnAMissingSignature(t *testing.T) {
	s := newScratch(t)
	s.assets = slices.DeleteFunc(s.assets, func(n string) bool { return n == "SHA256SUMS.sshsig" })
	var out bytes.Buffer
	c := s.cutter(&out)
	if err := c.cut(options{notes: writeNotes(t, "notes")}); err != nil {
		t.Fatal(err)
	}
	if c.failures == 0 || !strings.Contains(out.String(), "FAIL: release v0.2.0 has no SHA256SUMS.sshsig") {
		t.Errorf("failures %d:\n%s", c.failures, out.String())
	}
}

func TestCutLeavesAFailedReleaseRunAlone(t *testing.T) {
	s := newScratch(t)
	s.runFails = true
	var out bytes.Buffer
	c := s.cutter(&out)
	if err := c.cut(options{notes: writeNotes(t, "notes")}); err != nil {
		t.Fatal(err)
	}
	if c.failures == 0 || s.notes != "" {
		t.Errorf("failures %d, notes applied %q:\n%s", c.failures, s.notes, out.String())
	}
}

func TestCutDraftsAndStopsWithoutNotes(t *testing.T) {
	cache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cache)
	t.Setenv("HOME", cache)
	s := newScratch(t)
	var out bytes.Buffer
	c := s.cutter(&out)
	if err := c.cut(options{}); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if s.remoteTag(t, "v0.2.0") != "" || len(s.ghCalls) > 0 {
		t.Errorf("a draft run tagged or called gh: %v", s.ghCalls)
	}
	dir, _ := os.UserCacheDir()
	path := filepath.Join(dir, "dock-release", "notes-v0.2.0-"+s.head[:9]+".md")
	draft, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(draft, []byte("- web: a page (#2)")) || !bytes.Contains(draft, []byte(placeholder)) {
		t.Errorf("draft:\n%s", draft)
	}
	// The notes as drafted are refused.
	err = s.cutter(&out).cut(options{version: "v0.2.0", notes: path})
	if err == nil || !strings.Contains(err.Error(), placeholder) {
		t.Errorf("draft notes accepted: %v", err)
	}
}

func TestCutRefusesAnExistingVersion(t *testing.T) {
	s := newScratch(t)
	var out bytes.Buffer
	if err := s.cutter(&out).cut(options{version: "v0.1.0", notes: writeNotes(t, "n")}); err == nil {
		t.Errorf("v0.1.0 cut again:\n%s", out.String())
	}
}

// A cut interrupted after its push is run again with the same flags: it
// takes the tag as pushed and goes on.
func TestCutGoesOnFromAPushedTag(t *testing.T) {
	s := newScratch(t)
	s.must(t, s.dir, "tag", "-a", "v0.2.0", "-m", "v0.2.0")
	s.must(t, s.dir, "push", "-q", "origin", "v0.2.0")
	var out bytes.Buffer
	c := s.cutter(&out)
	if err := c.cut(options{version: "v0.2.0", sha: s.head, notes: writeNotes(t, "n")}); err != nil || c.failures > 0 {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "going on from the push") || !strings.Contains(out.String(), "has its 4 assets") {
		t.Errorf("output:\n%s", out.String())
	}
	// Another session released v0.3.0 since: the resumed v0.2.0 still
	// counts from v0.1.0.
	s.must(t, s.dir, "commit", "-q", "--allow-empty", "-m", "feat: later (#5)")
	s.must(t, s.dir, "tag", "-a", "v0.3.0", "-m", "v0.3.0")
	s.must(t, s.dir, "push", "-q", "origin", "main", "v0.3.0")
	out.Reset()
	c = s.cutter(&out)
	if err := c.cut(options{version: "v0.2.0", sha: s.head, notes: writeNotes(t, "n")}); err != nil || c.failures > 0 {
		t.Fatalf("resumed after a newer release: %v\n%s", err, out.String())
	}
	// On another commit it is refused.
	s.must(t, s.dir, "commit", "-q", "--allow-empty", "-m", "fix: more (#4)")
	s.must(t, s.dir, "push", "-q", "origin", "main")
	if err := s.cutter(&out).cut(options{version: "v0.2.0", notes: writeNotes(t, "n")}); err == nil || !strings.Contains(err.Error(), "exists") {
		t.Errorf("v0.2.0 on another commit: %v", err)
	}
}

func TestPushTagTrustsLsRemote(t *testing.T) {
	s := newScratch(t)
	var out bytes.Buffer
	c := s.cutter(&out)
	// A push that "fails" (as GitHub's ruleset message reads) but lands.
	git := c.git
	c.git = func(args ...string) (string, error) {
		out, err := git(args...)
		if args[0] == "push" && err == nil {
			return out, exec.ErrNotFound
		}
		return out, err
	}
	if err := c.pushTag(version{0, 2, 0}, s.head); err != nil {
		t.Errorf("landed push refused: %v", err)
	}
}

// A run stopped between its tag and its push leaves the tag here only:
// the next run reuses it on the same commit and refuses it on another.
func TestPushTagReusesALocalTag(t *testing.T) {
	s := newScratch(t)
	var out bytes.Buffer
	s.must(t, s.dir, "tag", "-a", "v0.2.0", "-m", "v0.2.0")
	if err := s.cutter(&out).pushTag(version{0, 2, 0}, s.head); err != nil {
		t.Errorf("local tag on the commit: %v", err)
	}
	// A push that doesn't land keeps a tag this run didn't make.
	c := s.cutter(&out)
	git := c.git
	c.git = func(args ...string) (string, error) {
		if args[0] == "push" {
			return "", exec.ErrNotFound
		}
		return git(args...)
	}
	if err := c.pushTag(version{0, 4, 0}, s.head); err == nil {
		t.Error("a push that didn't land passed")
	}
	if _, err := run(s.dir, "git", "rev-parse", "-q", "--verify", "refs/tags/v0.4.0"); err == nil {
		t.Error("a tag this run made is left after its failed push")
	}
	s.must(t, s.dir, "tag", "-a", "v0.4.0", "-m", "v0.4.0")
	if err := c.pushTag(version{0, 4, 0}, s.head); err == nil {
		t.Error("a push that didn't land passed")
	}
	if _, err := run(s.dir, "git", "rev-parse", "-q", "--verify", "refs/tags/v0.4.0"); err != nil {
		t.Error("a tag made before this run was deleted after its failed push")
	}
	s.must(t, s.dir, "tag", "-a", "v0.3.0", "-m", "v0.3.0", "HEAD^")
	if err := s.cutter(&out).pushTag(version{0, 3, 0}, s.head); err == nil {
		t.Error("a local tag on another commit was pushed")
	}
}

func TestShellQuote(t *testing.T) {
	for in, want := range map[string]string{
		"/home/me/.cache/dock-release/notes-v0.1.0-abc.md": "/home/me/.cache/dock-release/notes-v0.1.0-abc.md",
		"/Users/a b/Library/Caches/n.md":                   "'/Users/a b/Library/Caches/n.md'",
		"it's":                                             `'it'\''s'`,
	} {
		if got := shellQuote(in); got != want {
			t.Errorf("%q: got %s, want %s", in, got, want)
		}
	}
}

func TestGithubRepo(t *testing.T) {
	for url, want := range map[string]string{
		"https://github.com/NordTempo/tempoDock.git": "NordTempo/tempoDock",
		"https://github.com/NordTempo/tempoDock":     "NordTempo/tempoDock",
		"git@github.com:someone/tempoDock.git":       "someone/tempoDock",
		"ssh://git@github.com/o/r.git":               "o/r",
		"https://gitlab.com/o/r.git":                 "",
		"/tmp/origin":                                "",
	} {
		if got := githubRepo(url); got != want {
			t.Errorf("%s: got %q, want %q", url, got, want)
		}
	}
}
