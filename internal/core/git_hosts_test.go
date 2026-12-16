package core

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/store"
)

func TestParseGitRepo(t *testing.T) {
	h := newHarness(t)
	gl := &store.GitConnection{Provider: "gitlab", HostUrl: "https://git.example.com"}
	for name, tc := range map[string]struct {
		req  apitypes.GitConnectRequest
		old  *store.GitConnection
		want gitRepoTarget
		err  string
	}{
		"github name":       {req: apitypes.GitConnectRequest{Repo: "acme/shop"}, want: gitRepoTarget{apitypes.GitHub, "", "acme/shop"}},
		"github address":    {req: apitypes.GitConnectRequest{Repo: "https://github.com/acme/shop.git"}, want: gitRepoTarget{apitypes.GitHub, "", "acme/shop"}},
		"gitlab.com":        {req: apitypes.GitConnectRequest{Repo: "https://gitlab.com/acme/platform/shop"}, want: gitRepoTarget{apitypes.GitLab, "https://gitlab.com", "acme/platform/shop"}},
		"gitlab by name":    {req: apitypes.GitConnectRequest{Repo: "acme/shop", Provider: apitypes.GitLab}, want: gitRepoTarget{apitypes.GitLab, "https://gitlab.com", "acme/shop"}},
		"codeberg":          {req: apitypes.GitConnectRequest{Repo: "https://Codeberg.org/acme/shop/"}, want: gitRepoTarget{apitypes.Gitea, "https://codeberg.org", "acme/shop"}},
		"own host":          {req: apitypes.GitConnectRequest{Repo: "https://git.example.com/acme/shop", Provider: apitypes.Gitea}, want: gitRepoTarget{apitypes.Gitea, "https://git.example.com", "acme/shop"}},
		"host under a path": {req: apitypes.GitConnectRequest{Repo: "https://example.com/git/acme/shop", Host: "https://example.com/git", Provider: apitypes.Gitea}, want: gitRepoTarget{apitypes.Gitea, "https://example.com/git", "acme/shop"}},
		"kept host":         {req: apitypes.GitConnectRequest{Repo: "acme/api"}, old: gl, want: gitRepoTarget{apitypes.GitLab, "https://git.example.com", "acme/api"}},
		"unknown host":      {req: apitypes.GitConnectRequest{Repo: "https://git.example.com/acme/shop"}, err: "can't tell what git.example.com runs"},
		"gitea needs host":  {req: apitypes.GitConnectRequest{Repo: "acme/shop", Provider: apitypes.Gitea}, err: "needs its host"},
		"gitea subgroup":    {req: apitypes.GitConnectRequest{Repo: "https://codeberg.org/a/b/c"}, err: "use owner/name"},
		"gitlab one part":   {req: apitypes.GitConnectRequest{Repo: "https://gitlab.com/shop"}, err: "not a GitLab project path"},
		"enterprise":        {req: apitypes.GitConnectRequest{Repo: "https://github.example.com/acme/shop", Provider: apitypes.GitHub}, err: "Enterprise"},
		"private address":   {req: apitypes.GitConnectRequest{Repo: "http://192.168.1.9/acme/shop", Provider: apitypes.Gitea}, err: "private address"},
		"credentials":       {req: apitypes.GitConnectRequest{Repo: "https://user:pw@gitlab.com/acme/shop"}, err: "not a repository or host address"},
	} {
		got, err := h.c.parseGitRepo(tc.req, tc.old)
		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("%s: %+v, %v; want %q", name, got, err, tc.err)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("%s: %+v, %v; want %+v", name, got, err, tc.want)
		}
	}
}

// fakeForge serves the GitLab and Gitea API calls push-to-deploy makes
// for acme/shop.
type fakeForge struct {
	*httptest.Server
	mu sync.Mutex
	// statuses are "<sha7> <state> <context>" as posted; auth the
	// Authorization header of every request.
	statuses, auth []string
}

