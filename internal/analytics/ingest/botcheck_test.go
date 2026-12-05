package ingest

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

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
		"a visitor":                                    {body: page(""), ua: chromeMac, browser: true},
		"a known bot":                                  {body: page(""), ua: "Mozilla/5.0 (compatible; GPTBot/1.2; +https://openai.com/gptbot)", browser: true, bot: analytics.BotUserAgent, botID: "gptbot"},
		"webdriver":                                    {body: page(`,"a":1`), ua: chromeMac, browser: true, bot: analytics.BotAutomation},
		"a driver's globals":                           {body: page(`,"a":2`), ua: chromeMac, browser: true, bot: analytics.BotAutomation},
		"no browser headers":                           {body: page(""), ua: chromeMac, bot: analytics.BotHeaders},
		"headless window and size":                     {body: `{"k":1,"u":"https://shop.example.com/","w":800,"h":600,"a":4}`, ua: chromeMac, browser: true, bot: analytics.BotSigns},
		"one weak sign is kept":                        {body: `{"k":1,"u":"https://shop.example.com/","w":1024,"h":768}`, ua: chromeMac, browser: true, signs: 2},
		"a bot's custom event":                         {body: `{"k":2,"n":"x","u":"https://shop.example.com/"}`, ua: "curl/8.5.0", browser: true, noneKept: true},
		"Chrome on iOS without Sec-Fetch":              {body: page(""), ua: "Mozilla/5.0 (iPhone; CPU iPhone OS 15_7 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) CriOS/118.0.5993.92 Mobile/15E148 Safari/604.1", browser: true, noFetch: true},
		"no Sec-Fetch on plain http":                   {body: `{"k":1,"u":"http://shop.example.com/","w":1512,"h":982}`, ua: chromeMac, browser: true},
		"no window.chrome, no plugins":                 {body: page(`,"a":24`), ua: chromeMac, browser: true, signs: 3},
		"Firefox has no window.chrome":                 {body: page(`,"a":8`), ua: firefoxMac, browser: true},
		"a phone lists no plugins":                     {body: page(`,"a":16`), ua: "Mozilla/5.0 (Linux; Android 14; Pixel 8) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/156.0.0.0 Mobile Safari/537.36", browser: true},
		"Chrome over a year old":                       {body: page(""), ua: strings.Replace(chromeMac, "Chrome/156", "Chrome/130", 1), browser: true, signs: 2},
		"old Chrome without window.chrome, no plugins": {body: page(`,"a":24`), ua: strings.Replace(chromeMac, "Chrome/156", "Chrome/130", 1), browser: true, bot: analytics.BotSigns},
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

const firefoxMac = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10.15; rv:145.0) Gecko/20100101 Firefox/145.0"

// TestChromeAt follows Chrome's releases, give or take one.
func TestChromeAt(t *testing.T) {
	for _, c := range []struct {
		at   time.Time
		want int
	}{
		{time.Date(2023, 12, 5, 0, 0, 0, 0, time.UTC), 120},
		{time.Date(2025, 1, 14, 0, 0, 0, 0, time.UTC), 132},
		{time.Date(2025, 10, 28, 0, 0, 0, 0, time.UTC), 142},
	} {
		if got := chromeAt(c.at); got < c.want-1 || got > c.want+1 {
			t.Errorf("chromeAt(%s) = %d, want %d", c.at.Format(time.DateOnly), got, c.want)
		}
	}
}

// TestBurst counts an address's page loads past pagesPerMinute in a
// minute as a crawler's, and starts over the next minute.
func TestBurst(t *testing.T) {
	in, sp := newIngest(t)
	load := func(ip string) {
		r := httptest.NewRequest(http.MethodPost, EventPath, strings.NewReader(`{"k":1,"u":"https://shop.example.com/","w":1512,"h":982}`))
		r.Host = "shop.example.com"
		r.Header.Set(TagHeader, "3.40.981")
		r.Header.Set(ClientIPHeader, ip)
		r.Header.Set("User-Agent", chromeMac)
		browserHeaders(r.Header)
		in.ServeHTTP(httptest.NewRecorder(), r)
	}
	// Spread over the minute, under the per-second limit.
	for i := range pagesPerMinute + 1 {
		in.Now = func() time.Time { return now.Add(time.Duration(i) * 400 * time.Millisecond) }
		load("203.0.113.77")
	}
	load("198.51.100.4")
	in.Now = func() time.Time { return now.Add(time.Minute) }
	load("203.0.113.77")
	var visits, rate int
	for _, e := range spooled(t, sp) {
		switch {
		case e.Kind == analytics.KindPageview:
			visits++
		case e.Kind == analytics.KindBot && e.Reason == analytics.BotRate:
			rate++
		}
	}
	if visits != pagesPerMinute+2 || rate != 1 {
		t.Errorf("%d page views and %d bursts, want %d and 1", visits, rate, pagesPerMinute+2)
	}
}
