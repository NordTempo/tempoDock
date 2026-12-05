// Package crawl is Caddy's dock_crawl handler (ADR 0123): it applies a
// site's crawler rules at the proxy, blocking or slowing the bots they
// name before a request reaches the app (or wakes it, or asks for a
// login).
//
// Dock renders it into a route's handler chain, after the access log
// fields and before everything else:
//
//	{"handler": "dock_crawl", "per_minute": 60, "bots": [
//	  {"token": "chatgpt-user", "id": "chatgpt-user", "name": "ChatGPT-User", "action": "allow"},
//	  {"token": "gptbot", "id": "gptbot", "name": "GPTBot", "action": "block"}]}
//
// The bots are Dock's catalog lines in order (internal/analytics/bots'
// Rules.Tokens): a user agent is the first bot whose token its lower-cased
// form contains. A blocked bot gets a 403, a slowed one a 429 once it has
// had per_minute requests in the current minute on this server; either
// adds "crawl" to the access log line, so the traffic counter counts
// refused and slowed requests. /robots.txt is always served.
package crawl

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/modules/caddyhttp"
	"go.uber.org/zap"
)

func init() {
	caddy.RegisterModule(Handler{})
}

// Handler blocks and slows the bots in Bots.
type Handler struct {
	Bots []Bot `json:"bots,omitempty"`
	// PerMinute is how many requests a minute a slowed bot gets.
	PerMinute int `json:"per_minute,omitempty"`
	// Key names the route across reloads ("s<service id>"), so a slowed
	// bot's minute carries over a config change; empty shares one count
	// per bot among the routes without one.
	Key string `json:"key,omitempty"`

	// now is the clock, time.Now unless a test sets it.
	now func() time.Time
}

// Bot is a catalog line with what to do with its requests.
type Bot struct {
	Token  string `json:"token"`
	ID     string `json:"id"`
	Name   string `json:"name"`
	Action string `json:"action"`
}

// The actions, as internal/analytics/bots names them.
const (
	allow = "allow"
	slow  = "slow"
	block = "block"
)

// CaddyModule registers the handler as http.handlers.dock_crawl.
func (Handler) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{
		ID:  "http.handlers.dock_crawl",
		New: func() caddy.Module { return new(Handler) },
	}
}

// Validate refuses lines Dock wouldn't render.
func (h *Handler) Validate() error {
	for _, b := range h.Bots {
		if b.Token == "" || b.Token != strings.ToLower(b.Token) || b.ID == "" {
			return errors.New("dock_crawl: every bot needs a lower-case token and an ID")
		}
		if b.Action != allow && b.Action != slow && b.Action != block {
			return errors.New("dock_crawl: a bot's action is allow, slow or block")
		}
		if b.Action == slow && h.PerMinute < 1 {
			return errors.New("dock_crawl: slowing a bot needs per_minute")
		}
	}
	return nil
}

// ServeHTTP refuses a blocked or slowed bot's request, and passes the
// rest on.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request, next caddyhttp.Handler) error {
	b := h.match(r.UserAgent())
	if b == nil || b.Action == allow || r.URL.Path == "/robots.txt" {
		return next.ServeHTTP(w, r)
	}
	if b.Action == slow {
		clock := h.now
		if clock == nil {
			clock = time.Now
		}
		wait, ok := minutes.take(h.Key+" "+b.ID, h.PerMinute, clock)
		if ok {
			return next.ServeHTTP(w, r)
		}
		logField(r, slow)
		w.Header().Set("Retry-After", strconv.Itoa(wait))
		return respond(w, http.StatusTooManyRequests, "This site serves "+b.Name+" "+strconv.Itoa(h.PerMinute)+" requests a minute. Try again in "+strconv.Itoa(wait)+" seconds.\n")
	}
	logField(r, block)
	return respond(w, http.StatusForbidden, "This site doesn't serve "+b.Name+". Its /robots.txt says what it allows.\n")
}

// match is the bot whose token ua contains first, or nil.
func (h *Handler) match(ua string) *Bot {
	if ua == "" || len(h.Bots) == 0 {
		return nil
	}
	lower := strings.ToLower(ua)
	for i := range h.Bots {
		if strings.Contains(lower, h.Bots[i].Token) {
			return &h.Bots[i]
		}
	}
	return nil
}

// logField adds crawl=action to the request's access log line, as
// log_append does.
func logField(r *http.Request, action string) {
	if extra, ok := r.Context().Value(caddyhttp.ExtraLogFieldsCtxKey).(*caddyhttp.ExtraLogFields); ok {
		extra.Add(zap.String("crawl", action))
	}
}

func respond(w http.ResponseWriter, status int, body string) error {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, err := w.Write([]byte(body))
	return err
}

// minutes counts slowed bots' requests in the current minute, by route
// key and bot, for every handler: kept across config reloads, and
// started over each minute, so it holds at most the keys one minute saw.
var minutes = &window{}

type window struct {
	mu     sync.Mutex
	minute int64
	counts map[string]int
}

// take counts a request for key now and reports whether it is within
// limit this minute; if not, how many seconds are left of it. The clock
// is read under the lock, so the minute only moves forward: a request
// can't start an earlier minute over and drop a later one's counts.
func (m *window) take(key string, limit int, clock func() time.Time) (wait int, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := clock()
	if minute := now.Unix() / 60; minute > m.minute || m.counts == nil {
		m.minute, m.counts = minute, map[string]int{}
	}
	n := m.counts[key]
	if n >= limit {
		return int(60 - now.Unix()%60), false
	}
	m.counts[key] = n + 1
	return 0, true
}

var (
	_ caddy.Validator             = (*Handler)(nil)
	_ caddyhttp.MiddlewareHandler = (*Handler)(nil)
)
