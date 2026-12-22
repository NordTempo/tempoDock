package repohost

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
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/oneline"
	"github.com/NordTempo/tempoDock/internal/datapanel"
	"github.com/NordTempo/tempoDock/internal/egress"
	"github.com/NordTempo/tempoDock/internal/version"
)

// HTTPClient reads from GitLab and Gitea hosts. A host's address is
// what an org's member typed, so it never reaches private addresses
// unless the operator allows them for apps ([network] allow_private),
// nor this server or cloud metadata (egress.Guard).
func HTTPClient(g *egress.Guard) *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			Proxy:               nil,
			DialContext:         (&net.Dialer{Timeout: CallTimeout, Control: g.Control}).DialContext,
			TLSHandshakeTimeout: CallTimeout,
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

// forge is the part GitLab's and Gitea's APIs share: a base URL, a
// token header and errors in Dock's words.
type forge struct {
	d Deps
	// name is "GitLab at gitlab.com", for messages.
	name string
	kind apitypes.GitProvider
	// api is the API's root URL; auth the Authorization scheme a token
	// goes with.
	api, auth string
	client    *http.Client
}

func newForge(d Deps, kind apitypes.GitProvider, name, hostURL, api, auth string, hc *http.Client) forge {
	if u, _ := url.Parse(hostURL); u != nil {
		name += " at " + u.Host
	}
	return forge{d: d, name: name, kind: kind, api: hostURL + api, auth: auth, client: hc}
}

func (f forge) do(ctx context.Context, method, path string, cred Cred, what string, body any) (*http.Response, error) {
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
	if cred.Token != "" {
		req.Header.Set("Authorization", f.auth+cred.Token)
	}
	resp, err := f.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if _, refused := errors.AsType[egress.Refused](err); refused {
			return nil, datapanel.Errorf(apitypes.CodeValidation, "%s: %v", f.name, err)
		}
		return nil, datapanel.Errorf(apitypes.CodeConflict, "could not reach %s: %v; try again", f.name, redactURL(err))
	}
	if resp.StatusCode/100 == 2 {
		return resp, nil
	}
	defer func() { _ = resp.Body.Close() }()
	return nil, f.error(resp, what, cred)
}

