# 0116: Recognising bots

Status: accepted (Saile, 2026-11-29)

## Context

Dock Analytics ([0037](0037-analytics.md)) left a hit out as a
bot's when its user agent contained one of 21 words ("bot", "crawl",
"headless", "curl/"...). Nothing else was checked. A scraper or scanner
driving a real Chrome with a browser's user agent ran the script and
counted as a visitor, and since Dock adds the script to every page
itself ([0106](0106-dock-adds-the-analytics-script.md)), every such page
load reached the ingest. Saile compared a site's numbers with the tool they
used before and found Dock's clearly higher.

Two things were also missing: what the left-out hits were (they were
dropped and forgotten), and the crawlers that never run JavaScript, which
are most AI crawlers. Dock serves the sites, so its proxy sees those
requests; the analytics script never does.

## Decision

**A bot catalogue, shared.** `internal/analytics/bots` names about 150
bots by a token in their user agent, each with its operator and what it
does (AI training, AI search, an agent fetching for a person, search,
SEO, link previews, monitoring, scanners, automated browsers, HTTP
clients). Anything else isbot's patterns match (Unlicense, vendored as
generated Go by `scripts/bots/build.mjs`) is a bot without a name.
Plain-text patterns are checked with `strings.Contains`; the six with
lookarounds Go's regexp can't express are written by hand; each
remaining expression runs only when the text it needs is there, which
took the uncached check for a browser from 141 µs to 6.5 µs. Callers go
through a bounded cache (4,096 user agents, about 25 ns a hit).

**The ingest leaves out more.** In order: a user agent the catalogue or
isbot recognises; the page reporting automation (`navigator.webdriver`,
a test driver's globals), which the script now sends as `a`; or a score
of 5 from missing headers every browser sends (Accept-Language 3,
Chrome 76+ without Sec-Fetch-Site on https 2) and weaker signs (no outer
window 2, an 800x600 screen 3, 1024x768 2, a screen under 200 or over
8,192 pixels 3, Chrome or Firefox older than 70 3, Chrome off iOS more
than 15 releases behind the current one 2, Chrome without `window.chrome`
2, a desktop browser listing no plugins 1). No single weak sign reaches
5. A kept event carries its score as `Signs`. One address loading more
than 120 pages a minute is left out as `rate`, and so are its other
beacons that minute, uncounted. Each slot of the ingest's address table
counts one address's page loads (another address in the slot starts
over, so two never add up to a burst); the table grows from 16 to 48 KB.

**The store adds the network.** It downloads DB-IP's IP to ASN Lite (CC
BY 4.0) next to the city database each month and looks up each event's
/24 once. A curated list names hosting providers (AWS, Google Cloud,
Azure, Hetzner, OVH, DigitalOcean...) and networks that only run
scanners and crawlers (Censys, Driftnet, ONYPHE, ByteDance...); every
other network ipverse's as-metadata (CC0) classes as hosting is one too,
generated into a sorted list by `scripts/bots/hosting.mjs` (about 9,700,
binary searched). Its transit and access-provider networks are left out:
the hosting class holds some ISPs, Telenor Norge among them. Anything
from a scanner network is a bot's; from a hosting network, an event with
`Signs` of 2 or more is. Someone browsing through a VPN on a hosting
network still counts unless their browser also looks automated.

**Left out is counted, not forgotten.** A bot's page load becomes a
`KindBot` event (its bot ID and reason) that the store adds to
`bot_days`: a count per UTC day, site, bot, network and reason, outside
the site's event budget. Its other beacons are dropped without a count,
so a page load counts once. Nothing else of a bot hit is kept.

**Bots at the proxy.** Counted routes add the user agent to Caddy's
access log line (`log_append`, in every Caddy Dock has shipped). The
traffic counter matches it against the catalogue and counts each bot's
requests and bytes per hostname; the minute tick stores them per service
and hour (`traffic_bots`, migration 0149), kept as long as the hour
points. The user agent itself is never stored.

**A Bots view** on each site shows each bot's requests at the proxy
grouped by what it does, requests per day from people and from bots, and
the page loads left out of visits by bot or network and reason. Visits
from AI assistants' answers (chatgpt.com, perplexity.ai, claude.ai,
gemini.google.com...) count as their own channel, `ai`.

**The script ships without its comments.** Whole-line comments are
stripped when the script is built, so explaining it costs visitors
nothing: the core script is 1.2 KB gzipped with the new checks, from
1.6 KB.

## Consequences

- Sites' visitor numbers drop where scrapers ran the script; the Bots
  view says by how much and why.
- The counter parses one more field per request (about 250 ns and one
  allocation); `BenchmarkCounterAdd` now includes a user agent.
- The analytics store downloads one more database a month (about 8 MB).
- Rate-based detection (bursts per address, per-site baselines) is left
  out: the checks above cover what it would mostly catch. Allow, Slow and
  Block rules per kind of bot at the proxy are the next step, recorded
  in their own ADR.
- The catalogue and network list need upkeep as bots appear; IDs never
  change, since counts are stored by them.
