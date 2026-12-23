package main

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

var nightlyNow = time.Date(2026, 12, 12, 1, 0, 0, 0, time.UTC)

func TestNightlyTagCountsUpWithinADay(t *testing.T) {
	next := version{0, 85, 0}
	tagged := map[string]string{}
	var got []string
	for range 3 {
		tag := nightlyTag(next, nightlyNow, tagged)
		tagged[tag] = "sha"
		got = append(got, tag)
	}
	want := []string{"v0.85.0-nightly.20261212", "v0.85.0-nightly.20261212.2", "v0.85.0-nightly.20261212.3"}
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestNightlyPublishesTheNextVersion(t *testing.T) {
	s := newScratch(t)
	var out bytes.Buffer
	c := s.cutter(&out)
	if err := c.nightly(options{}, nightlyNow); err != nil || c.failures > 0 {
		t.Fatalf("nightly: %v\n%s", err, out.String())
	}
	if got := s.remoteTag(t, "v0.2.0-nightly.20261212"); got != s.head {
		t.Errorf("nightly tag on origin is %q, want %s\n%s", got, s.head, out.String())
	}
	if !slices.ContainsFunc(s.ghCalls, func(a []string) bool {
		return slices.Equal(a, []string{"workflow", "run", "release.yml", "--repo", "o/r", "--ref", "v0.2.0-nightly.20261212"})
	}) {
		t.Errorf("release.yml not started on the tag: %v", s.ghCalls)
	}

	// The same commit the next night: nothing new, but old nightlies go.
	s.ghCalls = nil
	c = s.cutter(&out)
	gh := c.gh
	c.gh = func(args ...string) (string, error) {
		if args[0] == "run" && args[1] == "list" {
			return "1", nil
		}
		return gh(args...)
	}
	git, tagLists := c.git, 0
	c.git = func(args ...string) (string, error) {
		if args[0] == "ls-remote" {
			tagLists++
		}
		return git(args...)
	}
	if err := c.nightly(options{}, nightlyNow.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if startedRelease(s.ghCalls) || !strings.Contains(out.String(), "is v0.2.0-nightly.20261212 already") {
		t.Errorf("a published commit was published again: %v\n%s", s.ghCalls, out.String())
	}
	if tagLists != 2 {
		t.Errorf("tags listed %d times; want 2, the second to prune when nothing was published", tagLists)
	}

	// A tag release.yml never ran on (its start failed) gets its run.
	s.ghCalls = nil
	c = s.cutter(&out)
	gh = c.gh
	c.gh = func(args ...string) (string, error) {
		if args[0] == "run" && args[1] == "list" {
			return "0", nil
		}
		return gh(args...)
	}
	if err := c.nightly(options{}, nightlyNow.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if !startedRelease(s.ghCalls) {
		t.Errorf("release.yml not started on the left tag: %v\n%s", s.ghCalls, out.String())
	}
}

// A tag pushed with a deploy key starts release.yml by itself.
func TestNightlyLeavesAStartedRun(t *testing.T) {
	s := newScratch(t)
	var out bytes.Buffer
	c := s.cutter(&out)
	gh := c.gh
	c.gh = func(args ...string) (string, error) {
		if args[0] == "run" && args[1] == "list" {
			_, _ = gh(args...)
			return "1", nil
		}
		return gh(args...)
	}
	if err := c.nightly(options{}, nightlyNow); err != nil || c.failures > 0 {
		t.Fatalf("nightly: %v\n%s", err, out.String())
	}
	if startedRelease(s.ghCalls) || !strings.Contains(out.String(), "the push started release.yml") {
		t.Errorf("release.yml started again: %v\n%s", s.ghCalls, out.String())
	}
}

func startedRelease(calls [][]string) bool {
	return slices.ContainsFunc(calls, func(a []string) bool { return a[0] == "workflow" && a[1] == "run" })
}

// With --every, a new commit waits until the last nightly is that old; a
// run by hand (no --every) publishes it at once.
func TestNightlySpacesThemOut(t *testing.T) {
	s := newScratch(t)
	var out bytes.Buffer
	t.Setenv("GIT_COMMITTER_DATE", nightlyNow.Format(time.RFC3339))
	if err := s.cutter(&out).nightly(options{every: time.Hour}, nightlyNow); err != nil {
		t.Fatalf("the first nightly: %v\n%s", err, out.String())
	}
	push := func() string {
		s.must(t, s.dir, "commit", "-q", "--allow-empty", "-m", "fix: more")
		s.must(t, s.dir, "push", "-q", "origin", "main")
		return s.must(t, s.dir, "rev-parse", "HEAD")
	}
	second := push()
	const secondTag, thirdTag = "v0.2.0-nightly.20261212.2", "v0.2.0-nightly.20261212.3"
	if err := s.cutter(&out).nightly(options{every: time.Hour}, nightlyNow.Add(40*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := s.remoteTag(t, secondTag); got != "" || !strings.Contains(out.String(), "can go out in 20m") {
		t.Errorf("40 minutes after the last nightly: tag on %q\n%s", got, out.String())
	}
	t.Setenv("GIT_COMMITTER_DATE", nightlyNow.Add(time.Hour).Format(time.RFC3339))
	if err := s.cutter(&out).nightly(options{every: time.Hour}, nightlyNow.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := s.remoteTag(t, secondTag); got != second {
		t.Errorf("an hour after the last nightly: tag on %q, want %s\n%s", got, second, out.String())
	}
	// The newest nightly counts, not the first.
	third := push()
	if err := s.cutter(&out).nightly(options{every: time.Hour}, nightlyNow.Add(61*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := s.remoteTag(t, thirdTag); got != "" {
		t.Errorf("a minute after the last nightly: tag on %q\n%s", got, out.String())
	}
	// By hand, even when the last tag's clock ran ahead of this one.
	if err := s.cutter(&out).nightly(options{}, nightlyNow.Add(59*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := s.remoteTag(t, thirdTag); got != third {
		t.Errorf("by hand: tag on %q, want %s\n%s", got, third, out.String())
	}
}

func TestNightlyRefusesAnOldSha(t *testing.T) {
	s := newScratch(t)
	var out bytes.Buffer
	s.must(t, s.dir, "tag", "-a", "v0.2.0", "-m", "v0.2.0")
	s.must(t, s.dir, "push", "-q", "origin", "v0.2.0")
	old := s.must(t, s.dir, "rev-parse", "HEAD^")
	if err := s.cutter(&out).nightly(options{sha: old}, nightlyNow); err == nil || !strings.Contains(err.Error(), "nothing to publish") {
		t.Errorf("a commit in the last release: %v", err)
	}
}

func TestNightlyWithNothingSinceTheRelease(t *testing.T) {
	s := newScratch(t)
	s.must(t, s.dir, "tag", "-a", "v0.2.0", "-m", "v0.2.0")
	s.must(t, s.dir, "push", "-q", "origin", "v0.2.0")
	var out bytes.Buffer
	if err := s.cutter(&out).nightly(options{}, nightlyNow); err != nil {
		t.Fatal(err)
	}
	if startedRelease(s.ghCalls) || !strings.Contains(out.String(), "nothing since v0.2.0") {
		t.Errorf("published with nothing new: %v\n%s", s.ghCalls, out.String())
	}
}

// Right after a release ci still runs on what follows it: no failure. A
// lookup that fails is one.
func TestNightlyWithNoGreenCommit(t *testing.T) {
	s := newScratch(t)
	var out bytes.Buffer
	c := s.cutter(&out)
	c.ciPassed = func(string) (string, error) { return "ci is still running", errNotPassed }
	if err := c.nightly(options{}, nightlyNow); err != nil {
		t.Fatal(err)
	}
	if startedRelease(s.ghCalls) || !strings.Contains(out.String(), "no commit on main has passed ci") {
		t.Errorf("published without a green commit: %v\n%s", s.ghCalls, out.String())
	}
	c.ciPassed = func(string) (string, error) { return "HTTP 502", errors.New("exit status 1") }
	if err := c.nightly(options{}, nightlyNow); err == nil || !strings.Contains(err.Error(), "HTTP 502") {
		t.Errorf("a failed ci lookup: %v", err)
	}
}

func TestPruneNightliesKeepsTheNewest(t *testing.T) {
	// 73 nightlies and a release. By version the oldest three go: an older
	// minor's despite its later date, then the first day's base and .2
	// (its .10 sorts above them). A newer minor's earlier date stays.
	old, day1, day1second := "v0.84.1-nightly.20261230", "v0.85.0-nightly.20261201", "v0.85.0-nightly.20261201.2"
	tags := []string{old, "v0.86.0-nightly.20261201", day1, day1second, day1 + ".10"}
	for d := 2; d <= 35; d++ {
		day := fmt.Sprintf("v0.85.0-nightly.202612%02d", d)
		tags = append(tags, day, day+".2")
	}
	refs := "r\trefs/tags/v0.84.0\n"
	for _, tag := range tags {
		refs += "x\trefs/tags/" + tag + "\n"
	}
	var releasesDeleted, tagsDeleted []string
	c := &cutter{
		out:  &bytes.Buffer{},
		repo: "o/r",
		git: func(args ...string) (string, error) {
			switch args[0] {
			case "ls-remote":
				return refs, nil
			case "push":
				tagsDeleted = append(tagsDeleted, strings.TrimPrefix(args[3], "refs/tags/"))
			}
			return "", nil
		},
		gh: func(args ...string) (string, error) {
			switch args[1] {
			case "view":
				switch args[2] {
				case old:
					return "", fmt.Errorf("gh release view: HTTP 502")
				case day1:
					return "", fmt.Errorf("gh release view: exit status 1: release not found")
				}
			case "delete":
				releasesDeleted = append(releasesDeleted, args[2])
			}
			return "", nil
		},
	}
	c.pruneNightlies()
	if want := []string{day1second, day1}; !slices.Equal(tagsDeleted, want) {
		t.Errorf("tags deleted %v, want %v", tagsDeleted, want)
	}
	if want := []string{day1second}; !slices.Equal(releasesDeleted, want) {
		t.Errorf("releases deleted %v, want %v", releasesDeleted, want)
	}
}