func newFakeForge(t *testing.T) *fakeForge {
	f := &fakeForge{}
	archive := func(w http.ResponseWriter, top string) {
		gz := gzip.NewWriter(w)
		tw := tar.NewWriter(gz)
		for name, body := range map[string]string{"Dockerfile": "FROM scratch", "dock.toml": "[deploy]\nport = 3000\n"} {
			_ = tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: top + name, Mode: 0o644, Size: int64(len(body))})
			_, _ = tw.Write([]byte(body))
		}
		_ = tw.Close()
		_ = gz.Close()
	}
	status := func(r *http.Request, state string) {
		f.mu.Lock()
		f.statuses = append(f.statuses, r.PathValue("sha")[:7]+" "+state)
		f.mu.Unlock()
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v4/projects/acme%2Fplatform%2Fshop/repository/archive.tar.gz", func(w http.ResponseWriter, r *http.Request) {
		archive(w, "shop-"+r.URL.Query().Get("sha")+"/")
	})
	mux.HandleFunc("POST /api/v4/projects/acme%2Fplatform%2Fshop/statuses/{sha}", func(w http.ResponseWriter, r *http.Request) {
		var st map[string]string
		_ = json.NewDecoder(r.Body).Decode(&st)
		status(r, st["state"]+" "+st["name"])
	})
	mux.HandleFunc("GET /api/v1/repos/acme/shop/archive/{file}", func(w http.ResponseWriter, r *http.Request) { archive(w, "shop/") })
	mux.HandleFunc("POST /api/v1/repos/acme/shop/statuses/{sha}", func(w http.ResponseWriter, r *http.Request) {
		var st githubStatus
		_ = json.NewDecoder(r.Body).Decode(&st)
		status(r, st.State+" "+st.Context)
	})
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.auth = append(f.auth, r.Header.Get("Authorization"))
		f.mu.Unlock()
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(f.Close)
	return f
}

// A GitLab project and a Gitea repository deploy on push like GitHub's:
// the webhook's secret checked (GitLab's sent as is, Gitea's signing),
// the archive read with the token, statuses in the host's states.
func TestGitHostPushesDeploy(t *testing.T) {
	h, _ := gitHarness(t)
	h.c.AllowLoopbackGitHosts(true)
	f := newFakeForge(t)
	token, on := "glpat-secret", true
	gitlabPush := func(sha string) []byte {
		b, _ := json.Marshal(map[string]any{
			"object_kind": "push", "ref": "refs/heads/main", "after": sha, "user_username": "ada",
			"project":             map[string]any{"id": 9, "path_with_namespace": "acme/platform/shop"},
			"commits":             []any{map[string]any{"id": sha, "message": "ship it\n\nbody", "author": map[string]string{"name": "Ada L"}, "modified": []string{"x"}}},
			"total_commits_count": 1,
		})
		return b
	}
	for _, tc := range []struct {
		provider apitypes.GitProvider
		repo     string
		deliver  func(k *hook, sha string) (string, error)
		states   []string
	}{
		{apitypes.GitLab, f.URL + "/acme/platform/shop", func(k *hook, sha string) (string, error) {
			return h.c.GitWebhook(h.ctx, GitDelivery{HookID: k.id, Event: "Push Hook", ID: "uuid-" + sha[:4], Token: k.secret, Body: gitlabPush(sha)})
		}, []string{"running", "success"}},
		{apitypes.Gitea, f.URL + "/acme/shop", func(k *hook, sha string) (string, error) {
			body := pushBody("refs/heads/main", sha, "x")
			return h.c.GitWebhook(h.ctx, GitDelivery{HookID: k.id, Event: "push", ID: "gitea-" + sha[:4], Signature: sign(k.secret, body), Body: body})
		}, []string{"pending", "success"}},
	} {
		svc := h.service(string(tc.provider), apitypes.CreateServiceRequest{})
		res, err := h.c.GitConnect(h.ctx, testSystem, svc, apitypes.GitConnectRequest{Repo: tc.repo, Provider: tc.provider, Branch: "main", Token: &token, Status: &on})
		if err != nil || !strings.HasPrefix(res.Connection.WebhookURL, "https://hooks.example.com/hooks/git/") || res.Connection.Provider != tc.provider || res.Connection.Host != f.URL {
			t.Fatalf("%s connect: %+v, %v", tc.provider, res, err)
		}
		k := &hook{id: path.Base(res.Connection.WebhookURL), secret: res.Secret}
		if _, err := h.c.GitWebhook(h.ctx, GitDelivery{HookID: k.id, Event: "push", ID: "bad", Token: "guess", Signature: sign("guess", []byte("{}")), Body: []byte("{}")}); CodeOf(err) != apitypes.CodeUnauthorized {
			t.Fatalf("%s wrong secret: %v", tc.provider, err)
		}
		if msg, err := tc.deliver(k, shaA); err != nil || msg != "push aaaaaaa: queued" {
			t.Fatalf("%s push: %q, %v", tc.provider, msg, err)
		}
		r := h.wait(svc, h.waitReleases(svc, 1)[0].Number)
		if r.Status != apitypes.ReleaseActive || r.Config.Port != 3000 || r.CreatedBy != string(tc.provider)+":"+map[apitypes.GitProvider]string{apitypes.GitLab: "ada", apitypes.Gitea: "octocat"}[tc.provider] {
			t.Fatalf("%s release: %+v", tc.provider, r)
		}
		ctx := " dock/shop/production/" + string(tc.provider)
		want := []string{"aaaaaaa " + tc.states[0] + ctx, "aaaaaaa " + tc.states[1] + ctx}
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(2 * time.Millisecond) {
			f.mu.Lock()
			got := slices.Clone(f.statuses)
			f.mu.Unlock()
			if slices.Equal(got, want) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s statuses: %q, want %q", tc.provider, got, want)
			}
		}
		f.mu.Lock()
		f.statuses = nil
		f.mu.Unlock()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Contains(f.auth, "Bearer "+token) || !slices.Contains(f.auth, "token "+token) {
		t.Fatalf("auth: %q", f.auth)
	}
}

