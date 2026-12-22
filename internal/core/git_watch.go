package core

import (
	"context"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/repohost"
	"github.com/NordTempo/tempoDock/internal/store"
)

const (
	maxWatchPatterns = 50
	maxWatchPattern  = 255
)

// watchSet is a connection's watch paths, compiled: a file is watched
// when it matches an include and no exclude. With no includes (none set,
// or only exclusions), the build directory is the include, or every file
// without one.
type watchSet struct {
	include, exclude [][]string
}

func newWatchSet(patterns []string, dir string) watchSet {
	var w watchSet
	for _, p := range patterns {
		if rest, ok := strings.CutPrefix(p, "!"); ok {
			w.exclude = append(w.exclude, splitPattern(rest))
		} else {
			w.include = append(w.include, splitPattern(p))
		}
	}
	if len(w.include) == 0 && dir != "" {
		w.include = [][]string{splitPattern(dir)}
	}
	return w
}

// splitPattern is a pattern's segments. A pattern without wildcards
// names a file or a directory, so it also matches everything under it.
func splitPattern(p string) []string {
	p = strings.Trim(p, "/")
	var segs []string
	for seg := range strings.SplitSeq(p, "/") {
		if seg != "**" || len(segs) == 0 || segs[len(segs)-1] != "**" {
			segs = append(segs, seg)
		}
	}
	if !strings.ContainsAny(p, "*?[") {
		segs = append(segs, "**")
	}
	return segs
}

func (w watchSet) watches(file string) bool {
	segs := strings.Split(file, "/")
	in := len(w.include) == 0 || slices.ContainsFunc(w.include, func(p []string) bool { return matchSegs(p, segs) })
	return in && !slices.ContainsFunc(w.exclude, func(p []string) bool { return matchSegs(p, segs) })
}

// matchSegs matches path segments against pattern segments, where "**"
// is any number of segments (none too) and others go by path.Match. It
// fills a row per pattern segment (next[j]: the rest of the pattern
// matches segs[j:]), so it takes len(pat)×len(segs) steps at most.
func matchSegs(pat, segs []string) bool {
	n := len(segs)
	var buf [64]bool
	var next, cur []bool
	if n < 32 {
		next, cur = buf[:n+1:32], buf[32:32+n+1]
	} else {
		next, cur = make([]bool, n+1), make([]bool, n+1)
	}
	next[n] = true
	for _, p := range slices.Backward(pat) {
		for j := n; j >= 0; j-- {
			switch {
			case p == "**":
				cur[j] = next[j] || (j < n && cur[j+1])
			case j == n:
				cur[j] = false
			default:
				ok := next[j+1]
				if ok {
					ok, _ = path.Match(p, segs[j])
				}
				cur[j] = ok
			}
		}
		next, cur = cur, next
	}
	return next[0]
}

// validWatch cleans watch patterns as `dock git connect --watch` and the
// API take them: globs from the repository root, "!" in front to exclude.
func validWatch(patterns []string) ([]string, error) {
	out := make([]string, 0, len(patterns))
	for _, p := range patterns {
		p = strings.TrimSpace(p)
		if p == "" || slices.Contains(out, p) {
			continue
		}
		body := strings.Trim(strings.TrimPrefix(p, "!"), "/")
		switch {
		case len(p) > maxWatchPattern:
			return nil, invalid("watch path %q is longer than %d characters", p[:40]+"…", maxWatchPattern)
		case body == "" || strings.ContainsFunc(body, func(r rune) bool { return r < 0x20 || r == '\\' || r == '\'' }) || strings.HasPrefix(body, "!"):
			return nil, invalid("%q is not a watch path; use a path or glob from the repository root, like apps/web/** or !**/*.md", p)
		}
		for seg := range strings.SplitSeq(body, "/") {
			if seg == "." || seg == ".." {
				return nil, invalid("watch path %q may not contain . or ..", p)
			}
			if _, err := path.Match(seg, ""); err != nil {
				return nil, invalid("watch path %q is not a valid glob: %v", p, err)
			}
		}
		out = append(out, strings.TrimPrefix(p, "/"))
	}
	if len(out) > maxWatchPatterns {
		return nil, invalid("at most %d watch paths", maxWatchPatterns)
	}
	return out, nil
}

func watchList(stored string) []string {
	if stored == "" {
		return []string{}
	}
	return strings.Split(stored, "\n")
}

