package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// nightlyKeep is how long a nightly release stays published.
const nightlyKeep = 30 * 24 * time.Hour

// nightly publishes main's newest commit that passed ci as a pre-release
// on the nightly channel: vX.Y.Z-nightly.YYYYMMDD, where vX.Y.Z is the
// version the next release would get. A commit a release or nightly
// already has, or no commit since the last release, publishes nothing.
// It pushes the tag and starts release.yml on it (a tag pushed with a
// workflow's token starts no workflow), then deletes the nightlies older
// than nightlyKeep. now is the time the nightly is named after.
func (c *cutter) nightly(o options, now time.Time) error {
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
		if _, release := parseVersion(name); at == sha && (release || strings.Contains(name, "-nightly.")) {
			c.ok("%.9s is %s already: no nightly", sha, name)
			return nil
		}
	}
	commits, err := c.commitsSince(last, sha)
	if err != nil {
		return err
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
	if _, err := c.gh("workflow", "run", "release.yml", "--repo", c.repo, "--ref", tag); err != nil {
		return fmt.Errorf("starting release.yml on %s: %w", tag, err)
	}
	c.ok("started release.yml on %s: https://github.com/%s/actions/workflows/release.yml", tag, c.repo)
	c.pruneNightlies(now)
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

// pruneNightlies deletes the nightly releases (and their tags) published
// before now minus nightlyKeep. A failure is reported, not fatal: the
// nightly itself is out.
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
	for _, r := range rs {
		if !strings.Contains(r.TagName, "-nightly.") || r.PublishedAt.IsZero() || now.Sub(r.PublishedAt) < nightlyKeep {
			continue
		}
		if _, err := c.gh("release", "delete", r.TagName, "--repo", c.repo, "--cleanup-tag", "--yes"); err != nil {
			c.printf("note: deleting %s: %v\n", r.TagName, err)
			continue
		}
		c.ok("deleted %s, published %s", r.TagName, r.PublishedAt.Format(time.DateOnly))
	}
}
