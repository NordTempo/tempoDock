# A service's Settings is a line per section

Status: accepted (Saile picked mock D of five on 2026-12-25). Amends [0099](0099-one-obvious-place-for-each-feature.md) (its 2026-11-25 amendment: one long column of open sections)

## Context

A service's Settings page showed every section open, about forty rows
over several screens, next to a menu repeating their names. Reading what
a service is set to meant scrolling past every default, a long webhook
address and buttons for things set up once. It also said "every push
deploys", which is not true for a service that follows a tag, and never
said whether a push had arrived.

## Decision

| Topic | Decision |
|---|---|
| Layout | One line per section: its name and what it is set to. All of it fits on one screen |
| Opening | A line opens in place, and several can be open. Links (`settings#domains`, `?edit=port`) and search open theirs |
| Section menu | Gone: the lines are the menu |
| A waiting change | Marks its section's line, so a closed one doesn't hide it |
| A problem | Said in the line ("no good backup yet") |
| Source | One "Deploys from" row. It opens to the repository, branch or tag, path, last push, webhook and token, one line each |
| Pushes | When the last one to the branch arrived, or "no push yet", instead of a promise |
| Settings themselves | The same ones, saved and applied as before |

## Consequences

- Changing a setting takes one more click than on the open page, unless
  a link or search leads to it.
- The browser's find on page reaches a section's rows only once it is
  open. Dock's search finds the sections by what they hold.
- A project's and an organization's settings keep their layout.
