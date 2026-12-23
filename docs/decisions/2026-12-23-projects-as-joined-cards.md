# Projects as joined cards

Status: accepted (Saile's pick, the joined Connections mock); supersedes in part [0099](0099-one-obvious-place-for-each-feature.md) (the home as a pipeline per project)

## Context

The home listed each project's services with releases, images, traffic,
alerts and buttons, in boxes. It answered many questions at once and was
hard to scan for the first one: is everything all right?

## Decision

| Topic | Decision |
|---|---|
| A project | A card: a mark, its name, a small map of its services, its address and its last deploy. Cards share hairlines, with no gap or fill |
| The mark | A dot, or ▲ when an alert is open or a service is failing in any environment. No warning text on the card: pointing at ▲ or focusing it shows the reasons, and it links to the Inbox, or to the failing service before its alert opens |
| The map | The environment the project's page opens on. A line only where a variable links two services. A service in trouble there is amber. Each service links to its page; the rest of the card links to the project |
| Past three services | Three of them, those in trouble first, then the site, and "12 more", with a line from each that is linked to a hidden one |
| The address | The shortest hostname, as the likeliest front door |
| Order | Those that need you first, then by name, so places are stable |
| Lines | The same as a row per project, a switch the browser remembers |
| Past 12 projects | A filter and a sort (need, name, last deploy, traffic) |

## Consequences

- Gone from the home: release numbers, images, request counts, staged
  changes, the pipeline between environments and the fold of quiet
  projects. Compare shows how environments differ; staged changes are on
  the project's page.
- The page reads each project's links as it opens, one small request per
  project with two services or more.
- Someone who can't list variables sees the services without lines.
