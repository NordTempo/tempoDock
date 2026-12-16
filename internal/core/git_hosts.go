package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/egress"
	"github.com/NordTempo/tempoDock/internal/store"
	"github.com/NordTempo/tempoDock/internal/version"
)

// Repositories on GitLab and on Gitea or Forgejo (ADR
// 2026-12-15-git-hosts). A connection there is a webhook connection: its
// own webhook (git_hook.go) and optional access token. Dock reads the
// commit's archive and posts commit statuses through the host's API,
// which this file speaks; everything else (the queue, the worker, the
// build) is the same as for GitHub.

// gitHost is what the git worker needs from a repository's host.
type gitHost interface {
	commit(ctx context.Context, repo, ref string, cred githubCred) (apitypes.Commit, error)
	tarball(ctx context.Context, repo, sha string, cred githubCred, dir string) (io.ReadCloser, error)
	status(ctx context.Context, repo, sha string, cred githubCred, st githubStatus) error
}

// hostOf is the API a connection's repository is read through.
func (c *Core) hostOf(conn store.GitConnection) gitHost {
	switch apitypes.GitProvider(conn.Provider) {
	case apitypes.GitLab:
		return gitlabClient{c.forge(conn, "GitLab", "/api/v4", "Bearer ")}
	case apitypes.Gitea:
		return giteaClient{c.forge(conn, "Gitea", "/api/v1", "token ")}
	default:
		return c.git.github
	}
}

func (c *Core) forge(conn store.GitConnection, kind, api, auth string) forgeClient {
	u, _ := url.Parse(conn.HostUrl)
	name := kind
	if u != nil {
		name += " at " + u.Host
	}
	return forgeClient{name: name, kind: apitypes.GitProvider(conn.Provider), api: conn.HostUrl + api, auth: auth, client: c.git.hostClient}
}

// newHostClient reads from GitLab and Gitea hosts. A host's address is
// what an org's member typed, so it never reaches private addresses
// unless the operator allows them for apps ([network] allow_private),
// nor this server or cloud metadata (egress.Guard).
func newHostClient(g *egress.Guard) *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			Proxy:               nil,
			DialContext:         (&net.Dialer{Timeout: githubCallTimeout, Control: g.Control}).DialContext,
			TLSHandshakeTimeout: githubCallTimeout,
			ForceAttemptHTTP2:   true,
			MaxIdleConns:        16,
			IdleConnTimeout:     90 * time.Second,
		},
		CheckRedirect: keepAuthOnOrigin,
	}
}

// keepAuthOnOrigin follows up to 10 redirects and sends the token only
// to the scheme and host the first request went to.
func keepAuthOnOrigin(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	if first := via[0].URL; req.URL.Scheme != first.Scheme || req.URL.Host != first.Host {
		req.Header.Del("Authorization")
	}
	return nil
}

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

// forgeClient is the part GitLab's and Gitea's APIs share: a base URL, a
// token header and errors in Dock's words.
type forgeClient struct {
	// name is "GitLab at gitlab.com", for messages.
	name string
	kind apitypes.GitProvider
	// api is the API's root URL; auth the Authorization scheme a token
	// goes with.
	api, auth string
	client    *http.Client
}

func (f forgeClient) do(ctx context.Context, method, path string, cred githubCred, what string, body any) (*http.Response, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, f.api+path, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "tempo-dock/"+version.Version)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if cred.token != "" {
		req.Header.Set("Authorization", f.auth+cred.token)
	}
	resp, err := f.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if _, refused := errors.AsType[egress.Refused](err); refused {
			return nil, invalid("%s: %v", f.name, err)
		}
		return nil, errf(apitypes.CodeConflict, "could not reach %s: %v; try again", f.name, redactURL(err))
	}
	if resp.StatusCode/100 == 2 {
		return resp, nil
	}
	defer func() { _ = resp.Body.Close() }()
	return nil, f.error(resp, what, cred)
}

