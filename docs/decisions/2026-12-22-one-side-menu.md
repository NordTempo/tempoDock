# One side menu

Status: accepted (Saile's pick, the Connections mock); supersedes in part [0099](0099-one-obvious-place-for-each-feature.md) (the top bar and the project tree) and [2026-12-22-the-project-follows-you](2026-12-22-the-project-follows-you.md) (where the project's name shows)

## Context

A page inside a project had three layers of navigation around it: the top
bar, the project tree and the page's tabs. The tree repeated the services
the page already showed, with their state, next to them.

## Decision

| Topic | Decision |
|---|---|
| Wide screens | One menu on the left: the organization's views, and Search, Inbox, Settings and the account at its foot. No top bar |
| The project tree and its rail | Gone. Projects shows every project, a project its services, Search any of them |
| The project you are in | Its name under Projects in the menu, with ✕ to widen, instead of in the top bar |
| Below 1024px | The top bar stays, with the views in a menu |
| Page headers | No line under them; a tab row keeps its own |

## Consequences

- Going from one service to another is through the project's map or
  Search, not a tree in view. A service page's own switcher comes with
  its redesign.
- The key `[` does nothing now.
