package core

import (
	"net/url"
	"regexp"
	"strings"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/repohost"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Repositories on GitLab and on Gitea or Forgejo (ADR
// 2026-12-15-git-hosts). A connection there is a webhook connection: its
// own webhook (git_hook.go) and optional access token. Dock reads the
// commit's archive and posts commit statuses through the host's API
// (internal/core/repohost); everything else (the queue, the worker, the
// build) is the same as for GitHub.

// hostOf is the API a connection's repository is read through.
func (c *Core) hostOf(conn store.GitConnection) repohost.Client {
	switch apitypes.GitProvider(conn.Provider) {
	case apitypes.GitLab:
		return repohost.NewGitLab(c.repoDeps(), conn.HostUrl, c.git.hostClient)
	case apitypes.Gitea:
		return repohost.NewGitea(c.repoDeps(), conn.HostUrl, c.git.hostClient)
	default:
		return c.git.github
	}
}

func (c *Core) repoDeps() repohost.Deps { return repohost.Deps{Go: c.goCaught} }

// gitAddress is how a project file names a connection's repository:
// owner/repo on GitHub, else its address, what its host runs and, for a
// host served under a path, the host's address.
func gitAddress(provider, hostURL, repo string) (address string, p apitypes.GitProvider, host string) {
	if p = apitypes.GitProvider(provider); p == apitypes.GitHub || p == "" {
		return repo, "", ""
	}
	hostURL = strings.TrimRight(hostURL, "/")
	if u, err := url.Parse(hostURL); err == nil && u.Path != "" {
		host = hostURL
	}
	return hostURL + "/" + repo, p, host
}

// cleartextTokens says whether a token may go to an http:// host: only
// where the operator lets Dock reach private addresses (a homelab's LAN).
func (c *Core) cleartextTokens() bool {
	return len(c.git.hosts.Allow) > 0 || c.git.hosts.Loopback()
}

// AllowLoopbackGitHosts lets GitLab and Gitea hosts be this server's own
// addresses, which they never may in production. For tests whose fake
// hosts listen on 127.0.0.1.
func (c *Core) AllowLoopbackGitHosts(allow bool) { c.git.hosts.AllowLoopback(allow) }

// gitRepoTarget is where a connection's repository lives.
type gitRepoTarget struct {
	provider apitypes.GitProvider
	// host is the host's base URL; empty for github.com.
	host string
	repo string
}

var knownHosts = map[string]apitypes.GitProvider{
	"github.com":   apitypes.GitHub,
	"gitlab.com":   apitypes.GitLab,
	"codeberg.org": apitypes.Gitea,
	"gitea.com":    apitypes.Gitea,
}

var (
	gitlabSegment = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,254}$`)
	giteaSegment  = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}$`)
)

// parseGitRepo reads a connect request's repository, host and provider
// (a repository address gives the host; a known host its provider), with
// the existing connection, if any, filling in what the request leaves
// out.
func (c *Core) parseGitRepo(req apitypes.GitConnectRequest, old *store.GitConnection) (gitRepoTarget, error) {
	repo := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSpace(req.Repo), "/"), ".git")
	host := strings.TrimSuffix(strings.TrimSpace(req.Host), "/")
	provider := req.Provider
	if provider != "" && provider != apitypes.GitHub && provider != apitypes.GitLab && provider != apitypes.Gitea {
		return gitRepoTarget{}, invalid("provider %q is not github, gitlab or gitea (Gitea and Forgejo)", provider)
	}
	if strings.Contains(repo, "://") {
		u, err := parseHostURL(repo)
		if err != nil {
			return gitRepoTarget{}, err
		}
		full := u.Scheme + "://" + u.Host + u.Path
		switch {
		case host == "":
			host, repo = u.Scheme+"://"+u.Host, strings.Trim(u.Path, "/")
		case strings.HasPrefix(strings.ToLower(full), strings.ToLower(host)+"/"):
			repo = strings.Trim(full[len(host):], "/")
		default:
			return gitRepoTarget{}, invalid("%s is not on the host %s", repo, host)
		}
	}
	if host == "" {
		switch {
		case old != nil && (provider == "" || provider == apitypes.GitProvider(old.Provider)):
			host, provider = old.HostUrl, apitypes.GitProvider(old.Provider)
		case provider == apitypes.GitLab:
			host = "https://gitlab.com"
		case provider == apitypes.Gitea:
			return gitRepoTarget{}, invalid("a Gitea or Forgejo repository needs its host: pass the repository's address, like https://codeberg.org/acme/shop")
		}
	}
	t := gitRepoTarget{provider: provider, repo: repo}
	if host != "" {
		u, err := parseHostURL(host)
		if err != nil {
			return gitRepoTarget{}, err
		}
		t.host = u.Scheme + "://" + strings.ToLower(u.Host) + strings.TrimSuffix(u.Path, "/")
		known, ok := knownHosts[strings.ToLower(u.Host)]
		switch {
		case t.provider == "" && ok && u.Path == "":
			t.provider = known
		case t.provider == "" && old != nil && old.HostUrl == t.host:
			t.provider = apitypes.GitProvider(old.Provider)
		case t.provider == "":
			return gitRepoTarget{}, invalid("Dock can't tell what %s runs; pass the provider: gitlab, or gitea for Gitea and Forgejo", u.Host)
		}
		if err := c.git.hosts.HostErr(u.Hostname()); err != nil {
			return gitRepoTarget{}, invalid("%v", err)
		}
	}
	if t.provider == "" {
		t.provider = apitypes.GitHub
	}
	if t.provider == apitypes.GitHub {
		if t.host != "" && t.host != "https://github.com" {
			return gitRepoTarget{}, invalid("GitHub repositories are on https://github.com; GitHub Enterprise hosts aren't supported")
		}
		t.host = ""
		return t, nil
	}
	return t, validHostRepo(t)
}

func parseHostURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, invalid("%q is not a repository or host address; use one like https://gitlab.com/acme/shop", raw)
	}
	return u, nil
}

func validHostRepo(t gitRepoTarget) error {
	parts := strings.Split(t.repo, "/")
	switch t.provider {
	case apitypes.GitLab:
		ok := len(parts) >= 2 && len(parts) <= 20 && len(t.repo) <= 255
		for _, p := range parts {
			ok = ok && gitlabSegment.MatchString(p) && !strings.HasSuffix(p, ".git") && !strings.HasSuffix(p, ".atom")
		}
		if !ok {
			return invalid("%q is not a GitLab project path; use group/project, with any subgroups between", t.repo)
		}
	case apitypes.Gitea:
		ok := len(parts) == 2
		for _, p := range parts {
			ok = ok && giteaSegment.MatchString(p) && p != "." && p != ".."
		}
		if !ok {
			return invalid("%q is not a repository; use owner/name", t.repo)
		}
	default:
	}
	return nil
}
