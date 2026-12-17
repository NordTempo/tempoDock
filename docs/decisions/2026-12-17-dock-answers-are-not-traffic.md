# Dock's own answers aren't an app's traffic

Status: accepted (decided by the agent for the coordinator). Amends
[0033](0033-traffic-statistics.md) (what traffic counts) and
[0050](0050-stop-start-service.md) (a stopped service's domains) and
[0070](0070-sleeping-environments.md) (the wake check's answers).

## Context

A stopped service keeps its domains, and Dock's proxy answers them `503`
saying the service is stopped. Those answers were counted as the
service's traffic like any other: a crawler that kept visiting a stopped
service's domain showed up as 5xx in its requests and on the board, and
once a minute held at least 5 of them (and 5% of its requests) it opened
or regressed a "5xx answers" error issue, with its new or regressed
alert. The app wasn't running, so none of them were its errors.

An asleep environment's wake check does the same: a request that waits
past its hold gets a `503` (waking), which reloads itself every 2 s in
a browser, and Caddy logged it on the app's route.

## Decision

| Topic | Decision |
|---|---|
| Stopped services | A stopped service's route counts no traffic: its requests are in no access log, so the Requests tab, the board's traffic and error issues all leave them out alike. A stopped service serves nothing, so it has no traffic |
| Where | Core leaves `Traffic` off on the route of a stopped service, which works on every node as it is. A node's Caddy also keeps the stopped answer out of the access log per request (`log_skip`), because a counted wildcard's logger matches a stopped service's exact hostnames under it too; that part needs the node updated. Both decide per request from the routes loaded, so a stop or start mid-minute splits the minute exactly: requests the app answered count, Dock's `503`s don't. Stop switches routes before it removes the container, so once its routes apply no `502` from a stopping container is counted either |
| Waking answers | The wake check's own `5xx` (waking, or too many waiting) goes to the client as before, out of the access log (`log_skip` in the check's response handling). A request the check lets through is counted with the app's answer. Needs the node updated |
| Open issues | Stopping a service leaves its error issues as they are: from now on a "5xx answers" issue only counts errors from while the app ran. One that Dock's own `503`s opened before this is resolved by hand |

### Why not the alternatives

- **Skip stopped services when traffic opens issues**: the requests
  would still show as 5xx in the Requests tab and on the board, and the
  check would read whether the service is stopped now, not when the
  minute was counted, so a start mid-minute would still open an issue.
- **Count them as requests but not as 5xx**: a `503` from a stopped
  service isn't a success either; any class misstates it, and telling
  the node which answers are its own is a protocol change for numbers
  nobody reads.