// GitLab gives every webhook of one push the same UUID: each connection
// still gets its delivery, and a retry to the same one is caught.
func TestGitHostDeliveryPerConnection(t *testing.T) {
	h, _ := gitHarness(t)
	h.c.AllowLoopbackGitHosts(true)
	f := newFakeForge(t)
	body, _ := json.Marshal(map[string]any{"ref": "refs/heads/main", "after": shaA, "project": map[string]any{"id": 9, "path_with_namespace": "acme/platform/shop"}, "total_commits_count": 0})
	var hooks []GitDelivery
	for _, name := range []string{"one", "two"} {
		svc := h.service(name, apitypes.CreateServiceRequest{})
		res, err := h.c.GitConnect(h.ctx, testSystem, svc, apitypes.GitConnectRequest{Repo: f.URL + "/acme/platform/shop", Provider: apitypes.GitLab, Branch: "main"})
		if err != nil {
			t.Fatal(err)
		}
		hooks = append(hooks, GitDelivery{HookID: path.Base(res.Connection.WebhookURL), Event: "Push Hook", ID: "shared-uuid", Token: res.Secret, Body: body})
	}
	for i, d := range append(hooks, hooks[0]) {
		msg, err := h.c.GitWebhook(h.ctx, d)
		if want := i < 2; err != nil || (msg == "push aaaaaaa: queued") != want {
			t.Fatalf("delivery %d: %q, %v", i, msg, err)
		}
	}
}

// A redirect keeps the token only on the scheme and host it was meant for.
func TestKeepAuthOnOrigin(t *testing.T) {
	first, _ := http.NewRequest(http.MethodGet, "https://git.example.com/api/v4/x", nil)
	for target, keep := range map[string]bool{
		"https://git.example.com/other":       true,
		"http://git.example.com/other":        false,
		"https://cdn.git.example.com/archive": false,
		"https://storage.example.net/archive": false,
	} {
		req, _ := http.NewRequest(http.MethodGet, target, nil)
		req.Header.Set("Authorization", "Bearer t")
		if err := keepAuthOnOrigin(req, []*http.Request{first}); err != nil || (req.Header.Get("Authorization") != "") != keep {
			t.Errorf("%s: auth %q, %v", target, req.Header.Get("Authorization"), err)
		}
	}
}

// Gitea lists only the first commits of a long push: a directory filter
// lets an incomplete list through. A token never goes to an http host.
func TestGiteaPushEdges(t *testing.T) {
	h, _ := gitHarness(t)
	token := "gitea-token"
	svc := h.service("web", apitypes.CreateServiceRequest{})
	if _, err := h.c.GitConnect(h.ctx, testSystem, svc, apitypes.GitConnectRequest{Repo: "http://git.example.com/acme/shop", Provider: apitypes.Gitea, Token: &token}); CodeOf(err) != apitypes.CodeValidation {
		t.Fatalf("token over http: %v", err)
	}
	h.c.AllowLoopbackGitHosts(true)
	f := newFakeForge(t)
	res, err := h.c.GitConnect(h.ctx, testSystem, svc, apitypes.GitConnectRequest{Repo: f.URL + "/acme/shop", Provider: apitypes.Gitea, Branch: "main", Dir: "apps/web"})
	if err != nil {
		t.Fatal(err)
	}
	k := GitDelivery{HookID: path.Base(res.Connection.WebhookURL), Event: "push"}
	for i, total := range []int{1, 6} {
		var m map[string]any
		_ = json.Unmarshal(pushBody("refs/heads/main", []string{shaA, shaB}[i], "docs/x"), &m)
		m["total_commits"] = total
		k.Body, _ = json.Marshal(m)
		k.ID, k.Signature = fmt.Sprint("d", i), sign(res.Secret, k.Body)
		msg, err := h.c.GitWebhook(h.ctx, k)
		if queued := strings.HasSuffix(msg, ": queued"); err != nil || queued != (total > 1) {
			t.Fatalf("total %d: %q, %v", total, msg, err)
		}
	}
}
