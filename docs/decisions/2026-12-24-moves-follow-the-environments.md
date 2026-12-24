# Moves and drains follow the organization's environments

Status: accepted (decided by the owner, 2026-12-23); superseded in part by [2026-12-24-servers-have-no-kinds](2026-12-24-servers-have-no-kinds.md) (an environment off the list, and what is left of pins). Amends [2026-12-23-environments-run-on-servers](2026-12-23-environments-run-on-servers.md). Supersedes in part [0015](0015-server-pools-and-placement.md) (pins) and [0063](0063-moves-without-downtime-and-server-drains.md) (a drain's targets)

## Context

An organization says which servers each of its environments runs on, but
only new environments followed that. A move or a drain could put
production on a server the organization never named for it, and a pin
still sent a project's new environments elsewhere.

## Decision

| Topic | Decision |
|---|---|
| A move by hand | Only to a server the organization runs the environment on. Refused otherwise, with the command that adds the server |
| A drain | Each environment goes to another of its servers with room: one the project already runs on, or else the one using the smallest share of its memory |
| Choosing a drain's targets | Per environment, or for all of a project's. The same rule applies to the server named |
| No other server for one | A problem in the plan, which then doesn't start |
| "Any server", or an environment the organization took off its list | Any server that accepts its kind, as before. Drains prefer one the project already runs on here too |
| Pins | Can't be made anymore. The ones there are keep saying where a project's new environments go until an operator ends them, or moves one of those environments off the pinned server. What they put on a server stays |

## Consequences

- Emptying the only server an environment is allowed on takes an admin of
  its organization, who has to name another first. An operator who isn't
  one has to ask.
- A project's environments of one kind no longer always go together in a
  drain: each follows its own servers and their room.
- A script that pinned projects names a server for the environment, or
  passes `--server` when creating it.
