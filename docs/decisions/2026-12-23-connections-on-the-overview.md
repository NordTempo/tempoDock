# Connections on a service's Overview

Status: accepted (Saile's pick, mock J "main, with the map in it"); supersedes in part [0099](0099-one-obvious-place-for-each-feature.md) (the Overview's facts)

## Context

A service's Overview said how it was doing and listed facts about it. It
never said what the service is connected to: which others stop working
when it does, and what it needs itself.

## Decision

| Topic | Decision |
|---|---|
| Where | Beside the facts, in the same place in the page. Status, signals and releases stay as they were |
| The drawing | The service in the middle: its domains and the services that use it on the left, the ones it uses on the right. Each is a link, amber with a ▲ when it needs a look |
| Variables | Pointing at a service names the ones that connect it, as on the project's page. Names only, never values |
| Many | Eight rows a side. Then the last one is a count, and domains make way for services |
| A phone | Two lists, reached from and uses, with the variables in view |
| Shared variables | A sentence under the drawing: no line can start from them |
| Said once | The status no longer repeats the address and the facts no longer list domains |

A page with the drawing as its headline and the signals as one line of
figures was built first. The signals over time are what the page is
opened for, so they stay on top.

## Consequences

- An address outside Dock isn't drawn: its host is a variable's value,
  which the links never tell.
- Someone who can't list variables sees the service's domains alone.
- A service with no connections has its facts in two columns, as before.
