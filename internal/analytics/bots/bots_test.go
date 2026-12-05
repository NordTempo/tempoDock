package bots

import (
	"slices"
	"strconv"
	"strings"
	"testing"
)

// browsers are real browsers' user agents, including in-app ones that
// carry an app's name: none is a bot.
var browsers = []string{
	"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36",
	"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36 Edg/131.0.0.0",
	"Mozilla/5.0 (X11; Linux x86_64; rv:133.0) Gecko/20100101 Firefox/133.0",
	"Mozilla/5.0 (iPhone; CPU iPhone OS 18_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.1 Mobile/15E148 Safari/604.1",
	"Mozilla/5.0 (Linux; Android 14; Pixel 8) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.6778.81 Mobile Safari/537.36",
	"Mozilla/5.0 (Linux; Android 14; SM-S918B) AppleWebKit/537.36 (KHTML, like Gecko) SamsungBrowser/26.0 Chrome/122.0.0.0 Mobile Safari/537.36",
	"Mozilla/5.0 (iPhone; CPU iPhone OS 17_5 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Mobile/15E148 [FBAN/FBIOS;FBAV/482.0.0.40.104;FBBV/650372592]",
	"Mozilla/5.0 (iPhone; CPU iPhone OS 17_5 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Mobile/15E148 Instagram 350.0.0.21.106",
	"Mozilla/5.0 (Linux; Android 13; SM-A536B) AppleWebKit/537.36 (KHTML, like Gecko) Version/4.0 Chrome/130.0.6723.107 Mobile Safari/537.36 Pinterest/Android",
	"Mozilla/5.0 (Linux; Android 10; K) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Mobile Safari/537.36 GoogleApp/15.47",
	"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 YaBrowser/24.12.0.0 Safari/537.36",
}

func TestBrowsersAreNotBots(t *testing.T) {
	for _, ua := range browsers {
		if b, ok := Match(ua); ok {
			t.Errorf("%q matched %+v", ua, b)
		}
	}
}

func TestNamedBots(t *testing.T) {
	for ua, id := range map[string]string{
		"Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko; compatible; GPTBot/1.2; +https://openai.com/gptbot)":               "gptbot",
		"Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko); compatible; ChatGPT-User/1.0; +https://openai.com/bot":            "chatgpt-user",
		"Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko; compatible; ClaudeBot/1.0; +claudebot@anthropic.com)":              "claudebot",
		"Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)":                                             "googlebot",
		"Mozilla/5.0 (Linux; Android 6.0.1; Nexus 5X Build/MMB29P) AppleWebKit/537.36 (compatible; AdsBot-Google-Mobile)":      "adsbot-google",
		"Mozilla/5.0 (compatible; bingbot/2.0; +http://www.bing.com/bingbot.htm)":                                              "bingbot",
		"facebookexternalhit/1.1 (+http://www.facebook.com/externalhit_uatext.php)":                                            "facebookexternalhit",
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) HeadlessChrome/131.0.0.0 Safari/537": "headless-chrome",
		"Mozilla/5.0 (compatible; AhrefsBot/7.0; +http://ahrefs.com/robot/)":                                                   "ahrefsbot",
		"dock-uptime/1.0":            "dock-uptime",
		"curl/8.5.0":                 "curl",
		"python-requests/2.32.3":     "python-requests",
		"Go-http-client/1.1":         "go-http-client",
		"":                           "empty",
		"   ":                        "empty",
		"SomeNewCrawler/1.0":         "other",
		"Mozilla/5.0 (compatible)":   "other",
		"newsreader-fetcher/2.0 bot": "other",
	} {
		b, ok := Match(ua)
		if !ok || b.ID != id {
			t.Errorf("%q: got %q (bot %v), want %q", ua, b.ID, ok, id)
		}
	}
}

