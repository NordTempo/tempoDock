package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

// releaseWait caps the wait for release.yml: it waits up to 40 minutes
// for main's ci, then builds and publishes.
const releaseWait = 75 * time.Minute

// pushTag tags sha as v and pushes the tag. The push's own result isn't
// trusted: GitHub's ruleset prints "creations being restricted" while the
// admin bypass lets the tag through, so ls-remote decides.
func (c *cutter) pushTag(v version, sha string) error {
	tag := v.String()
	// A tag left here by a run stopped before its push is reused when it
	// is on sha.
	local, _ := c.git("rev-parse", "-q", "--verify", "refs/tags/"+tag+"^{commit}")
	created := false
	switch local {
	case "":
		if _, err := c.git("tag", "-a", tag, "-m", tag, sha); err != nil {
			return err
		}
		created = true
	case sha:
	default:
		return fmt.Errorf("a local tag %s is on %.9s, not %.9s: git tag -d %s", tag, local, sha, tag)
	}
	_, pushErr := c.git("push", "origin", "refs/tags/"+tag)
	refs, err := c.git("ls-remote", "--tags", "origin")
	if got := remoteTags(refs)[tag]; err != nil || got != sha {
		if created {
			_, _ = c.git("tag", "-d", tag)
		}
		return fmt.Errorf("%s isn't on origin after the push (%w)", tag, pushErr)
	}
	c.ok("pushed %s on %.9s", tag, sha)
	return nil
}

// publish waits for release.yml's run for v and, once it passed, applies
// the notes and checks the release's assets. A failed run is left as it
// is: re-run its failed jobs, then cut again with the same flags, which
// waits for the new attempt.
func (c *cutter) publish(v version, notes string, assets []string) {
	run, ok := c.waitRelease(v)
	if !ok {
		c.fail("notes not applied: re-run release.yml's failed jobs (gh run rerun --failed), then cut again with the same flags")
		return
	}
	c.ok("release.yml passed: %s", run)
	if _, err := c.gh("release", "edit", v.String(), "--repo", c.repo, "--notes-file", notes); err != nil {
		c.fail("applying the notes: %v", err)
	} else {
		c.ok("notes applied")
	}
	c.verify(v, assets)
}

// waitRelease waits for the release workflow's run for tag v to finish
// and says whether it passed, with the run's address.
func (c *cutter) waitRelease(v version) (string, bool) {
	path := fmt.Sprintf("repos/%s/actions/workflows/release.yml/runs?event=push&branch=%s&per_page=1", c.repo, v)
	deadline := time.Now().Add(releaseWait)
	last := ""
	for {
		line, err := c.gh("api", path, "--jq", `.workflow_runs[] | "\(.status) \(.conclusion) \(.html_url)"`)
		if err != nil {
			c.fail("release.yml's run: %v", err)
			return "", false
		}
		status, rest, _ := strings.Cut(line, " ")
		conclusion, url, _ := strings.Cut(rest, " ")
		if status == "completed" {
			if conclusion != "success" {
				c.fail("release.yml %s: %s", conclusion, url)
				return url, false
			}
			return url, true
		}
		if line != last {
			c.printf("waiting for release.yml: %s\n", cmp.Or(line, "no run yet"))
			last = line
		}
		if time.Now().After(deadline) {
			c.fail("release.yml hasn't finished after %s: %s", releaseWait, cmp.Or(url, "no run"))
			return url, false
		}
		c.sleep(30 * time.Second)
	}
}

// verify checks that release v is published with exactly the assets
// listed, the signatures among them.
func (c *cutter) verify(v version, want []string) {
	out, err := c.gh("release", "view", v.String(), "--repo", c.repo, "--json", "isDraft,assets")
	if err != nil {
		c.fail("release %s: %v", v, err)
		return
	}
	var rel struct {
		IsDraft bool `json:"isDraft"`
		Assets  []struct {
			Name string `json:"name"`
		} `json:"assets"`
	}
	if err := json.Unmarshal([]byte(out), &rel); err != nil {
		c.fail("release %s: %v", v, err)
		return
	}
	if rel.IsDraft {
		c.fail("release %s is a draft", v)
	}
	got := make([]string, 0, len(rel.Assets))
	for _, a := range rel.Assets {
		got = append(got, a.Name)
	}
	signed := true
	for _, sig := range []string{"SHA256SUMS.sig", "SHA256SUMS.sshsig"} {
		if !slices.Contains(got, sig) {
			c.fail("release %s has no %s", v, sig)
			signed = false
		}
	}
	lacks, extra := missing(want, got), missing(got, want)
	if len(lacks) > 0 || len(extra) > 0 {
		c.fail("release %s has %d assets, want the %d of scripts/release/assets: missing %v, unexpected %v", v, len(got), len(want), lacks, extra)
	} else if signed {
		c.ok("release %s has its %d assets, SHA256SUMS.sig and SHA256SUMS.sshsig among them", v, len(got))
	}
}
