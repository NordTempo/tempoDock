# A server Dock can't reach is unknown, and one it updates is updating

Status: accepted (decided by the agent, direction agreed with Saile)

## Context

While the server `homelab` was updating, its project page said every
service on it had failed: the sidebar counted `2 failed`, the
environment switch had a red mark, each service had its own "has no
running container. Redeploy or roll back." line and the table showed
"✕ no container", next to a line saying the services keep running.

The control plane keeps each service's state in memory, from the
reports of the server it runs on. When the control plane restarts (its
own update comes before its servers'), it has no report for a server
until that server reconnects, and a service with no report reads as
`none`. The console took "Dock has no report" for "the container is
gone". `dock status` already said "unknown" here.

Console updates already record each server as `updating` while the
control plane updates it (`update.go`), but nothing outside the Updates
page used it. Servers on the nightly channel update the same way: a
server only updates when the control plane sends it a release. A server
updated by hand (`install.sh` on it) looks like any other outage to the
control plane.

## Decision

| Topic | Decision |
|---|---|
| Unknown | A service on a server Dock can't reach (offline, incompatible or revoked) is unknown, in a neutral tone, whatever its last report said. It counts toward no failed count (sidebar, environment mark, board, overview) and gets no line of its own; the one "server not reachable" line covers it. Stopped, asleep and not deployed stay as they are: Dock knows those without the server |
| Updating | While the control plane updates a server, from sending it the release until it is back or `nodeUpdateTimeout` (6 minutes) passes, the server is updating. Its line says so, in a neutral tone, and nothing on the page is red because of it. Past the limit, or when the update fails, it is a normal unreachable server again |
| API | `server_updating` on an environment (whenever its server is updating) and on a service's status (with `server_offline`, when the server is away for its update). A `server_link` live event reaches the members of every environment on a server when its link goes down or comes up, or its update starts or ends, so open pages change without a reload. Members never got server events before, so they saw an outage only on their next load |
| Alerts | The `server_offline` alert waits while the server is updating; a server still away past the limit is reported at once, since its offline clock kept running. Nothing else needed a change: Dock raises no alert for a service without a report, a crash loop alert resolves when its service has no container, and `uptime_down` measures whether the public reaches the app, which a node update doesn't stop (if it does, that is a real outage). Status page incidents open only from `uptime_down` and crash loop alerts, so they follow |
| Not covered | A server updated by hand, and the control plane's own restart, look like an outage: the services read unknown, quietly, and the offline alert comes after `server_offline_minutes` as before. Telling those apart needs the server to say it is going away, which a node stopped by its own updater can't promise |

## Consequences

- An update no longer pages anyone or paints a project red.
- A service that really lost its container while its server was away
  shows as failed only once the server is back and reports it.
- `dock status` says "server homelab is updating: last known running".
