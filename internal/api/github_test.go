package api

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/config"
	"github.com/NordTempo/tempoDock/internal/core"
	"github.com/NordTempo/tempoDock/internal/node/fake"
	"github.com/NordTempo/tempoDock/internal/secrets"
	"github.com/NordTempo/tempoDock/internal/store/storetest"
)

func TestHooksHandler(t *testing.T) {
	old := hookReadIdle
	hookReadIdle = time.Minute
	t.Cleanup(func() { hookReadIdle = old })
	ctx := context.Background()
	dir := t.TempDir()
	st := storetest.Open(t, filepath.Join(dir, "dock.db"))
	box, _ := secrets.New(bytes.Repeat([]byte{1}, secrets.KeySize))
	cfg := config.Default()
	cfg.DataDir = dir
	cfg.Hooks.PublicHost = "hooks.example.com"
	c, err := core.New(ctx, core.Options{Config: cfg, Store: st, Secrets: box, Runtime: fake.New(), Logger: slog.New(slog.DiscardHandler), CutoverDrain: time.Nanosecond})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Start(ctx); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(Hooks(c, slog.New(slog.DiscardHandler)))
	t.Cleanup(func() {
		srv.Close()
		c.Close()
		_ = st.Close()
	})
	if _, err := c.CreateProject(ctx, sys, apitypes.CreateProjectRequest{Name: "shop"}); err != nil {
		t.Fatal(err)
	}
	web := core.ServiceRef{Project: "shop", Environment: "production", Service: "web"}
	if _, err := c.CreateService(ctx, sys, web.Env(), apitypes.CreateServiceRequest{Name: "web"}); err != nil {
		t.Fatal(err)
	}
	conn, err := c.GitConnect(ctx, sys, web, apitypes.GitConnectRequest{Repo: "acme/shop", Branch: "main"})
	if err != nil {
		t.Fatal(err)
	}
	hookPath := "/hooks/github/" + path.Base(conn.Connection.WebhookURL)

	post := func(p, event, sig string, body []byte) (int, string) {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+p, bytes.NewReader(body))
		req.Header.Set("X-GitHub-Event", event)
		req.Header.Set("X-GitHub-Delivery", "d-1")
		if sig != "" {
			req.Header.Set("X-Hub-Signature-256", sig)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, strings.TrimSpace(string(b))
	}
	body := []byte(`{"zen":"Keep it logically awesome."}`)
	mac := hmac.New(sha256.New, []byte(conn.Secret))
	mac.Write(body)
	good := "sha256=" + hex.EncodeToString(mac.Sum(nil))

	for name, tc := range map[string]struct {
		path, sig string
		body      []byte
		status    int
		says      string
	}{
		"good":          {hookPath, good, body, http.StatusOK, "pong"},
		"missing":       {hookPath, "", body, http.StatusUnauthorized, "signature missing or wrong"},
		"tampered body": {hookPath, good, append(body, ' '), http.StatusUnauthorized, "signature"},
		"unknown hook":  {"/hooks/github/nope", good, body, http.StatusNotFound, "no such webhook"},
		"too large":     {hookPath, good, bytes.Repeat([]byte("x"), maxHookBody+1), http.StatusRequestEntityTooLarge, "4 MB"},
	} {
		if status, says := post(tc.path, "ping", tc.sig, tc.body); status != tc.status || !strings.Contains(says, tc.says) {
			t.Errorf("%s: %d %q, want %d %q", name, status, says, tc.status, tc.says)
		}
	}
	// Slow deliveries, each to a webhook of its own, hold every read slot.
	// A stranger without a webhook's address or a signature is still
	// answered at once.
	reading := make(chan struct{}, maxHookReads)
	for i := range maxHookReads {
		ref := web
		ref.Service = fmt.Sprintf("slow-%d", i)
		if _, err := c.CreateService(ctx, sys, ref.Env(), apitypes.CreateServiceRequest{Name: ref.Service}); err != nil {
			t.Fatal(err)
		}
		conn, err := c.GitConnect(ctx, sys, ref, apitypes.GitConnectRequest{Repo: "acme/shop", Branch: "main"})
		if err != nil {
			t.Fatal(err)
		}
		pr, pw := io.Pipe()
		t.Cleanup(func() { _ = pw.Close() })
		// The server says 100 Continue when it reads the body, so once it
		// holds a slot.
		trace := &httptrace.ClientTrace{Got100Continue: func() { reading <- struct{}{} }}
		req, _ := http.NewRequestWithContext(httptrace.WithClientTrace(ctx, trace), http.MethodPost, srv.URL+"/hooks/github/"+path.Base(conn.Connection.WebhookURL), pr)
		req.Header.Set("Expect", "100-continue")
		req.Header.Set("X-Hub-Signature-256", good)
		go func() {
			if resp, err := http.DefaultClient.Do(req); err == nil {
				_ = resp.Body.Close()
			}
		}()
	}
	for range maxHookReads {
		select {
		case <-reading:
		case <-time.After(5 * time.Second):
			t.Fatal("the slow deliveries never took every read slot")
		}
	}
	for name, tc := range map[string]struct {
		path, sig string
		status    int
	}{
		"unknown hook": {"/hooks/github/" + strings.Repeat("0", 32), good, http.StatusNotFound},
		"no signature": {hookPath, "", http.StatusUnauthorized},
	} {
		done := make(chan int, 1)
		go func() {
			status, _ := post(tc.path, "push", tc.sig, body)
			done <- status
		}()
		select {
		case status := <-done:
			if status != tc.status {
				t.Errorf("%s with the slots taken: %d, want %d", name, status, tc.status)
			}
		case <-time.After(5 * time.Second):
			t.Errorf("%s waited for a read slot", name)
		}
	}

	// Nothing but webhook deliveries is served.
	for _, p := range []string{"/api/v1/health", "/debug/pprof/", "/internal/caddy/ask?domain=x"} {
		resp, err := http.Get(srv.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s: %d", p, resp.StatusCode)
		}
	}
}

