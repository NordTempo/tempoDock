# 0119: Release verdicts and outages in analytics

Status: accepted (Saile, 2026-11-29: the whole-page mock v3, its
Overview opens with the latest release's verdict and Roll back, a
Releases table under the chart and outage bands on it)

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
went live are compared (`ListSiteReleases`, newest first).

**One store request.** The store's `/v1/compare` takes up to 32 windows
and the site's goals, and answers each window's visitors, sessions that
began in it, those that bounced, visitors who reached any goal, and
LCP's 75th percentile with its samples. Two scans, events and vitals,
each joined to the windows as a VALUES table and bounded by the first
window's start and the last one's end; counts are approximate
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

**Roll back where it is seen.** The newest release's verdict stands
above the numbers while it is a week old at most. When it is worse or
mixed, the release still serves and the reader may deploy, Roll back to
the release before it opens the service's own rollback confirm, with
its CLI equivalent. A worse verdict links to the service's Errors tab:
the analytics view has no errors of its own.

**Outages from uptime checks.** `SiteStats` carries the confirmed downs
of the service's uptime checks in the range (`ListSiteDowns`), drawn as
red bands with how long they lasted. Blips and probe problems are left
out: they weren't outages.

`dock analytics releases <site>` prints the same table.

## Consequences

- A verdict is a hint, not a test result: windows differ in hour and
  weekday, and several releases a day leave each a short window that
  stays early.
- Sites whose releases are minutes apart compare little; the table
  says too early rather than guess.
- Estimating the visits an outage lost is left out: the chart shows the
  dip.
