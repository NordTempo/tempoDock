# A service has its own menu

Status: accepted (Saile's pick, the Connections mock); supersedes in part [2026-12-22-one-monitor-tab](2026-12-22-one-monitor-tab.md) (where Monitor's views are listed) and [2026-12-22-one-side-menu](2026-12-22-one-side-menu.md) (the menu on a service's pages)

## Context

On a service, the side menu held the organization's views while the
service's own pages were a row of tabs, and the ones used most (Logs,
Errors) a second row under one of them. Going to another service took a
trip through the project's map or Search.

## Decision

| Topic | Decision |
|---|---|
| The side menu on a service | Its own: ← Projects, the project and the service, the environments, then its pages. Search, Inbox and the account stay at the foot |
| Another service | The service's name opens a list of the environment's services; picking one keeps the page and the time range |
| Monitor's views | Rows of the menu: Logs, Requests, Traces, Errors, Resources. The charts, the range and the addresses are the same |
| Domains | A row of its own that opens Settings at Domains, where they still live |
| Below 1024px | The tabs stay under the header, Monitor's views under its charts |

## Consequences

- The organization's views are one step away from a service, through
  ← Projects or Search.
- The Errors row counts the service's open errors, which asks for them on
  every page of a service with a domain.
