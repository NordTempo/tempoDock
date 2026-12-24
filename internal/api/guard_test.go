package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// login creates an admin user and returns its session cookie.
func (f *fixture) login() *http.Cookie {
	f.t.Helper()
	if _, err := f.core.CreateUser(context.Background(), sys, apitypes.CreateUserRequest{
		Email: "ada@example.com", Name: "Ada", Password: "correct horse battery", Role: apitypes.ScopeAdmin, Operator: true,
	}); err != nil {
		f.t.Fatal(err)
	}
	resp, body := f.do("", "POST", "/api/v1/auth/login", apitypes.LoginRequest{Email: "ada@example.com", Password: "correct horse battery"})
	if resp.StatusCode != 200 || resp.session() == nil {
		f.t.Fatalf("login: %d %s", resp.StatusCode, body)
	}
	return resp.session()
}

// A page on another origin (or another port of the same host) must not be
// able to use the dashboard's session cookie.
func TestCookieRequestsRefuseCrossSite(t *testing.T) {
	f := newFixture(t)
	cookie := f.login()
	self := strings.TrimPrefix(f.srv.URL, "http://")
	user := `{"email":"eve@example.com","name":"Eve","password":"eve's long password","role":"admin"}`
	cases := []struct {
		name    string
		bearer  bool
		headers map[string]string
		status  int
	}{
		{"foreign origin, no content type", false, map[string]string{"Origin": "https://evil.example"}, 403},
		{"same host other port", false, map[string]string{"Origin": "http://127.0.0.1:1", "Content-Type": "application/json"}, 403},
		{"cross-site fetch metadata", false, map[string]string{"Sec-Fetch-Site": "same-site", "Origin": "http://" + self, "Content-Type": "application/json"}, 403},
		{"foreign referer", false, map[string]string{"Referer": "https://evil.example/x", "Content-Type": "application/json"}, 403},
		{"form body", false, map[string]string{"Origin": "http://" + self, "Content-Type": "text/plain"}, 403},
		{"no content type", false, map[string]string{"Origin": "http://" + self}, 403},
		// A token passes the guard and meets core's rule instead: accounts
		// are never a token's.
		{"bearer is exempt", true, map[string]string{"Origin": "https://evil.example"}, 403},
		{"same origin JSON", false, map[string]string{"Sec-Fetch-Site": "same-origin", "Origin": "http://" + self, "Content-Type": "application/json"}, 201},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := strings.Replace(user, "eve@", strings.Repeat("e", i+1)+"@", 1)
			req, _ := http.NewRequest("POST", f.srv.URL+"/api/v1/users", strings.NewReader(body))
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			if tc.bearer {
				req.Header.Set("Authorization", "Bearer "+f.tokens["operator"])
			} else {
				req.AddCookie(cookie)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != tc.status || tc.bearer && !strings.Contains(string(b), "is for a person") {
				t.Fatalf("status %d, want %d: %s", resp.StatusCode, tc.status, b)
			}
		})
	}

	// Bodyless actions from the UI (archive, logout) need no Content-Type.
	req, _ := http.NewRequest("POST", f.srv.URL+"/api/v1/auth/logout", nil)
	req.Header.Set("Origin", "http://"+self)
	req.AddCookie(cookie)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("logout: %d", resp.StatusCode)
	}
}

func TestSecurityHeaders(t *testing.T) {
	f := newFixture(t)
	for path, csp := range map[string]string{"/": "script-src 'self'", "/api/v1/health": "default-src 'none'"} {
		resp, err := http.Get(f.srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		h := resp.Header
		if h.Get("X-Content-Type-Options") != "nosniff" || h.Get("X-Frame-Options") != "DENY" ||
			h.Get("Referrer-Policy") != "same-origin" || !strings.Contains(h.Get("Content-Security-Policy"), csp) {
			t.Errorf("%s headers: %v", path, h)
		}
	}
	// Only a request that came over HTTPS (Caddy at the public address
	// says so) is told to stay there; a plain HTTP address never is.
	if sts := f.https("GET", "/login", nil).Header.Get("Strict-Transport-Security"); sts != "max-age=31536000" {
		t.Errorf("over HTTPS: Strict-Transport-Security %q", sts)
	}
	plain, err := http.Get(f.srv.URL + "/login")
	if err != nil {
		t.Fatal(err)
	}
	_ = plain.Body.Close()
	if sts := plain.Header.Get("Strict-Transport-Security"); sts != "" {
		t.Errorf("over plain HTTP: Strict-Transport-Security %q", sts)
	}
	resp, body := f.do("admin", "POST", "/api/v1/tokens", apitypes.CreateTokenRequest{Name: "ci", Scope: apitypes.ScopeDeploy})
	if resp.StatusCode != 201 || resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("create token: %d %q %s", resp.StatusCode, resp.Header.Get("Cache-Control"), body)
	}
}

// The daemon serves the OpenAPI spec but no docs page for it: that page
// would load its script from another site.
func TestNoDocsPage(t *testing.T) {
	f := newFixture(t)
	for path, want := range map[string]int{"/api/v1/docs": http.StatusNotFound, "/api/v1/openapi.json": http.StatusOK} {
		resp, err := http.Get(f.srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("GET %s: %d, want %d", path, resp.StatusCode, want)
		}
	}
}

// The daemon's own API leaves response schemas out, so the document it
// serves must still be the whole one.
func TestServedSpecIsComplete(t *testing.T) {
	f := newFixture(t)
	get := func(path string) []byte {
		resp, err := http.Get(f.srv.URL + "/api/v1/" + path)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != http.StatusOK || len(body) == 0 {
			t.Fatalf("GET %s: %d, %d bytes, %v", path, resp.StatusCode, len(body), err)
		}
		return body
	}
	want, err := Spec()
	if err != nil {
		t.Fatal(err)
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, want); err != nil {
		t.Fatal(err)
	}
	if got := bytes.TrimSpace(get("openapi.json")); !bytes.Equal(got, compact.Bytes()) {
		t.Errorf("openapi.json (%d bytes) is not the spec dock openapi writes (%d bytes)", len(got), compact.Len())
	}
	for _, path := range []string{"openapi.yaml", "openapi-3.0.json", "openapi-3.0.yaml", "schemas/Release.json"} {
		get(path)
	}
}
