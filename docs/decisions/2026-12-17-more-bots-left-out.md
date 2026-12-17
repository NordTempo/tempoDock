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
