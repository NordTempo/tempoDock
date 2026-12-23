# The project page lists its environments

Status: accepted (Saile's pick, mock A "open and close"); supersedes in part [2026-12-22-the-project-page-is-a-map](2026-12-22-the-project-page-is-a-map.md) (the page, its states, its phone list) and [2026-12-22-a-path-bar-inside-projects](2026-12-22-a-path-bar-inside-projects.md) (a project's environment switch and its `···`)

## Context

A project's page showed one environment at a time. To know how a project
was doing you picked an environment, then a service, and with ten pull
requests there were ten more environments to pick through.

## Decision

| Topic | Decision |
|---|---|
| The page | Every environment on a line of its own that opens to its services. Production first, then the others, then Pull requests |
| What starts open | Production. With up to three services, every environment but the pull requests'. An environment in the address |
| A closed line | Its mark, its name, a pull request's title, its services when there are at most three, else up to two in trouble and how many there are, and when it last deployed |
| A service's row | Its mark, icon and name, the names of what it uses, its address, last backup or release, and when it deployed. With up to three services, also its last 24 hours of requests, if it had any |
| Needing you | A yellow ▲ and no words. Pointing at it or focusing it says why; pressing it opens what helps. The count at the top shows only those |
| Pull requests | Those that need you, then the newest; eight, then "2 more" |
| A filter | Once services times environments pass twelve |
| An environment's own things | Inside it: lock, move, sleep, a pull request's data, changes to apply, and a `···` with New service, Lock, Activity and Settings |
| The map | Gone from this page |

## Consequences

- `/org/project/environment` opens that environment in the list. Activity
  still shows one environment and keeps the switch.
- What an environment's services use is asked for when it opens. Someone
  who can't list variables sees the services without it.
- Pointing at a service names the variables that make it use another, and
  who deployed it. What only shared variables point at isn't on the page.
- A deploy in flight is on its service's row (W still opens it), not on a
  line above the services.
- Activity no longer shows an environment's lock or its move; its line on
  Services does.
