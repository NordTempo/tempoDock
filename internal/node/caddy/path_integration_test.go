//go:build integration

package caddy

import (
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/NordTempo/tempoDock/internal/access"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/node/traffic"
)

// pathApp is an app that answers with its name, the URL it was asked for,
// the prefix that was taken off it, and the cookies and the password it
// got.
func pathApp(t *testing.T, name string) string {
	t.Helper()
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, "%s %s prefix=%s cookie=%s%s", name, r.URL.RequestURI(), r.Header.Get("X-Forwarded-Prefix"), r.Header.Get("Cookie"), r.Header.Get("Authorization"))
	}))
	t.Cleanup(app.Close)
	return strings.TrimPrefix(app.URL, "http://")
}

func (tc *testCaddy) send(t *testing.T, path string, edit func(*http.Request)) (int, http.Header, string) {
	t.Helper()
	// Opaque, so the client sends the path as it is written.
	u := tc.url("http", "shop.test", "")
	req, err := http.NewRequest("GET", u, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.URL.Opaque = strings.TrimSuffix(u, "/") + path
	if edit != nil {
		edit(req)
	}
	resp, err := tc.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b := new(strings.Builder)
	_ = resp.Write(b)
	_, body, _ := strings.Cut(b.String(), "\r\n\r\n")
	return resp.StatusCode, resp.Header, body
}

// Paths of a hostname go to their own services, the longest first and
// however the visitor spells them; a service that is down answers for its
// path instead of leaving it to the hostname's; and the requests count for
// the service that answered.
func TestIntegrationPaths(t *testing.T) {
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	tc := startCaddyWith(t, func(o *Options) { o.DisableTLS, o.TrafficAddr = true, conn.LocalAddr().String() })
	host := []string{"shop.test"}
	tc.applyRoutes(t, []node.Route{
		{Hostnames: host, Upstream: pathApp(t, "web"), Key: "s1", Traffic: true, Trace: "dtr1.web"},
		{Hostnames: host, Path: "/api", Upstream: pathApp(t, "api"), Key: "s2", Traffic: true, Trace: "dtr1.api"},
		{Hostnames: host, Path: "/api/admin", Upstream: pathApp(t, "admin"), Key: "s3", Traffic: true},
		{Hostnames: host, Path: "/docs", StripPath: true, Upstream: pathApp(t, "docs"), Key: "s4", Traffic: true},
		{Hostnames: host, Path: "/off", Stopped: "jobs", Key: "s5"},
	})
	want := []struct{ path, body string }{
		{"/", "web / prefix= cookie="},
		{"/apix", "web /apix prefix= cookie="},
		{"/api", "api /api prefix= cookie="},
		{"/api/users?q=1", "api /api/users?q=1 prefix= cookie="},
		{"/API/users", "api /API/users prefix= cookie="},
		{"/%61pi/users", "api /%61pi/users prefix= cookie="},
		{"//api/users", "api //api/users prefix= cookie="},
		{"/x/../api/users", "api /x/../api/users prefix= cookie="},
		{"/api/admin/7", "admin /api/admin/7 prefix= cookie="},
		{"/api%2Fadmin", "admin /api%2Fadmin prefix= cookie="},
		{"/api/administrators", "api /api/administrators prefix= cookie="},
		{"/docs", "docs / prefix=/docs cookie="},
		{"/docs/start?x=1", "docs /start?x=1 prefix=/docs cookie="},
	}
	for _, w := range want {
		if code, _, body := tc.send(t, w.path, nil); code != 200 || body != w.body {
			t.Errorf("%s: %d %q, want %q", w.path, code, body, w.body)
		}
	}
	if code, _, body := tc.send(t, "/off/x", nil); code != 503 || !strings.Contains(body, "jobs isn&#39;t running.") && !strings.Contains(body, "jobs isn't running.") {
		t.Errorf("a path whose service is down: %d %q", code, body)
	}

	counter := traffic.NewCounter()
	traced := map[string]int{}
	counter.OnEdge(func(e traffic.Edge) { traced[tc.proxy.TraceToken(e.Host, e.Key)]++ })
	buf := make([]byte, 64<<10)
	for range want {
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		n, _, err := conn.ReadFrom(buf)
		if err != nil {
			t.Fatal(err)
		}
		counter.Add(buf[:n])
	}
	drained, _ := counter.DrainTraffic(t.Context())
	got := []string{}
	for _, h := range drained {
		got = append(got, fmt.Sprintf("%s%s=%d", h.Host, h.Key, h.Requests))
	}
	if exp := []string{"shop.test=2", "shop.tests2=7", "shop.tests3=2", "shop.tests4=2"}; !slices.Equal(got, exp) {
		t.Errorf("counted %v, want %v", got, exp)
	}
	if exp := map[string]int{"dtr1.web": 2, "dtr1.api": 7}; !maps.Equal(traced, exp) {
		t.Errorf("edge spans by service %v, want %v", traced, exp)
	}
}

// Every path asks for its own service's protection, on one hostname: no
// session or password of one opens another, no service's app is handed
// what opens another, and signing in to one leaves the others signed in.
func TestIntegrationPathAccess(t *testing.T) {
	check := httptest.NewServer(AccessHandler())
	t.Cleanup(check.Close)
	tc := startCaddyWith(t, func(o *Options) { o.DisableTLS, o.AccessURL = true, check.URL+"/internal/caddy/access" })
	hash, _ := bcrypt.GenerateFromPassword([]byte("correct horse battery"), 4)
	webKey, apiKey := access.NewKey(), access.NewKey()
	host := []string{"shop.test"}
	login := func(key []byte) *node.Access { return &node.Access{Key: key, LoginURL: "https://dock.test/access"} }
	tc.applyRoutes(t, []node.Route{
		{Hostnames: host, Upstream: pathApp(t, "web"), Key: "s1", Access: login(webKey)},
		{Hostnames: host, Path: "/api", Upstream: pathApp(t, "api"), Key: "s2", Access: login(apiKey)},
		// It has none of its own, so it has the hostname's.
		{Hostnames: host, Path: "/docs", Upstream: pathApp(t, "docs"), Key: "s3", Access: login(webKey)},
		{Hostnames: host, Path: "/admin", Upstream: pathApp(t, "admin"), Key: "s4", Access: &node.Access{Username: "team", PasswordHash: string(hash), Realm: "admin"}},
		{Hostnames: host, Path: "/open", Upstream: pathApp(t, "open"), Key: "s5"},
	})
	nav := func(cookies ...string) func(*http.Request) {
		return func(r *http.Request) {
			r.Header.Set("Sec-Fetch-Mode", "navigate")
			// A client that names another route's path gets this one's.
			r.Header.Set(accessPathHeader, "/forged")
			if len(cookies) > 0 {
				r.Header.Set("Cookie", strings.Join(cookies, "; "))
			}
		}
	}
	// signIn follows a visitor from path through Dock back to it, and
	// returns the session cookie that left in the browser.
	signIn := func(path, rule string, key []byte) string {
		t.Helper()
		code, h, _ := tc.send(t, path, nav())
		left, _, _ := strings.Cut(h.Get("Set-Cookie"), ";")
		name, nonce, _ := strings.Cut(left, "=")
		if want := access.NonceCookie; rule == "" && name != want || rule != "" && name != access.PathCookie(want, key) {
			t.Fatalf("%s leaves its nonce in %q", path, name)
		}
		loc := "https://dock.test/access?host=shop.test&n=" + access.NonceHash(nonce)
		if rule != "" {
			loc += "&path=" + strings.ReplaceAll(rule, "/", "%2F")
		}
		if loc += "&to=" + strings.ReplaceAll(path, "/", "%2F"); code != 302 || h.Get("Location") != loc {
			t.Fatalf("%s: %d to %q, want %q", path, code, h.Get("Location"), loc)
		}
		grant := access.SignBound(key, "shop.test", access.NonceHash(nonce), "ada@example.com", time.Now().Add(access.GrantTTL))
		code, h, _ = tc.send(t, rule+access.CallbackPath+"?grant="+grant+"&to="+path, nav(left))
		cookie, _, _ := strings.Cut(h.Get("Set-Cookie"), ";")
		if code != 302 || h.Get("Location") != path || !strings.HasPrefix(cookie, access.CookieName) {
			t.Fatalf("callback of %s: %d %v", path, code, h)
		}
		return cookie
	}
	web, api, docs := signIn("/orders", "", webKey), signIn("/api/users", "/api", apiKey), signIn("/docs/start", "/docs", webKey)

	basic := func(r *http.Request) { r.SetBasicAuth("team", "correct horse battery") }
	if code, _, body := tc.send(t, "/api/users", func(r *http.Request) { nav(api)(r); basic(r) }); code != 200 || body != "api /api/users prefix= cookie=" {
		t.Errorf("api behind its login got admin's password: %d %q", code, body)
	}
	if code, _, body := tc.send(t, "/open", basic); code != 200 || !strings.Contains(body, "Basic ") {
		t.Errorf("an open path keeps the Authorization its app may use: %d %q", code, body)
	}
	const nonce = "nonce-of-this-browser"
	webGrant := access.SignBound(webKey, "shop.test", access.NonceHash(nonce), "ada@example.com", time.Now().Add(access.GrantTTL))
	if code, h, _ := tc.send(t, "//API/../api/users", nav()); code != 302 || !strings.Contains(h.Get("Location"), "path=%2Fapi") {
		t.Errorf("api without a session, spelled oddly: %d to %q", code, h.Get("Location"))
	}

	for name, c := range map[string]struct {
		path    string
		cookies []string
		code    int
		body    string
	}{
		"both sessions, web":              {"/orders", []string{"a=1", web, api}, 200, "web /orders prefix= cookie=a=1"},
		"both sessions, api":              {"/api/users", []string{web, "a=1", api, "b=2"}, 200, "api /api/users prefix= cookie=a=1; b=2"},
		"web's session on api":            {"/api/users", []string{web}, 302, ""},
		"api's session on web":            {"/orders", []string{api}, 302, ""},
		"web's session on its docs":       {"/docs/start", []string{web}, 200, "docs /docs/start prefix= cookie="},
		"docs' session on web":            {"/orders", []string{docs}, 200, "web /orders prefix= cookie="},
		"sessions on an open path":        {"/open", []string{web, api, "a=1"}, 200, "open /open prefix= cookie=a=1"},
		"sessions on a password's path":   {"/admin", []string{web, api}, 401, ""},
		"the callback of a public path":   {"/open" + access.CallbackPath, nil, 200, "open /open/.dock/access prefix= cookie="},
		"web's session on api, encoded":   {"/%61pi/users", []string{web}, 302, ""},
		"a grant for web at api's signin": {"/api" + access.CallbackPath + "?grant=" + webGrant, []string{access.PathCookie(access.NonceCookie, apiKey) + "=" + nonce}, 403, ""},
	} {
		if code, _, body := tc.send(t, c.path, nav(c.cookies...)); code != c.code || c.body != "" && body != c.body {
			t.Errorf("%s: %d %q, want %d %q", name, code, body, c.code, c.body)
		}
	}
	code, h, _ := tc.send(t, "/admin", nil)
	if code != 401 || h.Get("WWW-Authenticate") != `Basic realm="admin"` {
		t.Errorf("a password of its own: %d %v", code, h)
	}
}
