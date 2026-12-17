package sites

import (
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"golang.org/x/sync/errgroup"

	"github.com/NordTempo/tempoDock/internal/analytics"
	"github.com/NordTempo/tempoDock/internal/analytics/ingest"
	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/store"
)

type testHost struct{}

func (testHost) Client() *analytics.Client                     { return nil }
func (testHost) ServerLabel(name string, operator bool) string { return name }
func (testHost) PublicIPs(store.Server) []string               { return nil }

// newService is a Service on st, which may be nil for tests that never
// reach the database.
func newService(t *testing.T, st *store.Store) *Service {
	t.Helper()
	return New(Deps{Store: st, Log: slog.New(slog.DiscardHandler), Host: testHost{},
		GoGroup: func(g *errgroup.Group, _ string, fn func() error) { g.Go(fn) }})
}

// site is a test site: its page's HTML and headers, and whether
// /_dock/a/s.js is Dock's.
func site(t *testing.T, html string, header http.Header, docks bool) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == ingest.ScriptPath {
			if docks {
				w.Header().Set(ingest.ScriptHeader, "analytics")
			}
			_, _ = w.Write([]byte("(function(){})()"))
			return
		}
		maps.Copy(w.Header(), header)
		if loc := header.Get("Location"); loc != "" {
			w.WriteHeader(http.StatusMovedPermanently)
			return
		}
		_, _ = w.Write([]byte(html))
	}))
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://")
}

// A check finds a missing tag, a script that isn't Dock's, a
// Content-Security-Policy that blocks it and a redirect away from the
// site's hostnames; a page with all in place passes.
func TestSiteCheck(t *testing.T) {
	s := newService(t, nil)
	s.checks.scheme = "http"
	s.AllowLoopback(true)
	ctx := t.Context()
	tag := `<html><head><script defer src="/_dock/a/s.js"></script></head></html>`
	other := site(t, tag, nil, true)
	cases := map[string]struct {
		host string
		want apitypes.TrackingState
	}{
		"in place":     {site(t, tag, nil, true), ""},
		"no tag":       {site(t, `<html><head><script src="/app.js"></script></head></html>`, nil, true), apitypes.TrackingNoScript},
		"not Dock's":   {site(t, tag, nil, false), apitypes.TrackingWrongHost},
		"blocked":      {site(t, tag, http.Header{"Content-Security-Policy": {"default-src 'none'; img-src *"}}, true), apitypes.TrackingBlocked},
		"redirected":   {site(t, "", http.Header{"Location": {"http://elsewhere.example/"}}, true), apitypes.TrackingWrongHost},
		"other host":   {site(t, `<script src="https://cdn.example/_dock/a/s.js"></script>`, nil, true), apitypes.TrackingWrongHost},
		"to a sibling": {site(t, "", http.Header{"Location": {"http://" + other + "/"}}, true), ""},
	}
	for name, tc := range cases {
		ch := s.checkSite(ctx, []string{tc.host, other})
		if got := checkProblem(apitypes.SiteCheck{Hosts: ch.Hosts[:1]}); got != tc.want {
			t.Errorf("%s: problem %q, want %q; steps %+v", name, got, tc.want, ch.Hosts[0].Steps)
		}
	}
	// One hostname in place means the script works on the site.
	ch := s.checkSite(ctx, []string{cases["no tag"].host, cases["in place"].host})
	if p := checkProblem(ch); p != "" {
		t.Fatalf("a site with one good hostname: %q", p)
	}
	// An unreachable host is skipped, not failed, and the step says why
	// in plain words: a network error, or the guard's refusal.
	ch = s.checkSite(ctx, []string{"127.0.0.1:1"})
	if st := ch.Hosts[0].Steps; len(st) != 1 || st[0].Result != apitypes.CheckSkip || st[0].Text != "can't reach 127.0.0.1:1 from this server: connection refused" {
		t.Fatalf("unreachable: %+v", st)
	}
	s.AllowLoopback(false)
	ch = s.checkSite(ctx, []string{"127.0.0.1:1"})
	if st := ch.Hosts[0].Steps; len(st) != 1 || !strings.HasSuffix(st[0].Text, "127.0.0.1 is this server itself; tracking checks go to other hosts (use the receiver's LAN, tailnet or public address)") {
		t.Fatalf("refused by the guard: %+v", st)
	}
}

func TestCSPBlocks(t *testing.T) {
	for csp, want := range map[string]string{
		"default-src 'self'":                         "",
		"script-src 'self' https://x; connect-src *": "",
		"script-src https://cdn.example":             "script-src",
		"default-src 'none'; script-src 'self'":      "default-src",
		"img-src *":                                  "",
	} {
		if got, _ := cspBlocks(csp, ""); got != want {
			t.Errorf("%q: %q, want %q", csp, got, want)
		}
	}
	// 'strict-dynamic' turns 'self' off for the tag, not for its events.
	for csp, want := range map[string]string{
		"script-src 'none'; script-src-elem 'self' 'nonce-xyz' 'strict-dynamic'; connect-src 'self'": "script-src-elem",
		"script-src 'self'; connect-src 'self' 'strict-dynamic'":                                     "",
	} {
		if got, _ := cspBlocks(csp, ""); got != want {
			t.Errorf("no nonce, %q: %q, want %q", csp, got, want)
		}
	}
	if d, strict := cspBlocks("script-src 'self' 'nonce-abc' 'strict-dynamic'; connect-src 'self'", ""); d != "script-src" || !strict {
		t.Errorf("strict-dynamic without the nonce: %q, strict %t", d, strict)
	}
	if _, strict := cspBlocks("script-src https://cdn.example", ""); strict {
		t.Error("no strict-dynamic, and strict")
	}
	// The tag's nonce lets the script in, never its events.
	for csp, want := range map[string]string{
		"script-src 'nonce-abc' 'strict-dynamic'; connect-src 'self'":             "",
		"script-src 'nonce-xyz'; connect-src 'self'":                              "script-src",
		"default-src 'nonce-abc'":                                                 "default-src",
		"script-src 'nonce-abc'; script-src-elem 'none'; connect-src 'self'":      "script-src-elem",
		"script-src-elem 'self' 'nonce-abc' 'strict-dynamic'; connect-src 'self'": "",
	} {
		if got, _ := cspBlocks(csp, "abc"); got != want {
			t.Errorf("nonce abc, %q: %q, want %q", csp, got, want)
		}
	}
}
