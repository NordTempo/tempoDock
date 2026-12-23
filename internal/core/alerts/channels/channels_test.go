package channels

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/egress"
	"github.com/NordTempo/tempoDock/internal/store"
	"github.com/NordTempo/tempoDock/internal/store/storetest"
)

type host struct{ ui string }

func (host) MailChannel(context.Context, store.AlertChannel, apitypes.AlertNotification) {}
func (host) SendMail(context.Context, []string, string, string) error                    { return nil }
func (host) PostPhones(context.Context, store.AlertChannel, []apitypes.AlertNotification) error {
	return nil
}
func (h host) UIURL() string { return h.ui }

// receiver records the bodies and Authorization headers it is posted, by
// request URI.
type receiver struct {
	mu           sync.Mutex
	bodies, auth map[string]string
}

func (r *receiver) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	body, _ := io.ReadAll(req.Body)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.bodies[req.URL.RequestURI()] = string(body)
	r.auth[req.URL.RequestURI()] = req.Header.Get("Authorization")
	w.WriteHeader(http.StatusNoContent)
}

func (r *receiver) decode(t *testing.T, uri string, into any) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := json.Unmarshal([]byte(r.bodies[uri]), into); err != nil {
		t.Fatalf("%s got %q: %v", uri, r.bodies, err)
	}
}

// newSender returns a Service that posts to srv, which stands in for
// Pushover and Telegram too.
func newSender(t *testing.T, srv *httptest.Server) *Service {
	t.Helper()
	return New(Deps{
		Host:        host{},
		Platform:    Egress{Guard: &egress.Guard{What: "alerts"}, Client: srv.Client()},
		PushoverURL: srv.URL + "/pushover", TelegramURL: srv.URL + "/telegram",
	})
}

var down = []apitypes.AlertNotification{{Event: "opened", Alert: apitypes.Alert{Severity: apitypes.SeverityCritical, Title: "Server down", Message: "No answer for 5 minutes."}}}

// Discord and Pushover channels get their own bodies: Discord's content
// with mentions off, Pushover's keys, the alert as title and message, and
// high priority while a critical alert is open.
func TestDiscordAndPushoverBodies(t *testing.T) {
	r := &receiver{bodies: map[string]string{}, auth: map[string]string{}}
	srv := httptest.NewTLSServer(r)
	t.Cleanup(srv.Close)
	s := newSender(t, srv)
	ctx := t.Context()

	if err := s.postGroup(ctx, store.AlertChannel{Kind: "discord"}, Config{URL: srv.URL + "/discord?thread_id=9"}, down); err != nil {
		t.Fatal(err)
	}
	var d discordMessage
	// wait=true: Discord answers once the message is saved.
	r.decode(t, "/discord?thread_id=9&wait=true", &d)
	if d.Content != "\\[critical\\] Server down\nNo answer for 5 minutes." || d.AllowedMentions.Parse == nil || len(d.AllowedMentions.Parse) != 0 {
		t.Fatalf("discord message = %+v", d)
	}

	user, token := strings.Repeat("u", 30), strings.Repeat("t", 30)
	if err := s.postGroup(ctx, store.AlertChannel{Kind: "pushover"}, Config{User: user, Token: token}, down); err != nil {
		t.Fatal(err)
	}
	var p pushoverMessage
	r.decode(t, "/pushover", &p)
	if want := (pushoverMessage{Token: token, User: user, Title: "[critical] Server down", Message: "No answer for 5 minutes.", Priority: 1}); p != want {
		t.Fatalf("pushover message = %+v, want %+v", p, want)
	}
}

