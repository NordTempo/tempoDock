# 0119: Release verdicts, outages and missed visitors in analytics

Status: accepted, amended 2026-12-09 (see Roll back where it is seen)
(Saile, 2026-11-29: the whole-page mock v3, its
Overview opens with the latest release's verdict and Roll back, a
Releases table under the chart, outage bands on it and "+ about N the
script missed" under Visitors)

## Context

Dock deploys the site and counts its visits, so it can say what a
release did to them: something a script-only tool can't. The mock leads
the Overview with the newest release's verdict ("Looks worse: fewer
visitors reach the goal and pages load slower"), with Roll back next to
it, lists the latest releases with theirs, and shades the chart where
the service's uptime checks saw it down. Release ranges mean the site's
service's releases, not Dock versions.

## Decision

**Windows by release.** A release's after runs from when it went live
until the next release went live, now, or a week later, whichever is
first; its before is as long, up to when it went live. The same hours
before keep the day's shape mostly out of a short window, and a week at
most keeps the season out of a long one. The latest 16 releases that
went live are compared (`ListSiteReleases`, newest first). A site that
moved to its service (a `moved` marker) kept its analytics ID, so its
visits before the move were another service's: no window reaches back
past the latest move, and releases from before it aren't compared. The
traffic chart's outage bands and deploy markers start at the move too,
and the missed-visitor estimate at the first whole hour after it.

**One store request.** The store's `/v1/compare` takes up to 32 windows
and the site's goals, and answers each window's visitors, sessions that
began in it, those that bounced, visitors who reached any goal, and
LCP's 75th percentile with its samples. One query each for events and
vitals, a scan per window read together with UNION ALL, so each scan
reads only its window's days: joining the events to the windows as a
VALUES table took five times as long (183 ms against 52 ms at p95 for
16 releases over a year of 1M events). Counts are approximate
(HyperLogLog, reservoir) as for filtered queries. `make perf` times 16
releases over each range against the 200 ms budget of the store's other
views.

**Counts, so chance can be told.** Bounce rate and goal rate are
compared with a two-proportion z test at 99% (four numbers a release,
so a 95% test would cry wolf); a change counts when it is past that and
big enough to matter: 3 points of bounce rate, a tenth of the goal rate
before. LCP has no such test from a p75, so it counts at a fifth slower
or faster and 200 ms at least, with 30 samples each side. The verdict is
worse or better when the changes all go one way, mixed when they don't,
same when none counts, and early while either side has fewer than 30
sessions. Visitors are shown, never judged: traffic moves for reasons a
release doesn't cause.

**Roll back where it is seen.** (Superseded 2026-12-09, Saile: visits
move with marketing and much else, so a release's verdict is no reason
to lead the Overview or offer Roll back there. The banner is gone; the
Releases table sits below every panel and shows the newest five.) The
newest release's verdict stood
above the numbers while it is a week old at most. When it is worse or
mixed, the release still serves and the reader may deploy, Roll back to
the release before it opens the service's own rollback confirm, with
its CLI equivalent. A worse verdict links to the service's Errors tab:
the analytics view has no errors of its own.

**Outages from uptime checks.** `SiteStats` carries the confirmed downs
of the service's uptime checks in the range (`ListSiteDowns`), drawn as
red bands with how long they lasted. Blips and probe problems are left
out: they weren't outages.

**Visitors the script missed.** Dock's proxy sees every page a browser
loads, the script only those where it ran: blockers and visitors who
leave before it loads go uncounted. Caddy adds the request's
`Sec-Fetch-Dest` and `Sec-Purpose` to each counted line (next to the
user agent of ADR 0116), and the traffic counter counts page loads:
GETs answered 2xx that a browser fetched as a document, not a prefetch,
not from a bot. They are a column of the hour points
(`traffic_stats.documents`), kept 30 days, and a new field on the
node's drain that older nodes leave out. The store's compare also
counts the script's page loads: page views carrying the wait for the
first byte, which only the first view of a load sends. Without filters
and within the proxy's 30 days, `SiteStats` sets the two against each
other from the first hour that has proxy page loads to the range's
last whole hour (the proxy counts by the hour, so both sides end
there), and turns the difference into visitors at the script's visitors per page load. No
estimate under 50 page loads, or when the script saw fewer than half
of the proxy's: then it is likelier missing from pages than blocked.
It costs one more store request, only for sites whose service has
proxy page loads.

`dock analytics releases <site>` prints the same table.

## Consequences

- A verdict is a hint, not a test result: windows differ in hour and
  weekday, and several releases a day leave each a short window that
  stays early.
- Sites whose releases are minutes apart compare little; the table
  says too early rather than guess.
- Estimating the visits an outage lost is left out: the chart shows the
  dip.
- The missed estimate is rough: a browser without `Sec-Fetch-Dest`
  (Safari before 16.4) isn't counted at the proxy, a reload counts at
  both ends, and a visitor who blocks the script may load more or fewer
  pages than one who doesn't. The fetch headers are the client's own, so
  forged document requests can bias it; the coverage floor caps that at
  twice the script's loads before the estimate goes away, and nothing
  acts on it.
