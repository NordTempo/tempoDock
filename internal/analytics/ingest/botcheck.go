package ingest

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
)

const (
	signalWebdriver = 1

	signalDriver = 2

	signalNoWindow = 4

	signalNoChrome = 8

	signalNoPlugins = 16

	signalSoftwareGL = 32

	signalNoLanguages = 64

	signalNoUAData = 128
)

var chrome120 = time.Date(2023, 12, 5, 0, 0, 0, 0, time.UTC)

func chromeAt(t time.Time) int {
	return 120 + int(t.Sub(chrome120)/(time.Duration(365.25*24/12*float64(time.Hour))))
}

// botScore is the score of headers and signs that makes a hit a bot's.
// No single weak sign reaches it: it takes two (ADR 0116). Below it, any
// sign makes a page load whose visitor never engaged a bot's
// (analytics.BotIdle).
const botScore = 5

func (in *Ingest) botCheck(h http.Header, ua string, agent Agent, b *beacon, page *url.URL, t time.Time) (reason analytics.BotReason, bot string, signs uint8) {
	if known, ok := in.bots.Match(ua); ok {
		return analytics.BotUserAgent, known.ID, 0
	}
	if b.Signals&(signalWebdriver|signalDriver) != 0 {
		return analytics.BotAutomation, "", 0
	}
	version, _ := strconv.Atoi(agent.BrowserVersion)
	// chromium is Chrome's own engine: not Chrome on an iPhone or an
	// iPad, which is WebKit, also when it asks for desktop sites with a
	// Mac's user agent.
	chromium := agent.Browser == "Chrome" && agent.OS != "iOS" && !strings.Contains(ua, "CriOS/")
	headers := 0
	if h.Get("Accept-Language") == "" {
		headers += 3
	}

	if chromium && version >= 76 && page.Scheme == "https" && h.Get("Sec-Fetch-Site") == "" {
		headers += 2
	}
	weak := 0
	if b.Signals&signalNoWindow != 0 {
		weak += 2
	}
	// Another engine behind a Chrome user agent lacks both window.chrome
	// and userAgentData: one cause, counted once.
	switch {
	case !chromium:
	case b.Signals&signalNoChrome != 0:
		weak += 2
	case b.Signals&signalNoUAData != 0 && agent.Device == "desktop" && version >= 90 && page.Scheme == "https":
		weak += 2
	}
	if b.Signals&signalNoPlugins != 0 && agent.Device == "desktop" {
		weak++
	}
	if b.Signals&signalSoftwareGL != 0 {
		weak += 2
	}
	if b.Signals&signalNoLanguages != 0 {
		weak += 3
	}
	switch w, ht := b.Width, b.Height; {
	case w == 800 && ht == 600:
		weak += 3
	case w == 1024 && ht == 768:
		weak += 2
	case w < 200 || ht < 200 || w > 8192 || ht > 8192:
		weak += 3
	}
	switch {
	case (agent.Browser == "Chrome" || agent.Browser == "Firefox") && version > 0 && version < 70:
		weak += 3
	case chromium && version > 0 && version < chromeAt(t)-15:
		weak += 2
	}
	switch {
	case headers+weak > 0 && b.Engaged == engagementNone && headers+weak < botScore:
		return analytics.BotIdle, "", 0
	case headers+weak < botScore:
		return 0, "", uint8(headers + weak)
	case headers >= weak:
		return analytics.BotHeaders, "", 0
	default:
		return analytics.BotSigns, "", 0
	}
}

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

	if !in.limits.allow(t, false, site, ip, 64) {
		in.stats.Limited.Add(1)
		return false
	}
	*e = analytics.Event{Time: t.UnixMilli(), Site: site, Service: service, Kind: analytics.KindBot, Name: bot, Reason: reason}
	return true
}