func (f forgeClient) error(resp *http.Response, what string, cred githubCred) error {
	var e struct {
		Message any `json:"message"`
		Error   any `json:"error"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 4<<10)).Decode(&e)
	msg := cleanLine(fmt.Sprint(cmpAny(e.Message, e.Error)), 200)
	scopes := "read_api (api for commit statuses)"
	if f.kind == apitypes.Gitea {
		scopes = "repository read (write for commit statuses)"
	}
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return invalid("%s rejected the token (401: %s); set a new one with `dock git connect ... --token-stdin`", f.name, msg)
	case resp.StatusCode == http.StatusTooManyRequests:
		return errf(apitypes.CodeRateLimited, "%s's API rate limit was reached; wait and try again", f.name)
	case resp.StatusCode == http.StatusForbidden:
		return invalid("%s refused access to %s (403: %s); the token needs %s", f.name, what, msg, scopes)
	case resp.StatusCode == http.StatusNotFound:
		hint := "a private repository needs an access token with " + scopes + " (`dock git connect ... --token-stdin`)"
		if cred.token != "" {
			hint = "and that the token can read the repository"
		}
		return notFound("%s has no %s, or can't show it (404); check the repository and ref, %s", f.name, what, hint)
	case resp.StatusCode/100 == 4:
		return invalid("%s refused %s (%d: %s)", f.name, what, resp.StatusCode, msg)
	}
	return errf(apitypes.CodeConflict, "%s returned %d for %s (%s); try again", f.name, resp.StatusCode, what, msg)
}

func cmpAny(a, b any) any {
	if a != nil {
		return a
	}
	if b != nil {
		return b
	}
	return ""
}

// gitlabClient speaks GitLab's REST API (v4).
type gitlabClient struct{ forgeClient }

// gitlabID escapes a project path or ref for a URL path segment, slashes
// included, as GitLab's API wants them.
func gitlabID(s string) string { return strings.ReplaceAll(url.PathEscape(s), "/", "%2F") }

func (g gitlabClient) commit(ctx context.Context, repo, ref string, cred githubCred) (apitypes.Commit, error) {
	ctx, cancel := context.WithTimeout(ctx, githubCallTimeout)
	defer cancel()
	resp, err := g.do(ctx, http.MethodGet, "/projects/"+gitlabID(repo)+"/repository/commits/"+gitlabID(ref), cred, fmt.Sprintf("ref %s in %s", ref, repo), nil)
	if err != nil {
		return apitypes.Commit{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	var c struct {
		ID         string `json:"id"`
		Message    string `json:"message"`
		AuthorName string `json:"author_name"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxGitHubJSON)).Decode(&c); err != nil {
		return apitypes.Commit{}, fmt.Errorf("read %s's commit: %w", g.name, err)
	}
	if !shaRe.MatchString(c.ID) {
		return apitypes.Commit{}, notFound("%s has no commit for %s in %s", g.name, ref, repo)
	}
	return apitypes.Commit{SHA: c.ID, Message: firstLine(c.Message), Author: cleanLine(c.AuthorName, 100)}, nil
}

func (g gitlabClient) tarball(ctx context.Context, repo, sha string, cred githubCred, dir string) (io.ReadCloser, error) {
	return rerootedArchive(func() (*http.Response, error) {
		return g.do(ctx, http.MethodGet, "/projects/"+gitlabID(repo)+"/repository/archive.tar.gz?sha="+url.QueryEscape(sha), cred, "commit "+shortSHA(sha)+" in "+repo, nil)
	}, sha, dir, g.name)
}

// gitlabStates maps a GitHub commit state to GitLab's: GitLab has no
// error, and pending is a job waiting; Dock posts pending while it
// deploys.
var gitlabStates = map[string]string{"pending": "running", "success": "success", "failure": "failed", "error": "failed"}

func (g gitlabClient) status(ctx context.Context, repo, sha string, cred githubCred, st githubStatus) error {
	body := map[string]string{
		"state": gitlabStates[st.State], "name": st.Context, "description": cleanLine(st.Description, 140),
	}
	if st.TargetURL != "" {
		body["target_url"] = st.TargetURL
	}
	resp, err := g.do(ctx, http.MethodPost, "/projects/"+gitlabID(repo)+"/statuses/"+sha, cred, "commit "+shortSHA(sha)+" in "+repo, body)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxGitHubJSON))
	return resp.Body.Close()
}

// giteaClient speaks Gitea's API (v1), which Forgejo serves too.
type giteaClient struct{ forgeClient }

func (g giteaClient) commit(ctx context.Context, repo, ref string, cred githubCred) (apitypes.Commit, error) {
	ctx, cancel := context.WithTimeout(ctx, githubCallTimeout)
	defer cancel()
	resp, err := g.do(ctx, http.MethodGet, "/repos/"+repo+"/commits?limit=1&stat=false&verification=false&files=false&sha="+url.QueryEscape(ref), cred, fmt.Sprintf("ref %s in %s", ref, repo), nil)
	if err != nil {
		return apitypes.Commit{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	var list []struct {
		SHA    string `json:"sha"`
		Commit struct {
			Message string `json:"message"`
			Author  struct {
				Name string `json:"name"`
			} `json:"author"`
		} `json:"commit"`
		Author *struct {
			Login string `json:"login"`
		} `json:"author"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxGitHubJSON)).Decode(&list); err != nil {
		return apitypes.Commit{}, fmt.Errorf("read %s's commit: %w", g.name, err)
	}
	if len(list) == 0 || !shaRe.MatchString(list[0].SHA) {
		return apitypes.Commit{}, notFound("%s has no commit for %s in %s", g.name, ref, repo)
	}
	c := list[0]
	author := c.Commit.Author.Name
	if c.Author != nil && c.Author.Login != "" {
		author = c.Author.Login
	}
	return apitypes.Commit{SHA: c.SHA, Message: firstLine(c.Commit.Message), Author: cleanLine(author, 100)}, nil
}

func (g giteaClient) tarball(ctx context.Context, repo, sha string, cred githubCred, dir string) (io.ReadCloser, error) {
	return rerootedArchive(func() (*http.Response, error) {
		return g.do(ctx, http.MethodGet, "/repos/"+repo+"/archive/"+sha+".tar.gz", cred, "commit "+shortSHA(sha)+" in "+repo, nil)
	}, sha, dir, g.name)
}

func (g giteaClient) status(ctx context.Context, repo, sha string, cred githubCred, st githubStatus) error {
	st.Description = cleanLine(st.Description, 140)
	resp, err := g.do(ctx, http.MethodPost, "/repos/"+repo+"/statuses/"+sha, cred, "commit "+shortSHA(sha)+" in "+repo, st)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxGitHubJSON))
	return resp.Body.Close()
}
