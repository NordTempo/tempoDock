# Servers are picked by the memory they use

Status: accepted (decided by the owner, 2026-12-23). Supersedes in part [0015](0015-server-pools-and-placement.md) and [0063](0063-moves-without-downtime-and-server-drains.md) (how a server's room is counted), and [2026-12-23-environments-run-on-servers](2026-12-23-environments-run-on-servers.md) (which of several servers)

## Context

When several servers could take an environment, Dock added up the memory
limits of the services on each and took the one with the most left. A
limit is the most a service may use, and most use far less: a server
whose limits add up to several times its memory can be three quarters
empty. So Dock passed over servers with plenty of room, and refused moves
to them.

## Decision

| Topic | Decision |
|---|---|
| Which one | The server using the smallest share of its total memory |
| What it uses | The most it used in the past week, from the 10-minute readings Dock already keeps, so a quiet hour doesn't fool it |
| A service less than a week old | Counts with its limit, since it hasn't shown what it needs |
| After an environment moves | Its past goes with it: each reading says which server it was on (`service_stats.server_id`), so a server counts as if what runs there now had been there all week |
| A service that hasn't run for a week | Counts nothing: it used nothing |
| Kept free | A fifth of every server's memory |
| Moves and drains to a server without it | Refused with the numbers. `--over-memory` moves anyway |
| New environments | Go to a server that has it, even when the project already runs on one that doesn't. When none has, it goes to the project's own server, or else the least full one: an empty environment uses nothing yet, and an install with one server must not stop working |

## Consequences

- If everything on a server gets busy at once, it can still run out and
  the kernel stops some services. The fifth makes that less likely.
- A project's environments of one kind can end up on more than one server.
- In a server's first week, limits decide, as before.