// Telegram and ntfy channels get their own bodies: Telegram's bot path
// and chat, silent for resolutions; ntfy's topic at the server's root,
// the access token as a bearer, and high priority while a critical alert
// is open.
func TestTelegramAndNtfyBodies(t *testing.T) {
	r := &receiver{bodies: map[string]string{}, auth: map[string]string{}}
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	s := newSender(t, srv)
	ctx := t.Context()

	bot := "123456:" + strings.Repeat("A", 35)
	if err := s.postGroup(ctx, store.AlertChannel{Kind: "telegram"}, Config{Token: bot, Chat: "-1001234"}, down); err != nil {
		t.Fatal(err)
	}
	var m telegramMessage
	r.decode(t, "/telegram/bot"+bot+"/sendMessage", &m)
	if m.ChatID != "-1001234" || m.Text != "[critical] Server down\nNo answer for 5 minutes." || m.DisableNotification || !m.LinkPreview.Disabled {
		t.Fatalf("telegram message = %+v", m)
	}

	if err := s.postGroup(ctx, store.AlertChannel{Kind: "ntfy"}, Config{URL: srv.URL + "/ntfy/dock-alerts", Token: "tk_secret"}, down); err != nil {
		t.Fatal(err)
	}
	var n ntfyMessage
	r.decode(t, "/ntfy/", &n)
	if n.Topic != "dock-alerts" || n.Title != "[critical] Server down" || n.Message != "No answer for 5 minutes." || n.Priority != 4 || r.auth["/ntfy/"] != "Bearer tk_secret" {
		t.Fatalf("ntfy message = %+v, auth %q", n, r.auth["/ntfy/"])
	}
	if root, topic, err := splitNtfyURL("https://ntfy.example/base%23x/alerts"); err != nil || root != "https://ntfy.example/base%23x/" || topic != "alerts" {
		t.Fatalf("escaped path: %q %q %v", root, topic, err)
	}
}

func TestSettingsRefuseWhatAKindDoesNotTake(t *testing.T) {
	s := New(Deps{Org: Egress{Guard: &egress.Guard{What: "alerts", Private: true}}})
	bot := "123456:" + strings.Repeat("A", 35)
	for _, bad := range []apitypes.CreateAlertChannelRequest{
		{Kind: apitypes.ChannelTelegram, Token: "not-a-token", Chat: "1"},
		{Kind: apitypes.ChannelTelegram, Token: bot, Chat: "my chat"},
		{Kind: apitypes.ChannelNtfy, URL: "https://ntfy.sh/"},
		{Kind: apitypes.ChannelNtfy, URL: "https://ntfy.sh/a?b=c"},
		{Kind: apitypes.ChannelSlack, URL: "https://x", Token: "t"},
		{Kind: apitypes.ChannelNtfy, URL: "http://192.168.1.5/alerts"},
	} {
		if _, _, _, err := s.Settings(bad, true); err == nil {
			t.Errorf("channel %+v was accepted", bad)
		}
	}
	_, target, _, err := s.Settings(apitypes.CreateAlertChannelRequest{Kind: apitypes.ChannelTelegram, Token: bot, Chat: "-1001234"}, true)
	if err != nil || target != "Telegram chat -1001234" {
		t.Fatalf("telegram channel: %q, %v", target, err)
	}
}

// Notifications link to the page that shows them, once Dock knows its
// UI's address: the release a deploy alert names, an error alert's
// issue, a site that refuses calls, a platform alert's server, else the alerts page.
func TestLinks(t *testing.T) {
	st := storetest.Open(t, filepath.Join(t.TempDir(), "dock.db"))
	t.Cleanup(func() { _ = st.Close() })
	ctx := t.Context()
	o, err := st.CreateOrg(ctx, store.CreateOrgParams{Slug: "acme", Name: "Acme"})
	if err != nil {
		t.Fatal(err)
	}
	deploy := apitypes.Alert{Project: "shop", Environment: "production", Service: "web", Target: &apitypes.AlertTarget{Release: 7}}
	if got := New(Deps{Store: st, Host: host{}}).links(ctx, &o.ID)(deploy); got != "" {
		t.Fatalf("link without a UI address = %q", got)
	}
	ui := "https://dock.example.com"
	s := New(Deps{Store: st, Host: host{ui: ui}})
	for _, tc := range []struct {
		org  *int64
		a    apitypes.Alert
		want string
	}{
		{&o.ID, deploy, ui + "/acme/shop/production/web/releases/7"},
		{&o.ID, apitypes.Alert{Project: "shop", Environment: "production", Service: "web"}, ui + "/acme/shop/production/web"},
		{&o.ID, apitypes.Alert{Project: "shop", Environment: "production", Service: "web", Target: &apitypes.AlertTarget{ErrorIssue: 12}}, ui + "/acme/errors/12"},
		{&o.ID, apitypes.Alert{Kind: apitypes.AlertOutgoingRefused, Project: "shop", Environment: "production", Service: "web", Target: &apitypes.AlertTarget{Host: "localhost:8080"}}, ui + "/acme/shop/production/web/monitor/outgoing?host=localhost%3A8080"},
		{&o.ID, apitypes.Alert{Title: "Cloudflare connection cf is failing"}, ui + "/acme/alerts"},
		{nil, apitypes.Alert{Server: "edge"}, ui + "/console/servers/edge"},
		{nil, apitypes.Alert{Title: "Registry push failing"}, ui + "/console/alerts"},
	} {
		if got := s.links(ctx, tc.org)(tc.a); got != tc.want {
			t.Errorf("link for %+v = %q, want %q", tc.a, got, tc.want)
		}
	}
}

