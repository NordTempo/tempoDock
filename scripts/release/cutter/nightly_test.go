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

	// The same commit the next night: nothing.
	s.ghCalls = nil
	if err := s.cutter(&out).nightly(options{}, nightlyNow.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if len(s.ghCalls) > 0 || !strings.Contains(out.String(), "is v0.2.0-nightly.20261212 already") {
		t.Errorf("a published commit was published again: %v\n%s", s.ghCalls, out.String())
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
	if len(s.ghCalls) > 0 || !strings.Contains(out.String(), "nothing since v0.2.0") {
		t.Errorf("published with nothing new: %v\n%s", s.ghCalls, out.String())
	}
}

func TestPruneNightliesDeletesOnlyOldNightlies(t *testing.T) {
	var deleted []string
	c := &cutter{
		out:  &bytes.Buffer{},
		repo: "o/r",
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
}