// skipReason says why a push deploys nothing, or "" when it changes a
// watched file. A push whose file lists are unknown (no commits listed,
// or more than the host lists) deploys, and so does one that changes no
// file at all: an empty commit is how people ask for a deploy.
func skipReason(commits []pushCommit, w watchSet) string {
	if len(commits) == 0 || len(commits) >= gitMaxPushCommits {
		return ""
	}
	if len(w.include) == 0 && len(w.exclude) == 0 {
		return ""
	}
	var changed []string
	seen := map[string]bool{}
	for _, c := range commits {
		for _, files := range [][]string{c.Added, c.Removed, c.Modified} {
			for _, f := range files {
				if w.watches(f) {
					return ""
				}
				if !seen[f] {
					seen[f] = true
					changed = append(changed, f)
				}
			}
		}
	}
	switch n := len(changed); n {
	case 0:
		return ""
	case 1:
		return fmt.Sprintf("changed %s, not watched", changed[0])
	case 2:
		return fmt.Sprintf("changed %s and %s, none watched", changed[0], changed[1])
	default:
		return fmt.Sprintf("changed %s, %s and %d more, none watched", changed[0], changed[1], n-2)
	}
}

func watchOf(conn store.GitConnection) watchSet {
	return newWatchSet(watchList(conn.Watch), conn.Dir)
}

// watchText is what a connection watches, for messages: its patterns,
// else its build directory.
func watchText(conn store.GitConnection) string {
	if conn.Watch != "" {
		return strings.ReplaceAll(conn.Watch, "\n", ", ")
	}
	if conn.Dir != "" {
		return conn.Dir + "/"
	}
	return "the repository"
}

// SetGitWatch replaces the watch paths of a service's repository
// source; empty goes back to its directory. Scope: deploy.
func (c *Core) SetGitWatch(ctx context.Context, a Actor, ref ServiceRef, patterns []string) (apitypes.GitConnection, error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeDeploy, "changing watch paths")
	if err != nil {
		return apitypes.GitConnection{}, err
	}
	w, err := validWatch(patterns)
	if err != nil {
		return apitypes.GitConnection{}, err
	}
	conn, err := c.store.GetGitConnectionByService(ctx, ss.svc.ID)
	if store.IsNotFound(err) {
		return apitypes.GitConnection{}, notFound("service %s has no repository source; connect one with `dock git connect owner/repo --branch main`", ss)
	}
	if err != nil {
		return apitypes.GitConnection{}, err
	}
	conn, err = c.store.SetGitWatch(ctx, store.SetGitWatchParams{Watch: strings.Join(w, "\n"), ID: conn.ID})
	if err != nil {
		return apitypes.GitConnection{}, err
	}
	c.audit(ctx, a, "git.update", &ss.project, &ss.env, ss.String(), "watches "+watchText(conn))
	return c.toGitConnection(conn), nil
}

// skipPush records a push that changed nothing the connection watches,
// for History, and says so as the delivery's answer.
func (c *Core) skipPush(ctx context.Context, ss *svcScope, conn store.GitConnection, commit apitypes.Commit, why string) (string, error) {
	if err := c.store.DeleteGitSkip(ctx, store.DeleteGitSkipParams{ConnectionID: conn.ID, Sha: commit.SHA}); err != nil {
		return "", err
	}
	if err := c.store.AddGitSkip(ctx, store.AddGitSkipParams{
		ConnectionID: conn.ID, Sha: commit.SHA, Message: commit.Message, Author: commit.Author, Reason: why, CreatedAt: now(),
	}); err != nil {
		return "", err
	}
	if err := c.store.PruneGitSkips(ctx, conn.ID); err != nil {
		return "", err
	}
	msg := fmt.Sprintf("push %s: skipped, %s", repohost.ShortSHA(commit.SHA), why)
	c.gitEventIn(ss, conn.ID, msg)
	return msg, nil
}

func toGitSkips(rows []store.GitSkip) []apitypes.GitSkip {
	out := make([]apitypes.GitSkip, len(rows))
	for i, r := range rows {
		out[i] = apitypes.GitSkip{Commit: apitypes.Commit{SHA: r.Sha, Message: r.Message, Author: r.Author}, Reason: r.Reason, At: r.CreatedAt}
	}
	return out
}
