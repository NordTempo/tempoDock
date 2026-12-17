package ingest

import (
	"fmt"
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
		noLang   bool // nor Accept-Language
		idle     bool
		bot      analytics.BotReason
		botID    string
		signs    uint8
		noneKept bool
	}{
		"a visitor":                                       {body: page(""), ua: chromeMac, browser: true},
		"a known bot":                                     {body: page(""), ua: "Mozilla/5.0 (compatible; GPTBot/1.2; +https://openai.com/gptbot)", browser: true, bot: analytics.BotUserAgent, botID: "gptbot"},
		"webdriver":                                       {body: page(`,"a":1`), ua: chromeMac, browser: true, bot: analytics.BotAutomation},
		"a driver's globals":                              {body: page(`,"a":2`), ua: chromeMac, browser: true, bot: analytics.BotAutomation},
		"no browser headers":                              {body: page(""), ua: chromeMac, bot: analytics.BotHeaders},
		"headless window and size":                        {body: `{"k":1,"u":"https://shop.example.com/","w":800,"h":600,"a":4}`, ua: chromeMac, browser: true, bot: analytics.BotSigns},
		"one weak sign is kept":                           {body: `{"k":1,"u":"https://shop.example.com/","w":1024,"h":768}`, ua: chromeMac, browser: true, signs: 2},
		"a bot's custom event":                            {body: `{"k":2,"n":"x","u":"https://shop.example.com/"}`, ua: "curl/8.5.0", browser: true, noneKept: true},
		"Chrome on iOS without Sec-Fetch":                 {body: page(""), ua: "Mozilla/5.0 (iPhone; CPU iPhone OS 15_7 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) CriOS/118.0.5993.92 Mobile/15E148 Safari/604.1", browser: true, noFetch: true},
		"no Sec-Fetch on plain http":                      {body: `{"k":1,"u":"http://shop.example.com/","w":1512,"h":982}`, ua: chromeMac, browser: true},
		"no window.chrome, no plugins":                    {body: page(`,"a":24`), ua: chromeMac, browser: true, signs: 3},
		"Firefox has no window.chrome":                    {body: page(`,"a":8`), ua: firefoxMac, browser: true},
		"a phone lists no plugins":                        {body: page(`,"a":16`), ua: "Mozilla/5.0 (Linux; Android 14; Pixel 8) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/156.0.0.0 Mobile Safari/537.36", browser: true},
		"Chrome over a year old":                          {body: page(""), ua: strings.Replace(chromeMac, "Chrome/156", "Chrome/130", 1), browser: true, signs: 2},
		"old Chrome without window.chrome, no plugins":    {body: page(`,"a":24`), ua: strings.Replace(chromeMac, "Chrome/156", "Chrome/130", 1), browser: true, bot: analytics.BotSigns},
		"no languages":                                    {body: page(`,"a":64`), ua: chromeMac, browser: true, signs: 3},
		"a Chrome user agent without userAgentData":       {body: page(`,"a":128`), ua: chromeMac, browser: true, signs: 2},
		"Firefox has no userAgentData":                    {body: page(`,"a":128`), ua: firefoxMac, browser: true},
		"Chrome on an iPad asking for desktop sites":      {body: page(`,"a":152`), ua: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) CriOS/141.0.7390.41 Version/18.0 Safari/605.1.15", browser: true, noFetch: true, signs: 1},
		"another engine behind a Chrome user agent":       {body: page(`,"a":136`), ua: chromeMac, browser: true, signs: 2},
		"software WebGL":                                  {body: page(`,"a":32`), ua: chromeMac, browser: true, signs: 2},
		"software WebGL and no languages":                 {body: page(`,"a":96`), ua: chromeMac, browser: true, bot: analytics.BotSigns},
		"headless Chrome: software WebGL, no interaction": {body: page(`,"a":32,"g":0`), ua: chromeMac, browser: true, bot: analytics.BotIdle},
		"a headless visit: a sign, no interaction":        {body: `{"k":1,"u":"https://shop.example.com/","w":1024,"h":768,"g":0}`, ua: chromeMac, browser: true, bot: analytics.BotIdle},
		"a sign, and the visitor engaged":                 {body: `{"k":1,"u":"https://shop.example.com/","w":1024,"h":768,"g":1}`, ua: chromeMac, browser: true, signs: 2},
		"a bouncing visitor without a sign":               {body: page(`,"g":0`), ua: chromeMac, browser: true, idle: true},
		"no browser headers, no interaction":              {body: page(`,"g":0`), ua: chromeMac, browser: true, noLang: true, bot: analytics.BotIdle},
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
			if c.noLang {
				r.Header.Del("Accept-Language")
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
		case c.bot == 0 && (e.Kind != analytics.KindPageview || e.Signs != c.signs || e.Idle != c.idle):
			t.Errorf("%s: got kind %d signs %d idle %t, want a page view with signs %d idle %t", name, e.Kind, e.Signs, e.Idle, c.signs, c.idle)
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
	in.limits.seed = 1 // the addresses below get slots of their own
	send := func(body, ip string) {
		r := httptest.NewRequest(http.MethodPost, EventPath, strings.NewReader(body))
		r.Host = "shop.example.com"
		r.Header.Set(TagHeader, "3.40.981")
		r.Header.Set(ClientIPHeader, ip)
		r.Header.Set("User-Agent", chromeMac)
		browserHeaders(r.Header)
		in.ServeHTTP(httptest.NewRecorder(), r)
	}
	load := func(ip string) { send(`{"k":1,"u":"https://shop.example.com/","w":1512,"h":982}`, ip) }
	track := func(ip string) { send(`{"k":2,"n":"signup","u":"https://shop.example.com/","w":1512,"h":982}`, ip) }
	// Spread over the minute, under the per-second limit.
	for i := range pagesPerMinute + 1 {
		in.Now = func() time.Time { return now.Add(time.Duration(i) * 400 * time.Millisecond) }
		load("203.0.113.77")
	}
	load("198.51.100.4")
	// The crawler's custom event goes with its page loads, uncounted; a
	// person's is kept.
	track("203.0.113.77")
	track("198.51.100.4")
	in.Now = func() time.Time { return now.Add(time.Minute) }
	load("203.0.113.77")
	var visits, rate, tracked int
	for _, e := range spooled(t, sp) {
		switch {
		case e.Kind == analytics.KindEvent:
			tracked++
		case e.Kind == analytics.KindPageview:
			visits++
		case e.Kind == analytics.KindBot && e.Reason == analytics.BotRate:
			rate++
		}
	}
	if visits != pagesPerMinute+2 || rate != 1 || tracked != 1 {
		t.Errorf("%d page views, %d bursts and %d custom events, want %d, 1 and 1", visits, rate, tracked, pagesPerMinute+2)
	}
}

// Two addresses in one slot of the table never add up to a burst: the
// slot counts one address's page loads at a time.
func TestBurstPerAddress(t *testing.T) {
	var l limiter
	l.seed = 1
	a := "10.0.0.22"
	b := ""
	for i := range 1 << 16 {
		ip := fmt.Sprintf("10.1.%d.%d", i>>8, i&255)
		if slot(addrKey(ip), 1) == slot(addrKey(a), 1) {
			b = ip
			break
		}
	}
	if b == "" {
		t.Fatal("no address shares 10.0.0.22's slot")
	}
	for i := range pagesPerMinute {
		ip := a
		if i%2 == 1 {
			ip = b
		}
		if l.burst(now, ip, true) {
			t.Fatalf("page %d from %s: a burst, though neither address loaded %d", i, ip, pagesPerMinute)
		}
	}
	for range pagesPerMinute {
		l.burst(now, a, true)
	}
	if !l.burst(now, a, true) || !l.burst(now, a, false) || l.burst(now, b, false) {
		t.Fatal("an address past the limit in its own slot is a burst, and only it")
	}
	// IPv6 /64s that differ only in bits a 32-bit fold would lose are
	// told apart too.
	var v6 limiter
	v6.seed = 1
	x, y := "2001:ddb:0:63::1", "2001:df3:0:4b::1"
	if slot(addrKey(x), 1) != slot(addrKey(y), 1) {
		t.Fatal("the two /64s no longer share a slot; pick two that do")
	}
	for range pagesPerMinute + 1 {
		v6.burst(now, x, true)
	}
	if v6.burst(now, y, false) {
		t.Fatal("another /64 took a crawler's burst")
	}
}