// An alert that occurred more than once says how often.
func TestHeadline(t *testing.T) {
	for n, want := range map[apitypes.AlertNotification]string{
		{Event: "resolved", Alert: apitypes.Alert{Title: "Server edge is offline", Count: 2}}:                            "[resolved] Server edge is offline (happened 2 times)",
		{Event: "repeated", Alert: apitypes.Alert{Title: "Deploy failed", Severity: apitypes.SeverityWarning, Count: 2}}: "[warning, again] Deploy failed (2 times)",
		{Event: "reminder", Alert: apitypes.Alert{Title: "Disk full", Severity: apitypes.SeverityCritical, Count: 1}}:    "[critical, still open] Disk full",
	} {
		if got := headline(n); got != want {
			t.Errorf("headline = %q, want %q", got, want)
		}
	}
}

// Alert text can quote build output; Slack must show it, not act on it.
// The one link is Dock's own, to the UI.
func TestSlackTextIsEscaped(t *testing.T) {
	got := slackText(apitypes.AlertNotification{Event: "opened", Alert: apitypes.Alert{
		Severity: apitypes.SeverityWarning, Title: "Deploy of a/b/c failed", Message: "<!channel> <https://evil.example|log in> & retry",
	}}, "https://dock.example.com/a&b")
	if want := "[warning] Deploy of a/b/c failed\n&lt;!channel&gt; &lt;https://evil.example|log in&gt; &amp; retry\n<https://dock.example.com/a&amp;b|Open in Dock>"; got != want {
		t.Fatalf("slack text = %q", got)
	}
}

// Discord text can't format, link or mention: only Dock's own command and
// link are markdown.
func TestDiscordTextIsEscaped(t *testing.T) {
	got := discordText(apitypes.AlertNotification{Event: "opened", Alert: apitypes.Alert{
		Severity: apitypes.SeverityWarning, Title: "Deploy of a/b/c failed", Message: "@everyone [log in](https://evil.example) **now**",
		Command: "dock logs web",
	}}, "https://dock.example.com/a")
	want := "\\[warning\\] Deploy of a/b/c failed\n@\u200beveryone \\[log in\\](https://evil.example) \\*\\*now\\*\\*\n`dock logs web`\n[Open in Dock](<https://dock.example.com/a>)"
	if got != want {
		t.Fatalf("discord text = %q, want %q", got, want)
	}
}

// A group too long for one message keeps whole alerts and counts the rest.
func TestJoinFitting(t *testing.T) {
	if got := JoinFitting([]string{"aaaa", "bbbb", "cccc"}, "\n", 30); got != "aaaa\nbbbb\ncccc" {
		t.Fatalf("fits = %q", got)
	}
	a, b, c := strings.Repeat("a", 20), strings.Repeat("b", 20), strings.Repeat("c", 20)
	if got := JoinFitting([]string{a, b, c}, "\n", 55); got != a+"\n"+b+"\nand 1 more" {
		t.Fatalf("cut = %q", got)
	}
	if got := JoinFitting([]string{strings.Repeat("x", 20)}, "\n", 10); utf8.RuneCountInString(got) != 10 {
		t.Fatalf("one long text = %q, want 10 characters", got)
	}
	if got := JoinFitting([]string{strings.Repeat("x", 40), "y"}, "\n", 30); utf8.RuneCountInString(got) != 30 || !strings.HasSuffix(got, "…\nand 1 more") {
		t.Fatalf("a long first text = %q, want it cut to 30 characters saying 1 more", got)
	}
}
