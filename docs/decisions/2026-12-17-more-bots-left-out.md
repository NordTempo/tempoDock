# More bots left out of visits

Status: accepted (decided by the agent for the coordinator). Amends
[0116](0116-recognising-bots.md).

## Context

[0116](0116-recognising-bots.md) leaves a page load out when its user
agent, the page's automation flags, missing headers, weak signs, its
network or its rate say it is a bot's. All of these judge a beacon that
a browser sent. Nothing checked that a browser sent it: a beacon is a
small JSON POST to `/_dock/a/e`, and anything can post one with a
browser's user agent, headers and any referrer. That is how forged
traffic and referrer spam get into a site's numbers, without loading a
single page.

Dock runs the proxy that serves the pages as well as the analytics, so
it can tell.

## Decision

### A beacon must follow a page request

| Topic | Decision |
|---|---|
| Where they meet | On each server. Its Caddy sends `/_dock/a/*` to its own daemon's ingest and its access log to the same daemon's traffic counter, so the page request and its beacons are seen by one process: no protocol change, nothing crosses servers. The counter hands the ingest each page request on an analytics hostname (`traffic.Counter.OnPage`, `ingest.PageServed`) as it parses the line |
| What Caddy logs | Counted routes with analytics groups add the client's address (`log_append ip {http.vars.client_ip}`) to every access log line, not only downloads'. It is the address the ingest gets for beacons (`X-Dock-Client-Ip`), from the same placeholder, so behind Dock's tunnel both are the visitor's (`CF-Connecting-IP` from a trusted loopback). The counter keeps no address: it hands it on and drops the line, as before |
| A page request | A GET whose `Sec-Fetch-Dest` is `document`, `iframe` or `frame`, or that has none (a browser that doesn't send it). Any status: a 404 page with the script sends a page view too. Prefetches count, so a prerendered page activated later finds its request |
| The table | In the ingest: the last time each address loaded a page on each hostname, in a fixed table of 8,192 buckets of two (320 KB, allocated at the first page request, never on a server without analytics). An address is an IPv4 address or an IPv6 /64, as the rate limits count it. A new address takes its bucket's older slot. A bucket that had to forget a visit still in its window lets every beacon of its addresses through for that window: a full table, or a flood of page requests meant to fill it, never drops a visitor it forgot. A second table (1,024 slots) keeps when each hostname last had a page request |
| The rule | A beacon from an address that loaded no page on its hostname in the last 2 hours is left out with its own reason, `no_page` (`analytics.BotNoPage`): a page view becomes a `KindBot` counted in `bot_days`, its other beacons are dropped uncounted, as for every reason. Every beacon that passes renews the entry, so a single-page app's route changes keep counting while the visit goes on |
| Not the seconds the request asked for | A single-page app sends page views for route changes no page request precedes, a prerendered page sends its page view when it is shown, a page opened in a background tab when the visitor gets to it, and an error or vitals beacon comes when the page is hidden. Seconds would drop all of them, and the visit gap (30 minutes) still drops a background tab opened later and the vitals of a page read for longer. The window doesn't make the check weaker against what it is for: an address that never loaded a page is caught whatever the window |
| When Dock can't see the page | A hostname with no page request in the last 24 hours isn't checked: its route isn't counted, the Caddy config predates the address field, or something in front of Dock serves its pages. A page the browser had without asking the server for it (its cache, a service worker, a prefetch, perhaps through another address) can't have a request: the script says so (`c`, from navigation timing's `transferSize`, `workerStart` and `deliveryType`), that page view isn't checked, and it adds its address to the table like a page request, for the page's later beacons |
| Through Cloudflare | Behind Dock's tunnel, cloudflared connects from loopback and Caddy takes the visitor's address from `CF-Connecting-IP` for both the access log and the beacon, on a tunnel-mode server and on a direct server's tunnel listener alike (`TestIntegrationTunnelPageAndBeaconAgree`, real Caddy). A hostname proxied by Cloudflare straight to a direct server's public address (not something Dock's Cloudflare integration sets up, but a site can) reaches Caddy from whichever edge address takes each request, so the page and its beacon can arrive from different ones. A beacon from an address in Cloudflare's published edge ranges is never left out as `no_page`: losing real visits is worse than letting forged beacons through that edge. The check costs about 100 ns, only when the table has no entry |
| Streaming pages | Caddy logs a request when the response ends. The script now waits for `DOMContentLoaded` when the page is still loading, so a streamed page's view comes after its request is logged. Dock's own tag is `defer`, which already ran after that |
| Cost | `PageServed` is 34 ns and allocates nothing; the counter's line on an analytics hostname is 127 ns and one allocation (the address) more, 1.56 µs in all. The ingest's event is unchanged within noise (4.6 µs). The core script grows 64 bytes gzipped, to 1,404 |
| The Bots view | The reason reads "Sent without loading the page" |

### Why not the alternatives

- **A signed token in the page** (the proxy stamps each page, the beacon
  returns the stamp): proves the page more strongly, but means changing
  every HTML response, breaks pages cached anywhere, and a scraper still
  gets a valid token by loading the page once, which this check already
  requires.
- **Matching the page's path**: route changes and redirects make the
  beacon's URL differ from the request's, and the address and hostname
  already prove a page was loaded.
- **Per-site thresholds for unmatched beacons**: a flood of forged
  beacons would turn the check off for the site it targets.

### A visitor who never engaged

A headless browser that runs the script passes the header checks, and
one built to pass for a desktop browser shows at most one weak sign:
too few to leave it out. What it doesn't do is act like a person. It
never presses, types, touches or moves a pointer, and it leaves within
moments.

| Topic | Decision |
|---|---|
| Engaged | A trusted (`isTrusted`) `pointerdown`, `pointermove`, `keydown`, `touchstart` or `wheel`, or the page visible for 5 s at a stretch (the wait starts over each time the page is shown). Scrolling isn't counted: a scraper scrolls to load lazy content, and a person's scroll comes with a wheel, touch or key anyway |
| When the page view goes | It waits for the visitor. The script holds the page load's page view, and every beacon after it, until the visitor engages or the page is hidden (`visibilitychange`, `pagehide`), then sends them in order. Each beacon carries `g`: 1 engaged, 0 not. So the ingest decides once, on the beacon itself, and a visit is never counted and taken back later. Visit counts stay stable, and no server keeps page loads waiting |
| The rule | A beacon with `g` 0 and any sign (missing headers or a weak sign, score 1 to 4) is a bot's, `idle` (`analytics.BotIdle`), "No interaction, with signs". With no sign it is kept and marked `Idle` (`id`), and the store leaves an idle event from a hosting network out as `hosting`, as it does one with signs. A real visitor who bounces without a sign still counts. A beacon from a script that predates `g` is judged as before |
| Consent | On a site where everything waits for consent, `dock.consent(false)` drops what is still held: a page view the visitor consented to but withdrew before it went is never sent |
| Why hold, not send twice | Sending the page view at load and the engagement later means taking visits back once they're counted, or keeping every suspect page view in memory, per server, until its engagement comes or doesn't. Holding it in the page costs nothing on the server |
| Cost | Nothing measurable in the ingest. The core script grows 266 bytes gzipped, to 1,670. Five capturing listeners (window-level `touchstart` and `wheel` are passive in browsers by default) and one timer per page; no work after the visitor engages |

### Why not the alternatives

- **Engagement as one more weak sign in the score**: without another
  sign, no engagement alone says little (a real visitor bounces), and
  with one it says a lot. Requiring both is the rule above.
- **Counting scroll as engagement**: see above.

### More headless signs

| Sign | Weight | Why that much |
|---|---|---|
| WebGL renders in software: the unmasked renderer names SwiftShader or llvmpipe (`a` 32) | 2 | Headless Chrome on a server has no GPU and renders WebGL with SwiftShader, or llvmpipe through Mesa. A real desktop does too when its GPU is blocklisted, in a VM, or on Linux without drivers, so it is a weak sign |
| `navigator.languages` is empty (`a` 64) | 3 | Every browser lists at least one language; older headless Chrome and scripted engines list none. A browser that does is broken or scripted, but nothing makes that certain, so it doesn't reach 5 alone |
| A desktop Chrome 90+ user agent on https without `navigator.userAgentData` (`a` 128) | 2 | Chrome has had it in secure contexts since 90, and Edge, Opera and Brave too; the script asks only in a secure context, so a page framed by a plain-HTTP one isn't marked. Without it, the user agent was written by something that isn't Chrome: a scraper's engine, or a person's user agent switcher. That engine lacks `window.chrome` too (`a` 8, 2), so the two count once, as one cause |

No new sign reaches 5 alone; each adds to the score like the others,
and with no engagement any one of them leaves a page load out as `idle`.

**Chrome on an iPad isn't Chrome's engine.** It runs WebKit, and asks
for desktop sites by default with a Mac's user agent plus `CriOS/`, so
the user agent reads as desktop Chrome on macOS. The signs only Chrome's
engine shows (no `window.chrome`, no `userAgentData`, no
`Sec-Fetch-Site`, a Chrome version behind) now skip any user agent with
`CriOS/`, as they skipped Chrome on iOS before.

**WebGL is lazy and once.** Making a WebGL context takes milliseconds
and can start the GPU process, so the script never does it at load or
on a visitor's input. It asks only when the page is hidden with the
page view still held, that is never engaged, once a page load; it keeps
the answer and releases the context at once, so a page using WebGL
itself keeps all of its contexts. Every later beacon sent before the
visitor engages (a custom event, an error, the vitals) carries the
answer too. A visitor who engages never pays for it. Software WebGL
only matters without engagement anyway: with any sign, that leaves the
page load out as `idle`. An idle page view from the browser's cache
still adds its address to the page table, as a page request would: the
page was loaded, and the visitor may engage after it.

The three signs cost the core script 221 bytes gzipped, to 1,891. The
ingest's check is three more bit tests.

Left out: `navigator.hardwareConcurrency`, `deviceMemory` and screen
depth separate servers from desktops poorly; permission and
notification quirks need asynchronous calls; canvas and audio
fingerprints are what the script never collects.

## Consequences

- A forged beacon from an address that loaded nothing counts as
  `no_page` in the Bots view instead of as a visit.
- A script that loads one page first, or sends `c`, gets past this check;
  the other checks still judge it. The check stops beacons posted
  blind, which is what forged traffic and referrer spam do.
- Real visits are lost where the page request and the beacon come from
  different addresses, or where Dock never got the line: a site behind
  another CDN Dock doesn't trust (whose edge addresses Dock already
  counts as visitors, and whose cached pages Dock never sees; Cloudflare's
  edge is let through), a browser switching
  between IPv4 and IPv6 between the page and the beacon, a visit
  resumed after more than 2 hours idle without a page load, or an
  access log line lost on its way to the counter (UDP, which a busy
  server drops before it slows a request). These show as `no_page`, so
  a site that loses many can see it. A switch per site to turn the
  check off is left until a site needs one.
- Beacons other than page views are checked too, so forged custom
  events and errors stay out of goals and error alerts; the vitals of a
  page left open more than 2 hours without a beacon are dropped,
  uncounted.
- A daemon restart forgets both tables: a hostname isn't checked until
  its next page request, and a single-page app's visit that began
  before the restart loses its route changes until its next page load.
- A page view now reaches the ingest when the visitor engages (usually
  within a second), after 5 s visible, or when the page is hidden, not
  at load: the live view shows a visitor up to 5 s later, and a visit
  that never engaged starts when the visitor left. A page view whose
  page is closed in a way that fires neither `visibilitychange` nor
  `pagehide` is lost; browsers fire them for every tab close and
  navigation.
- The first time the page is hidden decides its page view: a visitor
  with a sign who switches tabs within 5 s and comes back to read is
  left out as `idle` (their later beacons, engaged, still count). The
  page may never be shown again, so the page view can't wait.
- A headless browser that waits 5 s, or dispatches trusted input, passes
  as engaged, and the other checks are what judge it. One that closes
  its page without hiding it (a headless shell dumping the page after
  2 s does) sends nothing: not a visit, and not in the Bots view either.
