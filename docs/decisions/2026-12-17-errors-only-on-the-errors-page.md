# Errors only on the Errors page

Status: accepted (asked for by Saile, 2026-12-17); amends [0062](0062-org-alerts-and-operators.md) (error alerts) and [0076](0076-service-page-in-nine-tabs.md) (the Inbox as the one list)

## Context

New, returning and spiking errors (`new_error`, `error_regressed`,
`error_spike`) showed as alerts everywhere: the Inbox and its count, a
project's problems, its cell on Projects (and so its "needs you" mark),
the phone app's Inbox and lock screen. Some errors are expected and stay
open for days, so they sat in all of those places at once, and the real
problems drowned among them. The Errors page already lists every one.

## Decision

Error alerts live on the Errors page only.

- The web app reads alerts through one function that drops error kinds
  (`isErrorAlert` in `web/src/features/alerts/data.ts`), and live alert
  events skip them too, so the Inbox, its count, a project's problems,
  Projects and the console leave them out without a check of their own.
- The phone app does the same for its Inbox, the tab's badge and the
  lock screen (`isErrorAlert` in `mobile/src/inbox/rank.ts`). An alert's
  own screen still finds one, so a push about an error opens it.
- The API, `dock alerts` and delivery are unchanged: channels still
  send error alerts by their severity (all are warnings), and a channel
  at critical leaves them out.
- With no error alerts left to fold, alert rows are one alert each: the
  "3 new errors on shop.example.com" grouping is gone.

## Consequences

- A project's page and Projects show what needs someone, not errors
  someone already knows about.
- A new error is found on the Errors page, in `dock errors`, or through
  an alert channel, not in the Inbox.
