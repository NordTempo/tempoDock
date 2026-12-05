package ingest

import (
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
)

// Signals s.js sends as the beacon's "a": what the page saw of
// automation.
const (
	// signalWebdriver: navigator.webdriver, set by every WebDriver,
	// Puppeteer and Playwright browser unless hidden.
	signalWebdriver = 1
	// signalDriver: a test driver's globals (PhantomJS, Selenium,
	// Nightmare, Cypress, Playwright's bindings).
	signalDriver = 2
	// signalNoWindow: no outer window around the page, as in a headless
	// browser (not sent while the page is prerendered).
	signalNoWindow = 4
	// signalNoChrome: no window.chrome, which every Chrome has but an
	// older headless one; weighed only for Chrome off iOS.
	signalNoChrome = 8
	// signalNoPlugins: navigator.plugins is empty, as in headless
	// browsers; every desktop browser lists its PDF viewer. Weighed only
	// for desktops.
	signalNoPlugins = 16
)

// chrome120 is when Chrome 120 shipped; about 12 stable releases follow
// a year (four weeks apart, but for a gap over the new year).
var chrome120 = time.Date(2023, 12, 5, 0, 0, 0, 0, time.UTC)

// chromeAt is about Chrome's stable major version at t, give or take one.
func chromeAt(t time.Time) int {
	return 120 + int(t.Sub(chrome120)/(time.Duration(365.25*24/12*float64(time.Hour))))
}

// botScore is the score of headers and signs that makes a hit a bot's.
// No single weak sign reaches it: it takes two (ADR 0116).
const botScore = 5

// botCheck says whether a beacon is a bot's: its user agent is one Dock
// knows or isbot's patterns match, the page says it is automated, or
// missing headers and weaker signs add up to botScore. bot is the bot's
// ID when its user agent names it. A hit that isn't a bot's comes back
// with signs, its score so far, for the store to weigh with the
// network it came from.
func (in *Ingest) botCheck(h http.Header, ua string, agent Agent, b *beacon, page *url.URL, t time.Time) (reason analytics.BotReason, bot string, signs uint8) {
	if known, ok := in.bots.Match(ua); ok {
		return analytics.BotUserAgent, known.ID, 0
	}
	if b.Signals&(signalWebdriver|signalDriver) != 0 {
		return analytics.BotAutomation, "", 0
	}
	version, _ := strconv.Atoi(agent.BrowserVersion)
	headers := 0
	if h.Get("Accept-Language") == "" {
		headers += 3
	}
	// Chrome sends Sec-Fetch-* to secure pages since version 76; on iOS
	// it is WebKit, which sends them only from iOS 16.4, so it is left out.
	if agent.Browser == "Chrome" && agent.OS != "iOS" && version >= 76 && page.Scheme == "https" && h.Get("Sec-Fetch-Site") == "" {
		headers += 2
	}
	weak := 0
	if b.Signals&signalNoWindow != 0 {
		weak += 2
	}
	if b.Signals&signalNoChrome != 0 && agent.Browser == "Chrome" && agent.OS != "iOS" {
		weak += 2
	}
	if b.Signals&signalNoPlugins != 0 && agent.Device == "desktop" {
		weak++
	}
	switch w, ht := b.Width, b.Height; {
	case w == 800 && ht == 600: // headless Chrome's and PhantomJS's default
		weak += 3
	case w == 1024 && ht == 768:
		weak += 2
	case w < 200 || ht < 200 || w > 8192 || ht > 8192:
		weak += 3
	}
	switch {
	case (agent.Browser == "Chrome" || agent.Browser == "Firefox") && version > 0 && version < 70:
		weak += 3 // years out of date: an old engine in a scraper
	case agent.Browser == "Chrome" && agent.OS != "iOS" && version > 0 && version < chromeAt(t)-15:
		weak += 2 // over a year out of date, when Chrome updates itself
	}
	switch {
	case headers+weak < botScore:
		return 0, "", uint8(headers + weak)
	case headers >= weak:
		return analytics.BotHeaders, "", 0
	default:
		return analytics.BotSigns, "", 0
	}
}

// botHit turns a bot's beacon into the KindBot the store counts, keep
// false when it isn't counted: only page loads are (a bot's other
// beacons would count it twice), and the site's ignored addresses and
// paths and the rate limits apply as they do to visits.
func (in *Ingest) botHit(r *http.Request, page *url.URL, site, service int64, reason analytics.BotReason, bot string, e *analytics.Event) (keep bool) {
	if e.Kind != analytics.KindPageview {
		return false
	}
	ip := r.Header.Get(ClientIPHeader)
	if in.Rules.skip(site, cut(cmpStr(page.EscapedPath(), "/"), maxPath), ip) {
		in.stats.Excluded.Add(1)
		return false
	}
	t := in.now()
	// A bot hit is spooled small; 64 bytes keeps it within the site's byte
	// budget for the second too.
	if !in.limits.allow(t, false, site, ip, 64) {
		in.stats.Limited.Add(1)
		return false
	}
	*e = analytics.Event{Time: t.UnixMilli(), Site: site, Service: service, Kind: analytics.KindBot, Name: bot, Reason: reason}
	return true
}
