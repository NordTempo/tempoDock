# One Monitor tab

Status: accepted (Saile's pick, mock D of five); supersedes in part [0076](0076-service-page-in-nine-tabs.md) (the tabs that watch a service) and amends [2026-12-17-errors-only-on-the-errors-page](2026-12-17-errors-only-on-the-errors-page.md) (a failing release shows on its service)

## Context

Watching a service was split over four tabs: Logs, Requests, Errors and
Metrics. To see whether a release broke something you remembered a time
from one tab and looked for it in the next, and each had its own range.
Requests hid Traces and Visitors one level further down. The Overview
said "serving" while one request in thirty failed.

What others have written about this:

- [Site Reliability Engineering, ch. 6](https://sre.google/sre-book/monitoring-distributed-systems/):
  watch latency, traffic, errors and saturation, and the slow tail
  rather than the average.
- [Ch. 12](https://sre.google/sre-book/effective-troubleshooting/): the
  first question is what changed; mark deployments on the graphs of what
  the service does.
- [The SRE Workbook, Monitoring](https://sre.google/workbook/monitoring/):
  the signals users feel belong on the page you land on.
- [NN/g, Tabs, Used Right](https://www.nngroup.com/articles/tabs-used-right/):
  don't split over tabs what people need to compare.
- [WCAG 2.2](https://www.w3.org/TR/WCAG22/) 2.5.7: anything done by
  dragging also works without it.

## Decision

| Topic | Decision |
|---|---|
| Tabs | Overview, Monitor; Jobs, Shell, Data, Variables; History, Settings. Every old address redirects, with the filters its view still has |
| Monitor | Requests, failed (5xx), response time (p95) and CPU on one time axis, with a line where each release went live. A service without a domain has CPU and memory |
| Its views | Logs, Requests, Traces, Errors, Resources under the charts, one route each. `G` then `L`, `T`, `Y`, `E` or `R` opens one |
| Time | One range for all of it (3 hours, 24 hours, 7 or 30 days). Dragging on the charts, a release's name, or Shift and the arrows then Enter picks a stretch, and every view shows only that (app metrics keep the whole range, and say so). Both are in the address and stay from service to service |
| Overview | Requests, failed (5xx), CPU and memory (CPU and memory without a domain), each next to what it was before the newest release |
| A failing release | When over 1% of requests fail since a release went live, still in the last hour, and at least three times the share of the release before it, the service's Needs attention says so, names the path most failures are on, and offers the rollback |
| Visitors | Leaves the service page; the Overview's Visitors row opens the site in Analytics |

The errors themselves stay on the Errors pages and in no other list. A
failing release is not an error to read but a deploy to undo, and it
shows on the one service it is about: not in the Inbox, on the project
or on Projects.

## Consequences

- Traffic keeps its latency buckets by the hour and the minute, so p95 is
  over any stretch of time. The buckets add up the most requested paths,
  the ones the servers time, so a service with very many paths has its
  rarest left out. Hours from before are filled in the same way.
- Logs, traces and traffic take `until` beside `since` in the API;
  `dock logs --until` too. Logs take it without `follow`, which has no end.
- The Logs view lost its own volume chart and its "since" select: the
  shared charts do both.
- CPU history is kept for 7 days, so over 30 days its line covers the
  last week.
- On a window too low to keep the charts in view, Logs starts at the top
  instead of following the newest line past them.
