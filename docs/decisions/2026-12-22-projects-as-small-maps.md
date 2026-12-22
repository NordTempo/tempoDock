# Projects as small maps

Status: accepted (Saile's pick, the Connections mock); supersedes in part [0099](0099-one-obvious-place-for-each-feature.md) (the home as a pipeline per project)

## Context

The home listed each project's services with releases, images, traffic,
alerts and buttons, in boxes. It answered many questions at once and was
hard to scan for the first one: is everything all right?

## Decision

| Topic | Decision |
|---|---|
| A project | Its name and a small map of its production services, else its last environment's. No box |
| Beside the name | One thing: its alert (or how many), else a deploy in flight, else changes to apply |
| Order | Worst first, then the most recently deployed |
| Past seven services, or too wide | Three services, those with trouble first, and how many more |

## Consequences

- Gone from the home: release numbers, images, request counts, the
  pipeline between environments and the fold of quiet projects. Compare
  shows how environments differ; traffic is on the service and in
  Analytics (`GET /api/v1/traffic` stays in the API).
- Alerts are acted on in the Inbox, one click from the project.
