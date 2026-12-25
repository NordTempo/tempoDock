# Quieting errors

Status: accepted (Saile's pick, mock B, with existing channels switched off too). Amends [2026-12-18-errors-page-shows-what-changed](2026-12-18-errors-page-shows-what-changed.md) (what it left out: ignoring for a while, an expected state, a spike's alert, muting one issue); amended by [2026-12-25-known-noise-is-not-an-error](2026-12-25-known-noise-is-not-an-error.md) (Dock ignores an issue itself)

## Context

Some errors are expected and stay for a while, and they are annoying to
look at. After the Errors page showed what changed:

- Ignore was forever and silent, even if the error later ran at ten
  times its rate. Resolving a steady error brought it back as regressed
  within minutes, with another alert.
- An issue's spike showed on the page but sent no alert and no live
  event, so the Errors count in the top bar didn't move when it began.
- Error alerts were warnings, and every channel, phones too, sends
  warnings by default, so every new or returning error notified
  everyone. Channels filtered by severity only.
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
| Channels opt in | A channel sends error alerts (`new_error`, `error_regressed`, `error_spike`, a site's ones too) only when it opts in: "and errors" on its row in Settings › Alerts, `--errors` on `dock alerts channel add` or `dock alerts channel set`. The severity filter stays as it is; the opt-in is one more filter, not a severity. Off by default, phones too |
| Existing channels | Switch off too, in the migration: everyone starts with error alerts off and opts a channel in. Saile's call over keeping them on: the noise people complained of came from these channels, and a channel that wants errors is one click away. The upgrade note says it: error alerts no longer notify unless a channel opts in |
| Ignore until | Ignore takes one end: a time (tomorrow, a week, a date), a number of errors more, or a spike; none means for good. Seen once the time has passed or the count reached, the issue comes back as regressed and alerts, saying it was ignored for a while. A time that passes with no error brings nothing back: the issue stays resolved until it is seen |
| Expected | No state of its own: an expected error is one ignored until it spikes. It stays out of the open list; when it spikes it comes back open, with the spike's alert. One more state would be one more filter and label on every list for what ignore already does |
| Mute | Folds into ignore. Muting one issue's alerts while it stays open would leave an issue on the page nobody acts on; ignoring for a while hides it and its alerts together, and the channel opt-in quiets error alerts as a whole |
| Ignores before this | Stay for good, and the API's ignore with no body still means for good |
