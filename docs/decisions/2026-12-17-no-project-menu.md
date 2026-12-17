# No project menu

Status: accepted (Saile's pick); supersedes in part [0099](0099-one-obvious-place-for-each-feature.md) (rule 1's `···` on the project row)

## Context

The project header's `···` often held one item, which rule 4 of 0099
forbids, and each of its items already had a better home.

## Decision

| Item | Where it lives |
|---|---|
| Archive | The Project settings tab's Archive section |
| Compare environments | The `C` key and the link on the project's grid on Projects |
| Analytics for the project | Dropped: the Analytics page lists each site |

The project row has its name and the environment switch, nothing else.
The environment's `···` stays.

## Consequences

- One `···` on a project page, so there is no question which one holds
  an environment's actions.
- Archiving a project takes one more click from its page.
