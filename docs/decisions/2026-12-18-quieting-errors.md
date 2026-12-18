# Quieting errors

Status: proposed. Amends [2026-12-18-errors-page-shows-what-changed](2026-12-18-errors-page-shows-what-changed.md) (what it left out: ignoring for a while, an expected state, a spike's alert, muting one issue)

## Context

Some errors are expected and stay for a while, and they are annoying to
look at. After the Errors page showed what changed:

- Ignore was forever and silent, even if the error later ran at ten
  times its rate. Resolving a steady error brought it back as regressed
  within minutes, with another alert.
- An issue's spike showed on the page but sent no alert and no live
  event, so the Errors count in the top bar didn't move when it began.
- A phone push about an error opened the app's alert screen, which
  shows little more than the push, not the issue page.

## Decision

| Topic | Decision |
|---|---|
| Spike alert | An ongoing issue that begins to spike (as the Errors page defines it) raises `error_spike` about the issue, linking to it, under the same cap of 3 open error alerts per service. Its message gives when the spike began and the usual rate; it stays as it was while the spike goes on, so the alert isn't written every minute |
| When it ends | The alert resolves when the issue stops spiking, or is resolved or ignored. Within an hour an issue's counts only grow, so a spike can only end as an hour turns: open spike alerts are checked once an hour, not every minute. It doesn't expire after a day like the new and regressed alerts: a spike that lasts is still news |
| Finding spikes | The minute's write already counts each issue's hour. One query then picks, among the ongoing issues it counted, those with 20 errors in the last full hour or the one running, and a second sums their week to keep those at 10 times their usual rate; only an issue that spikes with no open alert has its hours read. New issues, most of a busy minute, cost nothing more |
| Live | A spike alert opening or resolving refreshes the Errors count, like a new or regressed one |
| A site's spike | The site-wide `error_spike` from analytics (all of a site's browser errors in five minutes) stays: it catches a burst spread over many issues, which no single issue's rate shows |
| Phone push | A push about one error issue carries the issue's ID, and the app opens the issue's page on the server in its browser. The app has no errors screens; the web page works at phone width, and the browser the app signed in with usually still holds the session. A site's own error alerts, which name no issue, still open the alert |
