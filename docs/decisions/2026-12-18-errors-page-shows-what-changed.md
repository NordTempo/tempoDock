# The Errors page shows what changed

Status: accepted (Saile's pick, mock E with mock D's issue page); supersedes in part [0062](0062-org-alerts-and-operators.md) (when an issue is new); superseded in part by [2026-12-25-errors-now-and-stopped](2026-12-25-errors-now-and-stopped.md) (the page and an issue's page)

## Context

Since [2026-12-17-errors-only-on-the-errors-page](2026-12-17-errors-only-on-the-errors-page.md)
the Errors page is the only place errors show. On a seeded org it had
four problems:

- An issue was new while the release it first appeared in was still
  live, so a warning from a month ago topped the list on a service that
  had not deployed since.
- A spike hid. An issue running at 400 an hour instead of 3 was
  "ongoing" and sorted below steady noise, because the list sorts by
  the day's total.
- Expected errors that run all day sat among the real problems. Resolve
  brought them back as regressed within minutes; ignore silenced them
  for good, even if they grew tenfold.
- Nothing said what came in since you last looked, and nothing outside
  the page pointed to it.

## Decision

| Topic | Decision |
|---|---|
| New | An issue is new for its first 24 hours, whatever release is running. The release it started in stays on the issue ("new in r6") |
| Usual rate | An issue's errors per hour over the 7 days before the last 2 hours, counting only hours since it was first seen. The hourly counts already kept for 7 days are enough |
| Spike | An issue at least a day old spikes while the last full hour, or the one running, has at least 20 errors and at least 10 times its usual rate. It spikes since the first hour of that run |
| Seen | Each person has a seen time per org: when they last opened the Errors page with no filter. Opening it moves the time to now; the page still shows what came before it |
| The page | Opens on what changed since you looked, newest first: issues that are new, came back or began to spike since your seen time, each with Resolve and Ignore, next to the releases that went live in that time. Every other open issue folds into one line with its day's total. Earlier widens the window a day at a time |
| One issue | Has its own page and link, with its week of hourly counts, the releases in that week, where it was seen and its latest sample. Alerts about an issue link to it |
| Errors tab | Shows how many changes wait since your seen time |

## Left out

- Breadcrumbs (what a visitor did before a browser error): the analytics
  script would have to record them first.
- Ignoring for a while or until a count, and an "expected" state: a
  steady error leaves the changes once seen, without a click.
- Alerting on a spike of one issue, and muting one issue's alerts:
  delivery stays as it is.