// TestLookaround checks the hand-written patterns against what isbot's
// expressions match.
func TestLookaround(t *testing.T) {
	for ua, want := range map[string]bool{
		"x news":          true,
		"gnews":           false,
		"newssapphire":    false,
		"foo google":      true,
		" channel/google": false,
		"googleapp":       false,
		"google pixel":    false,
		"a bot":           true,
		"robots":          true,
		"bot_x":           true,
		" cubot":          false,
		"botswana":        false,
		"scanner":         true,
		"camscanner":      false,
		"http":            true,
		"libhttp":         false,
		"java":            true,
		"java;":           false,
	} {
		if got := lookaround(ua); got != want {
			t.Errorf("lookaround(%q) = %v, want %v", ua, got, want)
		}
	}
}

// TestCatalogIDs keeps IDs unique per bot name, since counts are stored
// by ID.
func TestCatalogIDs(t *testing.T) {
	names := map[string]string{}
	for _, e := range catalog {
		if e.token != strings.ToLower(e.token) {
			t.Errorf("token %q isn't lower case", e.token)
		}
		if n, ok := names[e.bot.ID]; ok && n != e.bot.Name {
			t.Errorf("ID %q names both %q and %q", e.bot.ID, n, e.bot.Name)
		}
		names[e.bot.ID] = e.bot.Name
	}
}

func TestCacheAgrees(t *testing.T) {
	var c Cache
	for range 2 {
		for _, ua := range append(browsers, "GPTBot/1.2", "curl/8") {
			b1, ok1 := Match(ua)
			b2, ok2 := c.Match(ua)
			if b1 != b2 || ok1 != ok2 {
				t.Errorf("%q: cache %+v %v, Match %+v %v", ua, b2, ok2, b1, ok1)
			}
		}
	}
}

// TestRequired checks the generator's required text: an expression
// can't match a user agent that lacks it.
func TestRequired(t *testing.T) {
	if len(required) != len(patterns) {
		t.Fatalf("%d required for %d patterns", len(required), len(patterns))
	}
	for i, r := range expressions() {
		if required[i] == "" {
			continue
		}
		if !strings.Contains(strings.ReplaceAll(r.String(), `\`, ""), required[i]) {
			t.Errorf("%s: required %q isn't in it", r, required[i])
		}
	}
}

// A user agent past cacheKeyMax is matched but never kept.
func TestCacheKeepsNoLongUserAgents(t *testing.T) {
	var c Cache
	long := "Mozilla/5.0 " + strings.Repeat("x", cacheKeyMax)
	if _, ok := c.Match(long); ok != func() bool { _, ok := Match(long); return ok }() {
		t.Error("the cache answers differently for a long user agent")
	}
	if len(c.m) != 0 {
		t.Errorf("kept %d long user agents", len(c.m))
	}
}

// TestNetworkOf names listed networks, finds other hosting providers in
// the generated list, and leaves the networks people browse from alone.
func TestNetworkOf(t *testing.T) {
	for _, c := range []struct {
		asn  uint32
		id   string
		ok   bool
		name string
	}{
		{asn: 16509, id: "aws", ok: true, name: "Amazon Web Services"},
		{asn: 3320, ok: false}, // Deutsche Telekom
		{asn: 2119, ok: false}, // Telenor Norge
	} {
		n, ok := NetworkOf(c.asn)
		if ok != c.ok || n.ID != c.id || ok && n.Name != c.name {
			t.Errorf("NetworkOf(%d) = %+v, %v; want %q %q, %v", c.asn, n, ok, c.id, c.name, c.ok)
		}
	}
	if !slices.IsSorted(hosting[:]) {
		t.Fatal("hosting isn't sorted: run scripts/bots/hosting.mjs")
	}
	// A hosting network the list below doesn't name.
	for _, asn := range hosting {
		if _, named := networks[asn]; named {
			continue
		}
		n, ok := NetworkOf(asn)
		if want := "as" + strconv.FormatUint(uint64(asn), 10); !ok || n.ID != want || NetworkByID(want).Name != n.Name {
			t.Errorf("NetworkOf(%d) = %+v, %v; want %s, named alike by NetworkByID", asn, n, ok, want)
		}
		break
	}
}
