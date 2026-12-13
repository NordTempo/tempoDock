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
	if err := c.nightly(options{}, nightlyNow.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if startedRelease(s.ghCalls) || !strings.Contains(out.String(), "is v0.2.0-nightly.20261212 already") {
		t.Errorf("a published commit was published again: %v\n%s", s.ghCalls, out.String())
	}
	if !slices.ContainsFunc(s.ghCalls, func(a []string) bool { return a[0] == "release" && a[1] == "list" }) {
		t.Errorf("no prune when nothing was published: %v", s.ghCalls)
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

func TestPruneNightliesDeletesOnlyOldNightlies(t *testing.T) {
	var deleted, tagsDeleted []string
	c := &cutter{
		out:  &bytes.Buffer{},
		repo: "o/r",
		git: func(args ...string) (string, error) {
			switch args[0] {
			case "ls-remote":
				// A tag whose release went on an earlier night, one with
				// its release, and recent and release tags.
				return "a\trefs/tags/v0.83.0-nightly.20261001\n" +
					"b\trefs/tags/v0.84.0-nightly.20261101\n" +
					"c\trefs/tags/v0.85.0-nightly.20261211\n" +
					"d\trefs/tags/v0.84.0", nil
			case "push":
				tagsDeleted = append(tagsDeleted, args[3])
			}
			return "", nil
		},
		gh: func(args ...string) (string, error) {
			switch args[1] {
			case "list":
				day := func(d int) string { return nightlyNow.AddDate(0, 0, -d).Format(time.RFC3339) }
				return fmt.Sprintf(`[
					{"tagName": "v0.85.0-nightly.20261211", "publishedAt": %q},
					{"tagName": "v0.84.0", "publishedAt": %q},
					{"tagName": "v0.84.0-nightly.20261101", "publishedAt": %q},
					{"tagName": "v0.84.0-rc.1", "publishedAt": %q}
				]`, day(1), day(60), day(41), day(61)), nil
			case "delete":
				deleted = append(deleted, args[2])
			}
			return "", nil
		},
	}
	c.pruneNightlies(nightlyNow)
	if want := []string{"v0.84.0-nightly.20261101"}; !slices.Equal(deleted, want) {
		t.Errorf("deleted %v, want %v", deleted, want)
	}
	slices.Sort(tagsDeleted)
	if want := []string{"refs/tags/v0.83.0-nightly.20261001", "refs/tags/v0.84.0-nightly.20261101"}; !slices.Equal(tagsDeleted, want) {
		t.Errorf("tags deleted %v, want %v", tagsDeleted, want)
	}
}
