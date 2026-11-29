package ingest

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/NordTempo/tempoDock/internal/analytics"
)

func TestBotCheck(t *testing.T) {
	page := func(extra string) string {
		return `{"k":1,"u":"https://shop.example.com/","w":1512,"h":982` + extra + `}`
	}
	for name, c := range map[string]struct {
		body, ua string
		browser  bool // the browser's headers
		noFetch  bool // but no Sec-Fetch-Site
		bot      analytics.BotReason
		botID    string
		signs    uint8
		noneKept bool
	}{
		"a visitor":                       {body: page(""), ua: chromeMac, browser: true},
		"a known bot":                     {body: page(""), ua: "Mozilla/5.0 (compatible; GPTBot/1.2; +https://openai.com/gptbot)", browser: true, bot: analytics.BotUserAgent, botID: "gptbot"},
		"webdriver":                       {body: page(`,"a":1`), ua: chromeMac, browser: true, bot: analytics.BotAutomation},
		"a driver's globals":              {body: page(`,"a":2`), ua: chromeMac, browser: true, bot: analytics.BotAutomation},
		"no browser headers":              {body: page(""), ua: chromeMac, bot: analytics.BotHeaders},
		"headless window and size":        {body: `{"k":1,"u":"https://shop.example.com/","w":800,"h":600,"a":4}`, ua: chromeMac, browser: true, bot: analytics.BotSigns},
		"one weak sign is kept":           {body: `{"k":1,"u":"https://shop.example.com/","w":1024,"h":768}`, ua: chromeMac, browser: true, signs: 2},
		"a bot's custom event":            {body: `{"k":2,"n":"x","u":"https://shop.example.com/"}`, ua: "curl/8.5.0", browser: true, noneKept: true},
		"Chrome on iOS without Sec-Fetch": {body: page(""), ua: "Mozilla/5.0 (iPhone; CPU iPhone OS 15_7 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) CriOS/118.0.5993.92 Mobile/15E148 Safari/604.1", browser: true, noFetch: true},
		"no Sec-Fetch on plain http":      {body: `{"k":1,"u":"http://shop.example.com/","w":1512,"h":982}`, ua: chromeMac, browser: true},
	} {
		in, sp := newIngest(t)
		r := httptest.NewRequest(http.MethodPost, EventPath, strings.NewReader(c.body))
		r.Host = "shop.example.com"
		r.Header.Set(TagHeader, "3.40.981")
		r.Header.Set(ClientIPHeader, "203.0.113.77")
		r.Header.Set("User-Agent", c.ua)
		if c.browser {
			browserHeaders(r.Header)
			if c.noFetch || strings.Contains(c.body, "http://") {
				r.Header.Del("Sec-Fetch-Site")
			}
		}
		w := httptest.NewRecorder()
		in.ServeHTTP(w, r)
		if w.Code != http.StatusAccepted {
			t.Errorf("%s: status %d", name, w.Code)
			continue
		}
		evs := spooled(t, sp)
		if c.noneKept {
			if len(evs) != 0 {
				t.Errorf("%s: kept %+v", name, evs)
			}
			continue
		}
		if len(evs) != 1 {
			t.Errorf("%s: kept %d events", name, len(evs))
			continue
		}
		e := evs[0]
		switch {
		case c.bot != 0 && (e.Kind != analytics.KindBot || e.Reason != c.bot || e.Name != c.botID || e.Site != 3 || e.Service != 40):
			t.Errorf("%s: got %+v, want a bot hit for %v %q", name, e, c.bot, c.botID)
		case c.bot == 0 && (e.Kind != analytics.KindPageview || e.Signs != c.signs):
			t.Errorf("%s: got kind %d signs %d, want a page view with signs %d", name, e.Kind, e.Signs, c.signs)
		}
	}
}
