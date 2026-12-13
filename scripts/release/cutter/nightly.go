package main

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// nightlyKeep is how long a nightly release stays published.
const nightlyKeep = 30 * 24 * time.Hour

// nightly publishes main's newest commit that passed ci as a pre-release
// on the nightly channel: vX.Y.Z-nightly.YYYYMMDD, where vX.Y.Z is the
// version the next release would get. A commit a release or nightly
// already has, or no commit since the last release, publishes nothing.
// It pushes the tag, which starts release.yml when pushed with a deploy
// key, and starts release.yml itself when no run shows up; a nightly tag
// release.yml never ran on gets its run. Every run but a dry run
// then deletes the nightlies older than nightlyKeep, whether it published
// or not. now is the time the nightly is named after.
func (c *cutter) nightly(o options, now time.Time) error {
	if err := c.publishNightly(o, now); err != nil || o.dryRun {
		return err
	}
	c.pruneNightlies(now)
	return nil
}

func (c *cutter) publishNightly(o options, now time.Time) error {
	if _, err := c.git("fetch", "--quiet", "--force", "--tags", "origin", "+refs/heads/main:refs/remotes/origin/main"); err != nil {
		return err
	}
	refs, err := c.git("ls-remote", "--tags", "origin")
	if err != nil {
		return err
	}
	tagged := remoteTags(refs)
	var names []string
	for n := range tagged {
		names = append(names, n)
	}
	tags := releaseTags(names)
	if len(tags) == 0 {
		return fmt.Errorf("no release tags on origin")
	}
	last := tags[0]
	if o.sha == "" {
		count, err := c.git("rev-list", "--count", last.String()+"..origin/main")
		if err != nil {
			return err
		}
		if count == "0" {
			c.ok("main has nothing since %s: no nightly", last)
			return nil
		}
	}
	sha, err := c.pickSHA(o, last)
	if err != nil {
		return err
	}
	for name, at := range tagged {
		if _, release := parseVersion(name); release && at == sha {
			c.ok("%.9s is %s already: no nightly", sha, name)
			return nil
		}
	}
	for name, at := range tagged {
		if at != sha || !strings.Contains(name, "-nightly.") {
			continue
		}
		runs, err := c.releaseRuns(name)
		if err != nil {
			return err
		}
		if runs > 0 {
			c.ok("%.9s is %s already: no nightly", sha, name)
			return nil
		}
		c.printf("note: release.yml never ran on %s; starting it\n", name)
		return c.startRelease(name, o.dryRun)
	}
	commits, err := c.commitsSince(last, sha)
	if err != nil {
		return err
	}
	if len(commits) == 0 {
		return fmt.Errorf("nothing to publish: %.9s has no commits since %s", sha, last)
	}
	tag := nightlyTag(nextVersion(last, commits), now, tagged)
	c.ok("%d commits since %s: %s", len(commits), last, tag)
	if o.dryRun {
		c.printf("would tag %s on %.9s, push it and start release.yml on it\n", tag, sha)
		return nil
	}
	if err := c.pushTag(tag, sha); err != nil {
		return err
	}
	// A push with a deploy key starts release.yml itself; one with a
	// workflow's token starts nothing.
	for i := range releaseStartPolls {
		if i > 0 {
			c.sleep(releaseStartPoll)
		}
		if runs, err := c.releaseRuns(tag); err == nil && runs > 0 {
			c.ok("the push started release.yml on %s: https://github.com/%s/actions/workflows/release.yml", tag, c.repo)
			return nil
		}
	}
	return c.startRelease(tag, false)
}

const (
	releaseStartPolls = 6
	releaseStartPoll  = 10 * time.Second
)

// releaseRuns counts release.yml's runs on tag.
func (c *cutter) releaseRuns(tag string) (int, error) {
	out, err := c.gh("run", "list", "--repo", c.repo, "--workflow", "release.yml", "--branch", tag, "--json", "databaseId", "--jq", "length")
	if err != nil {
		return 0, fmt.Errorf("looking for release.yml's runs on %s: %w", tag, err)
	}
	if out == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(out)
	if err != nil {
		return 0, fmt.Errorf("release.yml's runs on %s: %q isn't a count", tag, out)
	}
	return n, nil
}

func (c *cutter) startRelease(tag string, dryRun bool) error {
	if dryRun {
		c.printf("would start release.yml on %s\n", tag)
		return nil
	}
	if _, err := c.gh("workflow", "run", "release.yml", "--repo", c.repo, "--ref", tag); err != nil {
		return fmt.Errorf("starting release.yml on %s: %w", tag, err)
	}
	c.ok("started release.yml on %s: https://github.com/%s/actions/workflows/release.yml", tag, c.repo)
	return nil
}

// nightlyTag names a nightly of next made at now; a second one the same
// day gets .2, then .3, which sort after it.
func nightlyTag(next version, now time.Time, tagged map[string]string) string {
	base := next.String() + "-nightly." + now.UTC().Format("20060102")
	tag := base
	for n := 2; tagged[tag] != ""; n++ {
		tag = fmt.Sprintf("%s.%d", base, n)
	}
	return tag
}

// pruneNightlies deletes the nightly releases published before now minus
// nightlyKeep, then every nightly tag that old with no release left, with
// a push: the nightly-tags ruleset lets the deploy key delete them, not a
// workflow's token. A tag whose deletion failed is found again the next
// night. A failure is reported, not fatal: the nightly itself is out.
func (c *cutter) pruneNightlies(now time.Time) {
	list, err := c.gh("release", "list", "--repo", c.repo, "--limit", "200", "--json", "tagName,publishedAt")
	if err != nil {
		c.printf("note: listing releases to prune old nightlies: %v\n", err)
		return
	}
	var rs []struct {
		TagName     string    `json:"tagName"`
		PublishedAt time.Time `json:"publishedAt"`
	}
	if err := json.Unmarshal([]byte(list), &rs); err != nil {
		c.printf("note: reading the release list: %v\n", err)
		return
	}
	released := map[string]bool{}
	for _, r := range rs {
		released[r.TagName] = true
		if !strings.Contains(r.TagName, "-nightly.") || r.PublishedAt.IsZero() || now.Sub(r.PublishedAt) < nightlyKeep {
			continue
		}
		if _, err := c.gh("release", "delete", r.TagName, "--repo", c.repo, "--yes"); err != nil {
			c.printf("note: deleting %s: %v\n", r.TagName, err)
			continue
		}
		delete(released, r.TagName)
		c.ok("deleted %s, published %s", r.TagName, r.PublishedAt.Format(time.DateOnly))
	}
	refs, err := c.git("ls-remote", "--tags", "origin")
	if err != nil {
		c.printf("note: listing tags to prune old nightlies: %v\n", err)
		return
	}
	for tag := range remoteTags(refs) {
		day, ok := nightlyDay(tag)
		if !ok || released[tag] || now.Sub(day) < nightlyKeep {
			continue
		}
		if _, err := c.git("push", "origin", "--delete", "refs/tags/"+tag); err != nil {
			c.printf("note: deleting the tag %s: %v\n", tag, err)
			continue
		}
		c.ok("deleted the tag %s", tag)
	}
}

// nightlyDay is the day a nightly tag is named after.
func nightlyDay(tag string) (time.Time, bool) {
	_, rest, ok := strings.Cut(tag, "-nightly.")
	if !ok || len(rest) < 8 {
		return time.Time{}, false
	}
	day, err := time.Parse("20060102", rest[:8])
	return day, err == nil
}
