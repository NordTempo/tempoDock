# Paths on a domain

Status: accepted (Saile's pick, mock A with the receiving service's list from C)

## Context

A hostname went to one service. An app whose API or docs is a service of
its own needed a hostname for each, with CORS and cookies to match, or a
proxy service of its own in front.

## Decision

| Topic | Decision |
|---|---|
| Who owns what | A domain keeps belonging to one service, which gets everything no path takes. A path is a row of its own (`domain_paths`) and belongs to the service that gets it, so it is added, listed and removed there |
| Matching | A path takes everything under it, on segment borders: `/api` has `/api/users`, never `/apix`. The longest wins. There is no exact-only match, no wildcard and no case |
| The prefix | Kept. Removing it is a choice per path (`strip_prefix`), and `X-Forwarded-Prefix` then names it |
| Not running | `503`, saying which service. A path never falls through to the domain's service, which would answer an API call with a page |
| Protection | The receiving service's own; the domain's when that one is open. So a path never opens part of a protected domain unnoticed |
| Sign-ins | One cookie per protection on a hostname, and the callback is under the path (`/api/.dock/access`). Dock's cookies are taken out before a request reaches an app, since two services now share a hostname |
| Numbers | Requests and errors count for the service that answers; visitors in Analytics stay with the domain, whose site it is |
| Taken paths | Refused, naming the service. `move` takes it from there, as one step |
| Where | Within one environment, or to another project of the organization on the same server, by someone who can deploy in both. Two servers can't share a hostname without a proxy between them, so such an environment stays until the path is removed. Two environments of one project don't share a domain: staging has no business under production's |
| Who sees what | The other project's names are left out for those who can't see it, and always from events, which go to everyone in the domain's project. Either side removes the path |

## Consequences

- An environment moves with its paths, those of generated domains too. The
  server it left forwards every service that gets a path of a domain it
  forwards, also one that got its path later. A move to a server whose
  dock predates paths is refused before it starts.
- Archiving a domain's service takes the domain's paths down, though the
  services behind them run: the hostname is that service's.
- A node older than protocol 47 is never sent a path route, and adding a
  path there says to update the server.
- `/_dock` and any `.dock` segment can't be paths.
- Load balancing, header and body rules, IP lists and rate limits are not
  part of this.