func (f forge) error(resp *http.Response, what string, cred Cred) error {
	var e struct {
		Message any `json:"message"`
		Error   any `json:"error"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 4<<10)).Decode(&e)
	msg := oneline.Clean(fmt.Sprint(cmpAny(e.Message, e.Error)), 200)
	scopes := "read_api (api for commit statuses)"
	if f.kind == apitypes.Gitea {
		scopes = "repository read (write for commit statuses)"
	}
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return datapanel.Errorf(apitypes.CodeValidation, "%s rejected the token (401: %s); set a new one with `dock git connect ... --token-stdin`", f.name, msg)
	case resp.StatusCode == http.StatusTooManyRequests:
		return datapanel.Errorf(apitypes.CodeRateLimited, "%s's API rate limit was reached; wait and try again", f.name)
	case resp.StatusCode == http.StatusForbidden:
		return datapanel.Errorf(apitypes.CodeValidation, "%s refused access to %s (403: %s); the token needs %s", f.name, what, msg, scopes)
	case resp.StatusCode == http.StatusNotFound:
		hint := "a private repository needs an access token with " + scopes + " (`dock git connect ... --token-stdin`)"
		if cred.Token != "" {
			hint = "and that the token can read the repository"
		}
		return datapanel.Errorf(apitypes.CodeNotFound, "%s has no %s, or can't show it (404); check the repository and ref, %s", f.name, what, hint)
	case resp.StatusCode/100 == 4:
		return datapanel.Errorf(apitypes.CodeValidation, "%s refused %s (%d: %s)", f.name, what, resp.StatusCode, msg)
	}
	return datapanel.Errorf(apitypes.CodeConflict, "%s returned %d for %s (%s); try again", f.name, resp.StatusCode, what, msg)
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

// gitLab speaks GitLab's REST API (v4).
type gitLab struct{ forge }

// NewGitLab is the client of the GitLab at hostURL, read through hc
// (HTTPClient).
func NewGitLab(d Deps, hostURL string, hc *http.Client) Client {
	return gitLab{newForge(d, apitypes.GitLab, "GitLab", hostURL, "/api/v4", "Bearer ", hc)}
}

// gitlabID escapes a project path or ref for a URL path segment, slashes
// included, as GitLab's API wants them.
func gitlabID(s string) string { return strings.ReplaceAll(url.PathEscape(s), "/", "%2F") }

func (g gitLab) Commit(ctx context.Context, repo, ref string, cred Cred) (apitypes.Commit, error) {
	ctx, cancel := context.WithTimeout(ctx, CallTimeout)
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
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxJSON)).Decode(&c); err != nil {
		return apitypes.Commit{}, fmt.Errorf("read %s's commit: %w", g.name, err)
	}
	if !ValidSHA(c.ID) {
		return apitypes.Commit{}, datapanel.Errorf(apitypes.CodeNotFound, "%s has no commit for %s in %s", g.name, ref, repo)
	}
	return apitypes.Commit{SHA: c.ID, Message: oneline.First(c.Message), Author: oneline.Clean(c.AuthorName, 100)}, nil
}

func (g gitLab) Tarball(ctx context.Context, repo, sha string, cred Cred, dir string) (io.ReadCloser, error) {
	return archiver{g.d}.open(func() (*http.Response, error) {
		return g.do(ctx, http.MethodGet, "/projects/"+gitlabID(repo)+"/repository/archive.tar.gz?sha="+url.QueryEscape(sha), cred, "commit "+ShortSHA(sha)+" in "+repo, nil)
	}, sha, dir, g.name)
}

// gitlabStates maps a GitHub commit state to GitLab's: GitLab has no
// error, and pending is a job waiting; Dock posts pending while it
// deploys.
var gitlabStates = map[string]string{"pending": "running", "success": "success", "failure": "failed", "error": "failed"}

func (g gitLab) Status(ctx context.Context, repo, sha string, cred Cred, st Status) error {
	body := map[string]string{
		"state": gitlabStates[st.State], "name": st.Context, "description": oneline.Clean(st.Description, 140),
	}
	if st.TargetURL != "" {
		body["target_url"] = st.TargetURL
	}
	resp, err := g.do(ctx, http.MethodPost, "/projects/"+gitlabID(repo)+"/statuses/"+sha, cred, "commit "+ShortSHA(sha)+" in "+repo, body)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxJSON))
	return resp.Body.Close()
}

// gitea speaks Gitea's API (v1), which Forgejo serves too.
type gitea struct{ forge }

// NewGitea is the client of the Gitea or Forgejo at hostURL, read through
// hc (HTTPClient).
func NewGitea(d Deps, hostURL string, hc *http.Client) Client {
	return gitea{newForge(d, apitypes.Gitea, "Gitea", hostURL, "/api/v1", "token ", hc)}
}

func (g gitea) Commit(ctx context.Context, repo, ref string, cred Cred) (apitypes.Commit, error) {
	ctx, cancel := context.WithTimeout(ctx, CallTimeout)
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
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxJSON)).Decode(&list); err != nil {
		return apitypes.Commit{}, fmt.Errorf("read %s's commit: %w", g.name, err)
	}
	if len(list) == 0 || !ValidSHA(list[0].SHA) {
		return apitypes.Commit{}, datapanel.Errorf(apitypes.CodeNotFound, "%s has no commit for %s in %s", g.name, ref, repo)
	}
	c := list[0]
	author := c.Commit.Author.Name
	if c.Author != nil && c.Author.Login != "" {
		author = c.Author.Login
	}
	return apitypes.Commit{SHA: c.SHA, Message: oneline.First(c.Commit.Message), Author: oneline.Clean(author, 100)}, nil
}

func (g gitea) Tarball(ctx context.Context, repo, sha string, cred Cred, dir string) (io.ReadCloser, error) {
	return archiver{g.d}.open(func() (*http.Response, error) {
		return g.do(ctx, http.MethodGet, "/repos/"+repo+"/archive/"+sha+".tar.gz", cred, "commit "+ShortSHA(sha)+" in "+repo, nil)
	}, sha, dir, g.name)
}

func (g gitea) Status(ctx context.Context, repo, sha string, cred Cred, st Status) error {
	st.Description = oneline.Clean(st.Description, 140)
	resp, err := g.do(ctx, http.MethodPost, "/repos/"+repo+"/statuses/"+sha, cred, "commit "+ShortSHA(sha)+" in "+repo, st)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxJSON))
	return resp.Body.Close()
}
