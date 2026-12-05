package bots

import (
	"strings"
	"testing"
)

// TestRules covers what wins: an operator's rule over its bots' kind's,
// Dock's own bots never touched, and the proxy's tokens keeping the
// catalog's order, so a more specific allowed bot isn't taken for a
// blocked one whose token its user agent also contains.
func TestRules(t *testing.T) {
	r := Rules{"ai-training": Block, "OpenAI": Allow, "search": Slow, "monitor": Block}
	for _, c := range []struct {
		ua   string
		want Action
	}{
		{"Mozilla/5.0 (compatible; ClaudeBot/1.0; +claudebot@anthropic.com)", Block},
		{"Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko; compatible; GPTBot/1.2; +https://openai.com/gptbot)", Allow},
		{"Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)", Slow},
		{"dock-uptime/1.0", Allow},
		{"Mozilla/5.0 (compatible; Bingbot/2.0; +http://www.bing.com/bingbot.htm)", Slow},
	} {
		b, _ := Match(c.ua)
		if got := r.Of(b); got != c.want {
			t.Errorf("%s (%s): %s, want %s", c.ua, b.ID, got, c.want)
		}
		if got := proxyAction(r.Tokens(), c.ua); got != c.want {
			t.Errorf("%s at the proxy: %s, want %s", b.ID, got, c.want)
		}
	}
	// A user agent with two bots' tokens is the first's, at the proxy too.
	both := "Mozilla/5.0 (compatible; ChatGPT-User/1.0; like GPTBot)"
	training := Rules{"ai-training": Block}
	if b, _ := Match(both); b.ID != "chatgpt-user" || proxyAction(training.Tokens(), both) != Allow {
		t.Errorf("%s: matched %s, the proxy %s", both, b.ID, proxyAction(training.Tokens(), both))
	}
	// A request without a user agent is the client kind's, but the proxy
	// can't tell it from a browser's without the full check: no rules.
	if a := (Rules{"client": Block}).Of(Empty); a != Allow {
		t.Errorf("no user agent: %s", a)
	}
	if (Rules{"googlebot": Block}).Check() == nil {
		t.Error("a bot's ID was taken for a kind or company")
	}
	if (Rules{}).Tokens() != nil || (Rules{"OpenAI": Allow}).Tokens() != nil {
		t.Error("rules that slow and block nothing gave the proxy tokens")
	}
	if err := (Rules{"ai-training": "drop"}).Check(); err == nil {
		t.Error("an unknown action passed")
	}
	if err := (Rules{"Dock": Block}).Check(); err == nil {
		t.Error("a rule for Dock's own bots passed")
	}
}

// proxyAction is what the proxy does with ua, matching the tokens as
// cmd/dock-caddy/crawl does.
func proxyAction(tokens []Token, ua string) Action {
	lower := strings.ToLower(ua)
	for _, t := range tokens {
		if strings.Contains(lower, t.Token) {
			return t.Action
		}
	}
	return Allow
}
