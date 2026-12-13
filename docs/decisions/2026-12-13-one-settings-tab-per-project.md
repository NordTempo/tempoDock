# One Settings tab per project

Status: accepted (Saile's pick B of three mocks, 2026-12-13).
Amends [0099](0099-one-obvious-place-for-each-feature.md).

## Context

ADR 0099 split a project's settings in two: a Settings tab showing the
environment picked in the header's switch, and a Project settings button
for what applies to every environment. With the organization's Settings
in the top bar and a service's Settings tab, that made four things
called Settings, two of them in one header, and the tab's content
changed with a pill above it that didn't say so. Saile found the three
levels (project, environment, service) hard to tell apart.

## Decision

| Topic | Decision |
|---|---|
| One tab | A project has one Settings tab. Beside it a column lists the project itself, then its environments, then its previews (`SettingsRail`), the same shape as the organization's settings column. The column, not the header's switch, picks whose settings show |
| Address | `/<org>/<project>/settings` is the project's own settings (name, new environments, config file, archive); `?env=<name>` is that environment's (shared variables, server, compose, log drains, delete). The tab opens on the environment picked in the header; the project row is one click up |
| The switch | On an environment's settings it marks that environment and switching moves the column; on the project's own none is marked |
| Old links | `/project-settings` redirects to the project's own settings, keeping its #hash. A section's #hash on the wrong side (`#archive` with an environment, `#log-drains` without) lands on the side that holds it, an environment section on the default environment |
| Sections | Both sides are titled with whose settings they are (`shop` every environment, `production` every service in production) and grouped in sections like a service's (General, Archive; Shared variables, Where it runs, Delete) |
| A service | Its Settings opens with `shop › production › web`, the first two linking to their settings, and its Server row's "set by production" links to that environment's Server |

## Consequences

- The project header has no Project settings button; archiving stays in
  its "···" too.
- Replaces 0099's split of a project's settings into two pages; the
  rest of 0099 stands.
