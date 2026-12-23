# Monitor is back, and no More menu

Status: accepted (Saile's pick, mock A "Monitor is back"); supersedes in part [2026-12-22-a-path-bar-inside-projects](2026-12-22-a-path-bar-inside-projects.md) (a service's pages, its More menu), [0076](0076-service-page-in-nine-tabs.md) (Jobs and History) and [0111](0111-shells-in-running-containers.md) (the Shell tab)

## Context

A service's bar had seven pages and a More menu with six others. Three of
Monitor's views were in the bar and two under More, though all five share
one set of charts, so nothing said they belong together. Domains was
under More and in Settings.

## Decision

| Topic | Decision |
|---|---|
| Tabs | Overview, Monitor, Releases, Run, Data (databases), Variables, Settings. All in the bar, nothing under More |
| Monitor | The charts, and a row of views under them: Logs, Requests, Traces, Errors, Resources. Without a domain, Logs and Resources |
| Errors | The number of open ones is on the Monitor tab and on its Errors view; an uptime check that is down shows on the tab and on Resources |
| Releases | What History was: the releases, the last push, then activity |
| Run | What Jobs was, with the shell on it: "Open a shell", for admins, connects at once. An address that opens it (`G` then `X`, a link) waits for Connect |
| Domains | In Settings only |
| Addresses | `/releases` and `/run`; `/history`, `/jobs` and `/shell` redirect |

## Consequences

- Requests and Errors are one press further away than they were; `G` then
  `T` or `E` still opens them from anywhere on the service.
- The `···` menu lost Run a command, now that Run is a tab.
- Closing the shell, or leaving Run, ends the session. Links to Run keep
  it open while you are there.