// Creating a platform GitHub App is for operators; its link opens a page, with
// no session, that posts the manifest to GitHub and nothing else. GitHub's
// redirect back needs a state Dock issued.
func TestGitHubAppPages(t *testing.T) {
	f := newFixture(t)
	if res, body := f.do("operator", http.MethodPost, "/api/v1/github/apps?platform=true", apitypes.GitHubAppRequest{}); res.StatusCode != http.StatusBadRequest || !bytes.Contains(body, []byte("dock address set")) {
		t.Fatalf("without a public address: %d %s", res.StatusCode, body)
	}
	if _, err := f.core.SetAddress(context.Background(), sys, apitypes.SetAddressRequest{Hostname: "dock.example.com"}); err != nil {
		t.Fatal(err)
	}
	if res, _ := f.do("admin", http.MethodPost, "/api/v1/github/apps?platform=true", apitypes.GitHubAppRequest{}); res.StatusCode != http.StatusForbidden {
		t.Fatalf("org admin: %d", res.StatusCode)
	}
	res, body := f.do("operator", http.MethodPost, "/api/v1/github/apps?platform=true", apitypes.GitHubAppRequest{})
	var link apitypes.GitHubLink
	_ = json.Unmarshal(body, &link)
	if res.StatusCode != http.StatusOK || !strings.HasPrefix(link.URL, "/api/v1/github/app/new?state=") {
		t.Fatalf("create: %d %s", res.StatusCode, body)
	}
	res, body = f.do("", http.MethodGet, link.URL, nil)
	page := string(body)
	if res.StatusCode != http.StatusOK || !strings.Contains(res.Header.Get("Content-Security-Policy"), "form-action https://github.com 'self';") ||
		!strings.Contains(page, `action="https://github.com/settings/apps/new?state=`) ||
		!strings.Contains(page, "https://dock.example.com/hooks/github/") || !strings.Contains(page, `&#34;redirect_url&#34;:&#34;https://dock.example.com/api/v1/github/app/callback&#34;`) {
		t.Fatalf("manifest page: %d %s", res.StatusCode, page)
	}
	if res, body := f.do("", http.MethodGet, "/api/v1/github/app/callback?code=x&state=forged", nil); res.StatusCode != http.StatusUnauthorized || !bytes.Contains(body, []byte("expired or was already used")) {
		t.Fatalf("forged callback: %d %s", res.StatusCode, body)
	}
	// An install link opens only in a browser signed in to Dock, and its
	// confirm form gets past the CSRF guard as a same-origin form.
	if res, body := f.do("", http.MethodGet, "/api/v1/github/install/start?state=x", nil); res.StatusCode != http.StatusUnauthorized || !bytes.Contains(body, []byte("Sign in")) {
		t.Fatalf("install link signed out: %d %s", res.StatusCode, body)
	}
	req, _ := http.NewRequest(http.MethodPost, f.srv.URL+"/api/v1/github/install/confirm", strings.NewReader("state=forged"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("forged confirm: %d", resp.StatusCode)
	}
}
