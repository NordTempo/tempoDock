package cli

import (
	"strings"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/clientconfig"
)

func TestAnalyticsCommands(t *testing.T) {
	setup(t)
	srv := newTestServer(t)
	t.Setenv(clientconfig.EnvURL, srv.url)
	t.Setenv(clientconfig.EnvToken, srv.tokens[apitypes.ScopeAdmin])

	if st := ok[apitypes.AnalyticsStatus](t, "analytics"); st.Enabled {
		t.Fatalf("analytics is on before anyone turned it on: %+v", st)
	}
	code, stdout, stderr := exec(t, "analytics", "server")
	if code != 0 || !strings.Contains(stdout, "The analytics store runs on") || !strings.Contains(stdout, "Analytics  on") {
		t.Fatalf("analytics server = %d\n%s\n%s", code, stdout, stderr)
	}
	// The store starts in the background.
	deadline := time.Now().Add(5 * time.Second)
	for {
		st := ok[apitypes.AnalyticsStatus](t, "analytics")
		if st.StoreRunning {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the store never answered: %+v", st)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if code, _, stderr := exec(t, "analytics", "server", "nope"); code == 0 || !strings.Contains(stderr, "dock server list") {
		t.Errorf("an unknown server: %d %s", code, stderr)
	}
}

func TestAnalyticsSiteCommands(t *testing.T) {
	setup(t)
	srv := newTestServer(t)
	t.Setenv(clientconfig.EnvURL, srv.url)
	t.Setenv(clientconfig.EnvToken, srv.tokens[apitypes.ScopeDeploy])
	exec(t, "project", "create", "shop")
	for _, args := range [][]string{
		{"deploy", "-p", "shop", "-e", "production", "-s", "web", "--image", "web:1"},
		{"domain", "add", "shop.example.com", "-p", "shop", "-e", "production", "-s", "web", "--detach"},
	} {
		if code, _, stderr := exec(t, args...); code != 0 {
			t.Fatalf("%v: %s", args, stderr)
		}
	}
	code, stdout, stderr := exec(t, "analytics", "enable", "-p", "shop", "-e", "production", "-s", "web")
	if code != 0 || !strings.Contains(stdout, "web counts visits for site shop.example.com") || !strings.Contains(stderr, `<script src="/_dock/a/s.js" defer></script>`) {
		t.Fatalf("enable = %d\n%s\n%s", code, stdout, stderr)
	}
	if sites := ok[[]apitypes.Site](t, "analytics", "sites", "-p", "shop"); len(sites) != 1 || sites[0].Service != "web" || sites[0].Name != "shop.example.com" {
		t.Fatalf("sites = %+v", sites)
	}
	site := ok[apitypes.Site](t, "analytics", "site", "set", "shop.example.com", "-p", "shop", "--exclude-path", "/admin/*", "--replay", "on", "--replay-sample", "10")
	if s := site.Settings; !*s.Replay || *s.ReplaySampleRate != 10 || len(*s.ExcludedPaths) != 1 || site.Overrides.MaskAllText != nil {
		t.Fatalf("settings = %+v", s)
	}
	site = ok[apitypes.Site](t, "analytics", "site", "set", "shop.example.com", "-p", "shop", "--reset", "replay_sample_rate")
	if *site.Settings.ReplaySampleRate != 20 || site.Overrides.ReplaySampleRate != nil {
		t.Errorf("after the reset: %+v", site.Settings)
	}
	site = ok[apitypes.Site](t, "analytics", "site", "set", "shop.example.com", "-p", "shop", "--consent", "none")
	if *site.Settings.Consent != "none" || !site.Privacy.NeedsConsent {
		t.Errorf("--consent none with replay on: %+v", site.Privacy)
	}
	if code, _, stderr := exec(t, "analytics", "site", "set", "shop.example.com", "-p", "shop", "--replay", "maybe"); code == 0 || !strings.Contains(stderr, "on or off") {
		t.Errorf("--replay maybe: %d %s", code, stderr)
	}
	if e := ok[apitypes.SiteErrors](t, "analytics", "errors", "shop.example.com", "-p", "shop", "--range", "24h"); e.Site != "shop.example.com" || !e.Collecting || e.Bucket != "hour" {
		t.Errorf("errors = %+v", e)
	}
	if p := ok[apitypes.SitePages](t, "analytics", "pages", "shop.example.com", "-p", "shop", "--range", "24h"); p.Site != "shop.example.com" || p.Bucket != "hour" {
		t.Errorf("pages = %+v", p)
	}
	if e := ok[apitypes.SiteEventProps](t, "analytics", "events", "shop.example.com", "signup", "-p", "shop"); e.Event != "signup" {
		t.Errorf("event props = %+v", e)
	}
	if u := ok[apitypes.SiteUsers](t, "analytics", "users", "shop.example.com", "-p", "shop"); !u.Daily {
		t.Errorf("users before --remember-visitors = %+v, want daily", u)
	}
	if s := ok[apitypes.Site](t, "analytics", "site", "set", "shop.example.com", "-p", "shop", "--remember-visitors", "on"); !*s.Settings.RememberVisitors {
		t.Errorf("--remember-visitors on: %+v", s.Settings)
	}
	if r := ok[apitypes.SiteRetention](t, "analytics", "retention", "shop.example.com", "-p", "shop", "--range", "90d"); !r.Remembers || r.Bucket != "week" {
		t.Errorf("retention = %+v, want weeks", r)
	}
	if s := ok[apitypes.Site](t, "analytics", "site", "set", "shop.example.com", "-p", "shop", "--crawler", "ai-training=block", "--crawler", "OpenAI=allow"); len(*s.Settings.Crawlers) != 2 || (*s.Settings.Crawlers)["OpenAI"] != "allow" {
		t.Errorf("--crawler: %+v", s.Settings.Crawlers)
	}
	if code, _, stderr := exec(t, "analytics", "site", "set", "shop.example.com", "-p", "shop", "--crawler", "ai-training"); code == 0 || !strings.Contains(stderr, "ai-training=block") {
		t.Errorf("--crawler without an action: %d %s", code, stderr)
	}
	if code, _, stderr := exec(t, "analytics", "goals", "add", "shop.example.com", "Signup", "event:signup", "-p", "shop"); code != 0 {
		t.Fatalf("goals add: %s", stderr)
	}
	if code, _, stderr := exec(t, "analytics", "goals", "add", "shop.example.com", "Bad", "click:x", "-p", "shop"); code == 0 || !strings.Contains(stderr, "page:/pricing") {
		t.Errorf("a goal of no kind: %d %s", code, stderr)
	}
	if g := ok[apitypes.SiteGoals](t, "analytics", "goals", "shop.example.com", "-p", "shop"); len(g.Goals) != 1 || g.Goals[0].Match != "signup" {
		t.Errorf("goals = %+v", g)
	}
	if code, _, stderr := exec(t, "analytics", "funnels", "add", "shop.example.com", "Buy", "page:/", "event:signup", "-p", "shop"); code != 0 {
		t.Fatalf("funnels add: %s", stderr)
	}
	if f := ok[apitypes.SiteFunnel](t, "analytics", "funnels", "shop.example.com", "Buy", "-p", "shop"); len(f.Steps) != 2 {
		t.Errorf("funnel = %+v", f)
	}
	if code, _, stderr := exec(t, "analytics", "stats", "shop.example.com", "-p", "shop", "--filter", "nope"); code == 0 || !strings.Contains(stderr, "country:is:NO") {
		t.Errorf("a malformed filter: %d %s", code, stderr)
	}
	// Handed to a new service, the site counts its domains.
	if code, _, stderr := exec(t, "deploy", "-p", "shop", "-e", "production", "-s", "web-v2", "--image", "web:2"); code != 0 {
		t.Fatalf("deploy web-v2: %s", stderr)
	}
	if code, _, stderr := exec(t, "analytics", "move", "shop.example.com", "-p", "shop", "-e", "production"); code != 2 || !strings.Contains(stderr, "--to") {
		t.Errorf("move without --to: %d %s", code, stderr)
	}
	if site := ok[apitypes.Site](t, "analytics", "move", "shop.example.com", "--to", "web-v2", "-p", "shop", "-e", "production"); site.Service != "web-v2" {
		t.Fatalf("moved = %+v", site)
	}
	if code, _, stderr := exec(t, "analytics", "disable", "-p", "shop", "-e", "production", "-s", "web-v2"); code != 0 {
		t.Fatalf("disable: %s", stderr)
	}
	if sites := ok[[]apitypes.Site](t, "analytics", "sites", "-p", "shop"); len(sites) != 1 || !sites[0].Archived {
		t.Errorf("after disable: %+v", sites)
	}
}
