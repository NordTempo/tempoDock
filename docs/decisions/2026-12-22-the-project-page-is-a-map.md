# The project page is a map

Status: accepted (Saile's pick, the Connections mock); supersedes in part [2026-12-17-no-project-menu](2026-12-17-no-project-menu.md) and [2026-12-18-no-environment-menu](2026-12-18-no-environment-menu.md) (a project page has a `···` again)

## Context

A project's page was a table of services under four tabs. It said how
each service was doing and not how they fit together: finding out what
uses a database meant opening every service's variables.

## Decision

| Topic | Decision |
|---|---|
| The page | The map of the picked environment's services, a line from each to the ones it uses. No table |
| Where lines come from | Live variables: a reference, or an address that is another service's name or domain. A line is a fact; no line proves nothing |
| State | A healthy service is plain. One that needs a look is coloured and says why after its name |
| Icons | A site with a domain, something others call, a worker that only calls others, a database, else a box |
| Phones, and past 250 services and lines | A list: each service, what it uses, its state |
| Activity, Compare, Settings, Lock | In the header's `···`. The keys C and S stay |
| New | A menu: a service (N) or an environment |

## Consequences

- A service's release and address are one click away, on its own page.
- Someone who can't list variables sees the services without lines.
