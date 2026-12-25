# Errors: happening now, and stopped

Status: accepted (Saile's pick, mock A); supersedes in part [2026-12-18-errors-page-shows-what-changed](2026-12-18-errors-page-shows-what-changed.md) (the page and an issue's page)

## Context

The page opened on a feed of what changed since you looked, between the
releases that went live, with everything else in a fold. It answered
"what is new to me", but not the first question: is something wrong now?
An error that stopped yesterday looked like one that runs. The feed grew
long with releases, each row had two buttons whose words (resolve,
ignore, regress) had to be learned, and titles began with a database's
process number. An issue's page led with a chart and a table of facts;
the message was last.

## Decision

| Topic | Decision |
|---|---|
| Two halves | "Happening now" is seen in the last hour, "Stopped" is not. Within each, spiking, then back, then new, the last two for a day. The rest folds into one line: "3 more as usual, 381 in 24 h", "2 older" |
| New to you | Bold, for as long as you stay. The seen time, the menu's count and what makes a change stay as they were |
| Left out | The rows of releases, the times down the side, "N changes since you looked", Earlier, and graphs in the list. An issue says the release it was first seen in |
| Who notices | "Seen in": browser, requests or logs. For an error found only in logs Dock can't tell whether visitors were hit, so it doesn't say |
| Done | One button for resolve and ignore: Fixed, Expected (hidden until it spikes), or hidden for a while or for good. Undo, and Reopen on the issue's page, open it again as it was, but for the alert that closed with it: `DELETE /api/v1/errors/{id}/resolve`, `dock errors reopen`. The API and CLI keep resolve and ignore |
| Fixed and hidden | A fold at the foot, in place of the checkbox |
| Titles | The UI takes off a database's time zone, process number and level, a terminal's colours, and names 5xx minutes "Requests failing with 5xx". The API, alerts and `dock errors` keep them as logged, and grouping doesn't change |
| An issue's page | A sentence on how it is doing, its latest sample, its week, then the facts. The state row, the fingerprint and the releases on the chart go; the API (`dock errors show --json`) has them |
| Monitor's Errors | Keeps its layout, with the same titles |
