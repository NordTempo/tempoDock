# A path bar inside projects

Status: accepted (Saile's pick, mock B); supersedes in part [2026-12-22-one-side-menu](2026-12-22-one-side-menu.md) (the project's name in the menu), [2026-12-22-the-project-follows-you](2026-12-22-the-project-follows-you.md) (views open narrowed to the project), [2026-12-22-the-project-page-is-a-map](2026-12-22-the-project-page-is-a-map.md) (the header's `···`) and [2026-12-22-one-monitor-tab](2026-12-22-one-monitor-tab.md) (the tabs)

## Context

The menu on the left is the organization's, but it changed with the
project you were in. A service's page had a title, an environment switch,
a tab row and Monitor's own row of views above its content.

## Decision

| Topic | Decision |
|---|---|
| The left menu | The organization's, the same on every page. Errors, Analytics, Images and Activity open for every project; each has a project filter |
| Inside a project | One bar along the top: where you are, the pages there, the actions |
| Where you are | `project / service / environment`. Each part switches: other projects, the environment's other services, the service's other environments. A part with nothing to switch to is only its name |
| A service's pages | Overview, Logs, Requests, Errors, Data, Variables and Settings in the bar; Traces, Resources, Jobs, Shell, History and Domains under More. Monitor's views are pages of their own and keep its charts |
| A project's pages | Services, Activity, Compare and Settings. The `···` holds Lock |
| Changes to apply | On a line of their own under the actions, so nothing moves |
| Below 1320px | The pages get a row of their own |

## Consequences

- The repository and the template a service came from are facts on its
  Overview, not in its header.
- A service's state is a dot while it runs, and words when anything else.
