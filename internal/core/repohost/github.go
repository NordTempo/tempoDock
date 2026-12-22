package repohost

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/oneline"
	"github.com/NordTempo/tempoDock/internal/datapanel"
	"github.com/NordTempo/tempoDock/internal/version"
)

// GitHubWeb is GitHub's web origin.
const GitHubWeb = "https://github.com"

const (
	githubAPI = "https://api.github.com"

	// MaxBranches is how many branches Branches returns at most.
	MaxBranches = 100

	maxTree = 16 << 20
)

// GitHub speaks GitHub's REST API, for connections and for the GitHub App.
type GitHub struct {
	d   Deps
	api string
	// web is GitHub's web origin, for the App's OAuth pages (ADR 0066). A
	// GitHub other than github.com (tests' fake) serves both from api.
	web    string
	client *http.Client
}

// NewGitHub is the client of the GitHub whose API is at api; empty means
// github.com.
func NewGitHub(d Deps, api string) GitHub {
	if api == "" {
		return GitHub{d: d, api: githubAPI, web: GitHubWeb, client: &http.Client{}}
	}
	api = strings.TrimSuffix(api, "/")
	return GitHub{d: d, api: api, web: api, client: &http.Client{}}
}

func (g GitHub) do(ctx context.Context, method, path string, cred Cred, what string, body any) (*http.Response, error) {
	return g.doAccept(ctx, method, path, cred, what, body, "application/vnd.github+json")
}

func (g GitHub) doAccept(ctx context.Context, method, path string, cred Cred, what string, body any, accept string) (*http.Response, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, g.api+path, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "tempo-dock/"+version.Version)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if cred.Token != "" {
		req.Header.Set("Authorization", "Bearer "+cred.Token)
	}
	resp, err := g.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, datapanel.Errorf(apitypes.CodeConflict, "could not reach GitHub: %v; try again", redactURL(err))
	}
	if resp.StatusCode/100 == 2 {
		return resp, nil
	}
	defer func() { _ = resp.Body.Close() }()
	return nil, githubError(resp, what, cred)
}

func (g GitHub) call(ctx context.Context, method, path string, cred Cred, what string, v any) error {
	ctx, cancel := context.WithTimeout(ctx, CallTimeout)
	defer cancel()
	resp, err := g.do(ctx, method, path, cred, what, nil)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxJSON)).Decode(v); err != nil {
		return fmt.Errorf("read GitHub's answer for %s: %w", what, err)
	}
	return nil
}

func (g GitHub) sendJSON(ctx context.Context, method, path string, cred Cred, what string, body, v any) error {
	ctx, cancel := context.WithTimeout(ctx, CallTimeout)
	defer cancel()
	resp, err := g.do(ctx, method, path, cred, what, body)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if v == nil {
		_, err = io.Copy(io.Discard, io.LimitReader(resp.Body, maxJSON))
		return err
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxJSON)).Decode(v); err != nil {
		return fmt.Errorf("read GitHub's answer for %s: %w", what, err)
	}
	return nil
}

