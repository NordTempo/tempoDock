# 0123: Crawler rules at the proxy

Status: accepted (2026-12-05)

## Context

The Bots view ([0116](0116-recognising-bots.md)) shows which bots read a
site at Dock's proxy, AI training crawlers that never run the script
included, but a site owner could only watch them. Dock serves the site,
so its proxy is the one place that can answer a crawler before the app
spends CPU and bandwidth on it, and before it wakes a sleeping preview
([0070](0070-sleeping-environments.md)) or meets a login page. robots.txt
asks politely; many crawlers ignore it.

## Decision

**Rules per site, by kind or company.** A site setting, `crawlers`, maps
a kind of bot (`ai-training`, `ai-search`, `ai-agent`, `search`, `seo`,
`preview`, `monitor`, `scanner`, `automation`, `client`) or a company as
the catalog names it (`OpenAI`, `Meta`...) to an action: `allow`,
`slow` or `block`. A company's rule wins over its bots' kind's; a bot
with neither is allowed. Like the other site settings it has a platform
default and a site's own value, and applies to every hostname of the
site's service. Dock's own bots (its uptime probes) are never touched,
and bots the catalog doesn't name (isbot's patterns, no user agent) have
no rules: matching them needs the full check, too slow for every request.
A server that forwards a service since it moved away
([0063](0063-moves-without-downtime-and-server-drains.md)) applies its rules too, since the
forward reaches the app without the new server's Caddy; a change to them
applies routes on every server.

**Dock's Caddy applies them.** A new handler in `cmd/dock-caddy`,
`dock_crawl`, runs first in a route that has rules, after the access log
fields and before the access, wake and trace handlers. Its config is the
catalog's lines in order up to the last bot the rules slow or block,
each with its action (`bots.Rules.Tokens`), rendered by the node from
its own catalog; the user agent is lower-cased once and is the first
line whose token it contains, as `bots.Match` decides, so a more
specific allowed bot is never taken for a blocked one. About 1 µs and
one allocation a request (`BenchmarkCrawlBrowser`).

- **Block**: 403 with a one-line body. `/robots.txt` is always served.
- **Slow**: 60 requests a minute per bot, per service, per server, then
  429 with `Retry-After` to the next minute. A fixed window kept in the
  handler's package, so it survives config reloads, and started over
  each minute, so it holds only the keys one minute saw. The clock is
  read under its lock, so the minute only moves forward.

Either adds `crawl` to the request's access log line. The traffic
counter counts each bot's refused and slowed requests beside its
requests, and its bytes from served requests only (`traffic_bots.refused`, `.slowed`, migration 0152), and the
Bots view shows them, a bandwidth saved estimate (refused requests at
the bot's bytes per served request), and the rules with Allow, Slow and
Block per kind and per company.

**Older parts.** The route field and the counts are optional on the
wire, so no protocol bump: an older node serves every bot, and an older
control plane ignores the counts. A Caddy without `dock_crawl` (a stock
one, or Dock's from before it when an update couldn't install the new
one) refuses the config; the node then loads routes without the handler
until the daemon restarts, as it does for `dock_inject`
([0106](0106-dock-adds-the-analytics-script.md)).

## Consequences

- A site can block AI training crawlers with one setting
  (`dock analytics site set <site> --crawler ai-training=block`), and
  blocked crawlers no longer wake sleeping environments.
- Slow is per server: a service on two servers lets a slowed bot have
  twice the requests. Good enough for crawlers, which don't pick
  servers.
- A crawler that lies about its user agent isn't caught; the Bots view's
  left-out page loads still keep browser-like bots out of visits.
- Rate limits for bots the catalog doesn't name, and rules by network,
  are left out. They would need the check per request that the catalog
  lines avoid.
