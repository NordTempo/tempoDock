# The project follows you

Status: accepted (Saile's pick, mock B of five); amends [0062](0062-org-alerts-and-operators.md) (Activity's place) and [2026-12-18-errors-page-shows-what-changed](2026-12-18-errors-page-shows-what-changed.md) (what counts as seen)

## Context

The top bar's views belong to the organization, so every step from a
project to its errors, images or activity dropped the project: you picked
it again on Errors and Activity, and Images and Analytics could not be
narrowed at all. Activity, which people open while something is wrong,
was a section of Organization settings. "Status" read as the state of
the system and opened public status pages.

What others have written about this:

- [WCAG 2.2](https://www.w3.org/TR/WCAG22/) 3.3.7: don't ask again for
  what was already given; 3.2.3: navigation keeps its order; 2.4.6:
  labels say what they lead to.
- [NN/g, Progressive Disclosure](https://www.nngroup.com/articles/progressive-disclosure/):
  what is used often is not hidden behind what is used rarely.
- Vercel made projects a filter over its dashboard's views the same way
  in February 2026.

## Decision

| Topic | Decision |
|---|---|
| Scope | On a project's pages, and on views narrowed to a project, the top bar holds the project's name. The name opens the project, ✕ widens to every project |
| Where it holds | Errors, Analytics, Images and Activity, and the pages under them. Status pages, Inbox and Settings are the organization's and never show it |
| Where it lives | The address (`?project=` on those views). Nothing is remembered behind it, so a link opens what its sender saw |
| Projects | Always opens every project |
| Below 1024px | The bar has no room for it; each view has a project select instead |
| Names | "Status" is "Status pages". Activity is a view of its own at `/$org/activity`; its old addresses redirect |
| Seen errors | Errors opened for one project says how many changed elsewhere. Your seen time moves when no change is left out: with every project shown, or when all that changed is in the one you opened |

## Consequences

- A project can't be named `activity`.
- The releases next to an error list are those of the project, the
  environment and the service it is narrowed to.
- The Errors count in the top bar stays the organization's, so a project
  in the bar can't hide that something broke in another.
