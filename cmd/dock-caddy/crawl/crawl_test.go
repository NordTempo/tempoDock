package crawl

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/caddyserver/caddy/v2/modules/caddyhttp"
)

// handler is a dock_crawl that allows ChatGPT-User, blocks GPTBot and
// slows Googlebot to two requests a minute.
func handler(t *testing.T) *Handler {
	t.Helper()
	h := &Handler{PerMinute: 2, Key: "s1", Bots: []Bot{
		{Token: "chatgpt-user", ID: "chatgpt-user", Name: "ChatGPT-User", Action: allow},
		{Token: "gptbot", ID: "gptbot", Name: "GPTBot", Action: block},
		{Token: "googlebot", ID: "googlebot", Name: "Googlebot", Action: slow},
	}}
	if err := h.Validate(); err != nil {
		t.Fatal(err)
	}
	return h
}

// serve runs a GET of path by ua through h, and returns the response
// and whether the app got the request. The access log's crawl field is
// checked by internal/node/caddy's TestIntegrationCrawlers.
func serve(t *testing.T, h *Handler, ua, path string) (*httptest.ResponseRecorder, bool) {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, path, nil)
	r = r.WithContext(context.WithValue(r.Context(), caddyhttp.ExtraLogFieldsCtxKey, new(caddyhttp.ExtraLogFields)))
	r.Header.Set("User-Agent", ua)
	w := httptest.NewRecorder()
	reached := false
	next := caddyhttp.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) error {
		reached = true
		w.WriteHeader(http.StatusOK)
		return nil
	})
	if err := h.ServeHTTP(w, r, next); err != nil {
		t.Fatal(err)
	}
	return w, reached
}

func TestCrawlRules(t *testing.T) {
	minutes = &window{}
	h := handler(t)
	at := time.Unix(600, 0) // the start of a minute: no rollover mid-test
	h.now = func() time.Time { return at }
	const gpt = "Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko; compatible; GPTBot/1.2; +https://openai.com/gptbot)"
	if w, reached := serve(t, h, gpt, "/"); w.Code != http.StatusForbidden || reached {
		t.Errorf("GPTBot: %d, reached %v", w.Code, reached)
	}
	if w, reached := serve(t, h, gpt, "/robots.txt"); w.Code != http.StatusOK || !reached {
		t.Errorf("GPTBot's robots.txt: %d", w.Code)
	}
	// The first token wins: ChatGPT-User's user agent also says GPTBot.
	if _, reached := serve(t, h, "Mozilla/5.0 (compatible; ChatGPT-User/1.0; like GPTBot)", "/"); !reached {
		t.Error("ChatGPT-User was refused")
	}
	if _, reached := serve(t, h, "Mozilla/5.0 (X11; Linux x86_64; rv:133.0) Gecko/20100101 Firefox/133.0", "/"); !reached {
		t.Error("a browser was refused")
	}
	const google = "Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)"
	for i := range 2 {
		if _, reached := serve(t, h, google, "/"); !reached {
			t.Fatalf("Googlebot's request %d was slowed", i+1)
		}
	}
	w, reached := serve(t, h, google, "/")
	if w.Code != http.StatusTooManyRequests || reached || w.Header().Get("Retry-After") == "" {
		t.Errorf("Googlebot's third request: %d, reached %v, Retry-After %q", w.Code, reached, w.Header().Get("Retry-After"))
	}
	if !strings.Contains(w.Body.String(), "2 requests a minute") {
		t.Errorf("429 body %q", w.Body.String())
	}
}

func TestWindowStartsOverEachMinute(t *testing.T) {
	m := &window{}
	at := time.Unix(600, 0)
	clock := func(d time.Duration) func() time.Time { return func() time.Time { return at.Add(d) } }
	if _, ok := m.take("k", 1, clock(0)); !ok {
		t.Fatal("first request refused")
	}
	if wait, ok := m.take("k", 1, clock(15*time.Second)); ok || wait != 45 {
		t.Errorf("second in the minute: ok %v, wait %d", ok, wait)
	}
	if _, ok := m.take("k", 1, clock(time.Minute)); !ok {
		t.Error("the next minute's first request was refused")
	}
	// A request that read the clock before the minute turned doesn't
	// start the new minute over.
	if _, ok := m.take("k", 1, clock(59*time.Second)); ok {
		t.Error("a late request from the minute before got a new allowance")
	}
}

func TestValidate(t *testing.T) {
	for _, h := range []Handler{
		{Bots: []Bot{{Token: "GPTBot", ID: "gptbot", Action: block}}},
		{Bots: []Bot{{Token: "gptbot", ID: "gptbot", Action: "drop"}}},
		{Bots: []Bot{{Token: "gptbot", ID: "gptbot", Action: slow}}},
	} {
		if h.Validate() == nil {
			t.Errorf("%+v passed", h)
		}
	}
}