func githubError(resp *http.Response, what string, cred Cred) error {
	var e struct {
		Message string `json:"message"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 4<<10)).Decode(&e)
	msg := oneline.Clean(e.Message, 200)
	switch {
	case resp.StatusCode == http.StatusUnauthorized && cred.Kind == CredApp:
		return datapanel.Errorf(apitypes.CodeValidation, "GitHub rejected the GitHub App's key (401: %s); if the App was deleted on GitHub, remove it with `dock github app remove` and create a new one", msg)
	case resp.StatusCode == http.StatusUnauthorized && cred.Kind == CredUser:
		return datapanel.Errorf(apitypes.CodeValidation, "GitHub rejected your sign-in for the GitHub App (401: %s); start again with `dock github install`", msg)
	case resp.StatusCode == http.StatusUnauthorized && cred.Kind == CredInstall:
		return datapanel.Errorf(apitypes.CodeValidation, "GitHub rejected the GitHub App's installation token (401: %s); check the installation with `dock github status`", msg)
	case resp.StatusCode == http.StatusUnauthorized:
		return datapanel.Errorf(apitypes.CodeValidation, "GitHub rejected the token (401: %s); set a new one with `dock git connect ... --token-stdin`", msg)
	case resp.StatusCode == http.StatusTooManyRequests,
		resp.StatusCode == http.StatusForbidden && resp.Header.Get("X-RateLimit-Remaining") == "0":
		hint := "wait and try again"
		if cred.Token == "" {
			hint = "add a token (`dock git connect ... --token-stdin`) for a higher limit, or wait"
		}
		return datapanel.Errorf(apitypes.CodeRateLimited, "GitHub's API rate limit was reached; %s", hint)
	case resp.StatusCode == http.StatusForbidden && cred.Kind != CredToken:
		return datapanel.Errorf(apitypes.CodeValidation, "GitHub refused the GitHub App access to %s (403: %s); accept the App's requested permissions on GitHub", what, msg)
	case resp.StatusCode == http.StatusForbidden:
		return datapanel.Errorf(apitypes.CodeValidation, "GitHub refused access to %s (403: %s); the token needs Contents read access, and Commit statuses write for statuses", what, msg)
	case resp.StatusCode == http.StatusNotFound:
		hint := "check the repository and ref; a private repository needs a token with Contents read access (`dock git connect ... --token-stdin`)"
		switch {
		case cred.Kind == CredInstall:
			hint = "check the repository and ref, and that the GitHub App is installed on the repository"
		case cred.Kind == CredApp:
			hint = "check the name, and that the GitHub App is installed there"
		case cred.Token != "":
			hint = "check the repository and ref, and that the token can read the repository"
		}
		return datapanel.Errorf(apitypes.CodeNotFound, "GitHub has no %s, or can't show it (404); %s", what, hint)
	case resp.StatusCode == http.StatusUnprocessableEntity:
		return datapanel.Errorf(apitypes.CodeValidation, "GitHub refused %s (422: %s)", what, msg)
	}
	return datapanel.Errorf(apitypes.CodeConflict, "GitHub returned %d for %s (%s); try again", resp.StatusCode, what, msg)
}

// Commit is the commit ref names: a branch, a tag or a commit ID.
func (g GitHub) Commit(ctx context.Context, repo, ref string, cred Cred) (apitypes.Commit, error) {
	ctx, cancel := context.WithTimeout(ctx, CallTimeout)
	defer cancel()

	resp, err := g.do(ctx, http.MethodGet, "/repos/"+repo+"/commits?per_page=1&sha="+url.QueryEscape(ref), cred, fmt.Sprintf("ref %s in %s", ref, repo), nil)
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
		return apitypes.Commit{}, fmt.Errorf("read GitHub commit: %w", err)
	}
	if len(list) == 0 || !ValidSHA(list[0].SHA) {
		return apitypes.Commit{}, datapanel.Errorf(apitypes.CodeNotFound, "GitHub has no commit for %s in %s", ref, repo)
	}
	c := list[0]
	author := c.Commit.Author.Name
	if c.Author != nil && c.Author.Login != "" {
		author = c.Author.Login
	}
	return apitypes.Commit{SHA: c.SHA, Message: oneline.First(c.Commit.Message), Author: oneline.Clean(author, 100)}, nil
}

// File is the file at p in the commit ref names, or CodeTooLarge when it is
// over limit bytes.
func (g GitHub) File(ctx context.Context, repo, ref, p string, cred Cred, limit int) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, CallTimeout)
	defer cancel()
	resp, err := g.doAccept(ctx, http.MethodGet, "/repos/"+repo+"/contents/"+escapePath(p)+"?ref="+url.QueryEscape(ref),
		cred, p+" at "+ShortSHA(ref)+" in "+repo, nil, "application/vnd.github.raw+json")
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, int64(limit)+1))
	if err != nil {
		return nil, fmt.Errorf("read %s from GitHub: %w", p, err)
	}
	if len(b) > limit {
		return nil, datapanel.Errorf(apitypes.CodeTooLarge, "%s is larger than %d KB", p, limit>>10)
	}
	return b, nil
}

// Tarball is the files under dir of a commit, as Client says.
func (g GitHub) Tarball(ctx context.Context, repo, sha string, cred Cred, dir string) (io.ReadCloser, error) {
	return archiver{g.d}.open(func() (*http.Response, error) {
		return g.do(ctx, http.MethodGet, "/repos/"+repo+"/tarball/"+sha, cred, "commit "+ShortSHA(sha)+" in "+repo, nil)
	}, sha, dir, "GitHub")
}

// Status posts st on a commit.
func (g GitHub) Status(ctx context.Context, repo, sha string, cred Cred, st Status) error {
	st.Description = oneline.Clean(st.Description, 140)
	resp, err := g.do(ctx, http.MethodPost, "/repos/"+repo+"/statuses/"+sha, cred, "commit "+ShortSHA(sha)+" in "+repo, st)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxJSON))
	return resp.Body.Close()
}

// Repo describes a repository, as an installation's token sees it.
func (g GitHub) Repo(ctx context.Context, token, repo string) (Repo, error) {
	var out Repo
	err := g.call(ctx, http.MethodGet, "/repos/"+repo, Cred{token, CredInstall}, "repository "+repo, &out)
	return out, err
}

// Branches names a repository's branches, at most MaxBranches.
func (g GitHub) Branches(ctx context.Context, token, repo string) ([]string, error) {
	var out []struct {
		Name string `json:"name"`
	}
	if err := g.call(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/branches?per_page=%d", repo, MaxBranches),
		Cred{token, CredInstall}, "the branches of "+repo, &out); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(out))
	for _, b := range out {
		names = append(names, b.Name)
	}
	return names, nil
}

// BranchHead is the ID of a branch's newest commit.
func (g GitHub) BranchHead(ctx context.Context, token, repo, branch string) (string, error) {
	var out struct {
		Commit struct {
			SHA string `json:"sha"`
		} `json:"commit"`
	}
	if err := g.call(ctx, http.MethodGet, "/repos/"+repo+"/branches/"+escapePath(branch),
		Cred{token, CredInstall}, "branch "+branch+" of "+repo, &out); err != nil {
		return "", err
	}
	if !ValidSHA(out.Commit.SHA) {
		return "", fmt.Errorf("GitHub described branch %s of %s without a commit", branch, repo)
	}
	return out.Commit.SHA, nil
}

// IsDir reports whether dir is a directory on a branch; false when nothing
// is there.
func (g GitHub) IsDir(ctx context.Context, token, repo, branch, dir string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, CallTimeout)
	defer cancel()
	resp, err := g.do(ctx, http.MethodGet, "/repos/"+repo+"/contents/"+escapePath(dir)+"?ref="+url.QueryEscape(branch),
		Cred{token, CredInstall}, dir+" in "+repo, nil)
	if datapanel.CodeOf(err) == apitypes.CodeNotFound {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = resp.Body.Close() }()
	r := bufio.NewReader(resp.Body)
	for {
		b, err := r.ReadByte()
		if err != nil {
			return false, fmt.Errorf("read GitHub's answer for %s in %s: %w", dir, repo, err)
		}
		if b != ' ' && b != '\n' && b != '\r' && b != '\t' {
			return b == '[', nil
		}
	}
}

// TreeEntry is a file (blob), directory (tree) or submodule (commit).
type TreeEntry struct {
	Path string `json:"path"`
	Type string `json:"type"`
}

// Tree calls visit with every file and directory of a commit until it
// returns false. GitHub cuts a very large tree short, and Tree then reports
// true.
func (g GitHub) Tree(ctx context.Context, token, repo, sha string, visit func(TreeEntry) bool) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, CallTimeout)
	defer cancel()
	what := "the files of " + repo + " at " + ShortSHA(sha)
	resp, err := g.do(ctx, http.MethodGet, "/repos/"+repo+"/git/trees/"+sha+"?recursive=1", Cred{token, CredInstall}, what, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = resp.Body.Close() }()
	dec := json.NewDecoder(io.LimitReader(resp.Body, maxTree))
	bad := func(err error) (bool, error) { return false, fmt.Errorf("read GitHub's answer for %s: %w", what, err) }
	if err := expectDelim(dec, '{'); err != nil {
		return bad(err)
	}
	truncated := false
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return bad(err)
		}
		switch key {
		case "tree":
			if err := expectDelim(dec, '['); err != nil {
				return bad(err)
			}
			for dec.More() {
				var e TreeEntry
				if err := dec.Decode(&e); err != nil {
					return bad(err)
				}
				if !visit(e) {

					return truncated, nil
				}
			}
			if err := expectDelim(dec, ']'); err != nil {
				return bad(err)
			}
		case "truncated":
			if err := dec.Decode(&truncated); err != nil {
				return bad(err)
			}
		default:
			var skip json.RawMessage
			if err := dec.Decode(&skip); err != nil {
				return bad(err)
			}
		}
	}
	return truncated, nil
}

func expectDelim(dec *json.Decoder, d json.Delim) error {
	t, err := dec.Token()
	if err != nil {
		return err
	}
	if t != d {
		return fmt.Errorf("expected %v, got %v", d, t)
	}
	return nil
}

const maxCompareFiles = 300

// ChangedFiles lists the files that differ between two commits, the old
// name of a renamed one too; false when GitHub can't say, or lists too few
// of them to know.
func (g GitHub) ChangedFiles(ctx context.Context, repo, baseRef, head string, cred Cred) ([]string, bool) {
	var out struct {
		Files *[]struct {
			Filename         string `json:"filename"`
			PreviousFilename string `json:"previous_filename"`
		} `json:"files"`
	}
	if err := g.call(ctx, http.MethodGet, "/repos/"+repo+"/compare/"+escapePath(baseRef)+"..."+head, cred, "the changes of "+ShortSHA(head)+" in "+repo, &out); err != nil {
		return nil, false
	}
	if out.Files == nil || len(*out.Files) >= maxCompareFiles {
		return nil, false
	}
	var files []string
	for _, f := range *out.Files {
		files = append(files, f.Filename)
		if f.PreviousFilename != "" {
			files = append(files, f.PreviousFilename)
		}
	}
	return files, true
}

// Comment is a comment on a pull request.
type Comment struct {
	ID   int64  `json:"id"`
	Body string `json:"body"`
}

// Comments lists the first comments of a pull request.
func (g GitHub) Comments(ctx context.Context, repo string, number int64, cred Cred) ([]Comment, error) {
	var out []Comment
	err := g.sendJSON(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/issues/%d/comments?per_page=100", repo, number), cred,
		fmt.Sprintf("pull request #%d in %s", number, repo), nil, &out)
	return out, err
}

// CreateComment comments on a pull request and returns the comment's ID.
func (g GitHub) CreateComment(ctx context.Context, repo string, number int64, cred Cred, body string) (int64, error) {
	var out Comment
	err := g.sendJSON(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/issues/%d/comments", repo, number), cred,
		fmt.Sprintf("pull request #%d in %s", number, repo), map[string]string{"body": body}, &out)
	return out.ID, err
}

// EditComment replaces a comment's text.
func (g GitHub) EditComment(ctx context.Context, repo string, id int64, cred Cred, body string) error {
	return g.sendJSON(ctx, http.MethodPatch, fmt.Sprintf("/repos/%s/issues/comments/%d", repo, id), cred,
		fmt.Sprintf("comment %d in %s", id, repo), map[string]string{"body": body}, nil)
}

// Repo is a repository as GitHub describes it.
type Repo struct {
	ID            int64  `json:"id"`
	FullName      string `json:"full_name"`
	DefaultBranch string `json:"default_branch"`
	Private       bool   `json:"private"`

	PushedAt *time.Time `json:"pushed_at"`
}

func escapePath(p string) string {
	parts := strings.Split(p, "/")
	for i, s := range parts {
		parts[i] = url.PathEscape(s)
	}
	return strings.Join(parts, "/")
}
