# Known noise is not an error

Status: accepted (Saile's yes to each rule). Amends [2026-12-15-ignore-errors](2026-12-15-ignore-errors.md) (ignore rules by pattern, which it left out) and [2026-12-18-quieting-errors](2026-12-18-quieting-errors.md) (Dock ignores an issue itself)

## Context

Every site on Next.js opened the same error issue within days: bots send
Server Action IDs like `x` and `0`, Next.js refuses them and logs an
error. Ignoring is per issue and an issue is per service, so each new
site brought it back. "Hide until it spikes" doesn't hold either: bots
send dozens in a minute.

An error page of another site, written to the log, opened four issues at
once, one for every line of its HTML with the word "error". And two
missing database columns counted as one error, because quoted values
don't tell errors apart, so the second hid behind the first.

## Decision

| Topic | Decision |
|---|---|
| Bots' action IDs | `The Server Reference ID did not match the expected format` is no error when its ID can't come from a build of Next.js. No issue, no count, no alert |
| IDs of another build | `Failed to find Server Action`, and the line above with an ID in an old Next.js version's format (40 hex digits), is a tab opened before a deploy, or a bot. Its issue is ignored until it spikes from its first error, by "Dock" |
| Spiking on its first day | Such an issue may: other issues can't, since they alert as new, and this one didn't |
| Seen again | After resolving by itself it is hidden again. Once a person resolved it or stopped ignoring it, it opens as any other, until it next resolves by itself |
| HTML pages | From `<!DOCTYPE html>` or `<html` to `</html>` is one error, if any of its lines reads as one. Its title is the text before the page and the page's `<title>`. A line that starts another error ends the page, so one that was cut short hides nothing |
| Missing names | The quoted name of a column or table that Postgres or MySQL says is missing is part of the error. Those issues get a new fingerprint: each shows as new once |
| Where the lines are | In the service's logs, as written. Only the errors leave them out |
| The list | In code (`internal/errparse/known.go`), short, each with a test of the lines it matches and of close ones it doesn't. A line joins it when it can't be the app's fault, whatever the app |

## Left out

- Rules a person writes (a pattern per service or organization). They
  are one more page to keep, and what asked for this is the same on
  every site.
- Resolving the issues already open for bots. They resolve by themselves
  after 7 days without a new error.
