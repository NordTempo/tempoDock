package core

import (
	"context"
	"path"
	"slices"
	"strings"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/repohost"
	"github.com/NordTempo/tempoDock/internal/sorted"
	"github.com/NordTempo/tempoDock/internal/store"
)

const (
	maxTreeDirs = 5000
)

var appMarkers = []string{
	"Dockerfile", "dock.toml", "package.json", "go.mod", "pyproject.toml", "requirements.txt",
	"Cargo.toml", "Gemfile", "composer.json", "deno.json", "mix.exs", "pom.xml", "build.gradle",
}

var skippedDirs = []string{"node_modules", "vendor", "dist", "build", "target", "__pycache__"}

func skippedPath(p string) bool {
	for part := range strings.SplitSeq(p, "/") {
		if strings.HasPrefix(part, ".") || slices.Contains(skippedDirs, part) {
			return true
		}
	}
	return false
}

// GitHubBranches lists a repository's branches, the default first, for
// picking the one a service deploys. Scope: deploy.
func (c *Core) GitHubBranches(ctx context.Context, a Actor, repo string) (apitypes.GitHubBranches, error) {
	if err := a.require(apitypes.ScopeDeploy, "listing a repository's branches"); err != nil {
		return apitypes.GitHubBranches{}, err
	}
	r, token, err := c.orgAppRepo(ctx, a.OrgID, repo)
	if err != nil {
		return apitypes.GitHubBranches{}, err
	}
	names, err := c.git.github.Branches(ctx, token, r.FullName)
	if err != nil {
		return apitypes.GitHubBranches{}, err
	}
	out := apitypes.GitHubBranches{Repo: r.FullName, DefaultBranch: r.DefaultBranch, Branches: []string{}, Truncated: len(names) >= repohost.MaxBranches}
	sorted.By(names, func(x, y string) int {
		switch {
		case x == r.DefaultBranch:
			return -1
		case y == r.DefaultBranch:
			return 1
		}
		return strings.Compare(x, y)
	})
	out.Branches = append(out.Branches, names...)
	return out, nil
}

// GitHubPaths lists a repository's directories at a branch (its default
// when branch is empty), with the ones that look like an app first, for
// picking the one a service builds. One tree listing from GitHub, read
// as a stream: only directory names and marker files are kept. Scope:
// deploy.
func (c *Core) GitHubPaths(ctx context.Context, a Actor, repo, branch string) (apitypes.GitHubPaths, error) {
	if err := a.require(apitypes.ScopeDeploy, "listing a repository's directories"); err != nil {
		return apitypes.GitHubPaths{}, err
	}
	r, token, err := c.orgAppRepo(ctx, a.OrgID, repo)
	if err != nil {
		return apitypes.GitHubPaths{}, err
	}
	if strings.TrimSpace(branch) == "" {
		branch = r.DefaultBranch
	}
	if _, branch, _, err = validGitTarget(r.FullName, branch, ""); err != nil {
		return apitypes.GitHubPaths{}, err
	}
	sha, err := c.git.github.BranchHead(ctx, token, r.FullName, branch)
	if err != nil {
		return apitypes.GitHubPaths{}, err
	}
	markers := map[string][]string{}
	dirs := map[string]bool{}
	capped := false
	truncated, err := c.git.github.Tree(ctx, token, r.FullName, sha, func(e repohost.TreeEntry) bool {
		if skippedPath(e.Path) {
			return true
		}
		switch e.Type {
		case "tree":
			if len(dirs) >= maxTreeDirs {
				capped = true
				return false
			}
			dirs[e.Path] = true
		case "blob":
			dir, name := path.Split(e.Path)
			if slices.Contains(appMarkers, name) {
				d := strings.TrimSuffix(dir, "/")
				markers[d] = append(markers[d], name)
			}
		}
		return true
	})
	if err != nil {
		return apitypes.GitHubPaths{}, err
	}
	used, err := c.store.ListOrgGitServices(ctx, a.OrgID)
	if err != nil {
		return apitypes.GitHubPaths{}, err
	}
	out := apitypes.GitHubPaths{Repo: r.FullName, Branch: branch, Commit: sha, Roots: []apitypes.GitHubPath{}, Dirs: []string{}, Truncated: truncated || capped}
	for _, d := range slices.Sorted(func(yield func(string) bool) {
		for d := range markers {
			if !yield(d) {
				return
			}
		}
	}) {
		found := markers[d]
		sorted.By(found, func(x, y string) int { return slices.Index(appMarkers, x) - slices.Index(appMarkers, y) })
		out.Roots = append(out.Roots, apitypes.GitHubPath{Path: d, Markers: found, UsedBy: usedBy(used, r, &d)})
	}
	for _, d := range slices.Sorted(func(yield func(string) bool) {
		for d := range dirs {
			if !yield(d) {
				return
			}
		}
	}) {
		if _, root := markers[d]; !root {
			out.Dirs = append(out.Dirs, d)
		}
	}
	return out, nil
}

func (c *Core) orgAppRepo(ctx context.Context, orgID int64, repo string) (repohost.Repo, string, error) {
	name, _, _, err := validGitTarget(repo, "main", "")
	if err != nil {
		return repohost.Repo{}, "", err
	}
	org, err := c.store.GetOrg(ctx, orgID)
	if err != nil {
		return repohost.Repo{}, "", err
	}
	inst, r, err := c.appRepo(ctx, org, name)
	if err != nil {
		return repohost.Repo{}, "", err
	}
	token, err := c.installationToken(ctx, inst.app, inst.id)
	return r, token, err
}

func (c *Core) checkAppTarget(ctx context.Context, token, repo, branch, dir string) error {
	if _, err := c.git.github.BranchHead(ctx, token, repo, branch); CodeOf(err) == apitypes.CodeNotFound {
		return notFound("%s has no branch %s; see its branches with `dock github branches %s`", repo, branch, repo)
	} else if err != nil {
		return err
	}
	if dir == "" {
		return nil
	}
	ok, err := c.git.github.IsDir(ctx, token, repo, branch, dir)
	if err != nil {
		return err
	}
	if !ok {
		return notFound("%s isn't a directory on %s of %s; see its directories with `dock github paths %s --branch %s`", dir, branch, repo, repo, branch)
	}
	return nil
}

func usedBy(rows []store.ListOrgGitServicesRow, r repohost.Repo, dir *string) []string {
	out := []string{}
	for _, row := range rows {
		same := (row.RepoID != 0 && row.RepoID == r.ID) || (row.RepoID == 0 && strings.EqualFold(row.Repo, r.FullName))
		if !same || (dir != nil && row.Dir != *dir) {
			continue
		}
		name := row.Project + "/" + row.Environment + "/" + row.Service
		if dir == nil && row.Dir != "" {
			name += ":" + row.Dir
		}
		out = append(out, name)
	}
	return out
}
