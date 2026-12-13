package main

import (
	"bytes"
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

func TestPruneNightliesKeepsTheNewest(t *testing.T) {
	// 22 nightlies over 11 days, two a day, and a release; the release of
	// the oldest nightly is gone already.
	refs := "r\trefs/tags/v0.84.0\n"
	var tags []string
	for d := 1; d <= 11; d++ {
		day := fmt.Sprintf("v0.85.0-nightly.202612%02d", d)
		tags = append(tags, day, day+".2")
	}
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
				if args[2] == tags[0] {
					return "", fmt.Errorf("release not found")
				}
			case "delete":
				releasesDeleted = append(releasesDeleted, args[2])
			}
			return "", nil
		},
	}
	c.pruneNightlies()
	slices.Sort(tagsDeleted)
	if want := tags[:2]; !slices.Equal(tagsDeleted, want) {
		t.Errorf("tags deleted %v, want %v", tagsDeleted, want)
	}
	if want := tags[1:2]; !slices.Equal(releasesDeleted, want) {
		t.Errorf("releases deleted %v, want %v", releasesDeleted, want)
	}
}
