# Apply says how far it reaches

Status: accepted

## Context

A service's header has Apply, but Apply takes the whole environment's
staged changes. Pressing it on one service could release others with no
word about it unless one of them had downtime. A deploy, on the other
hand, takes only its own service's staged variables, settings and
volumes, and the Deploy window didn't mention them.

## Decision

- The header counts this service's changes and those elsewhere apart
  ("2 to apply, 1 elsewhere").
- Apply, from the button or Ctrl Enter, runs at once only when every
  waiting change is this service's own, no other service is released
  (one that refers to its variables, say), and nothing stops or is
  archived. Otherwise it opens the review, which groups the changes by
  service with this one first and names every release applying makes.
- The API's `redeploys` names exactly the services applying releases:
  not those where only domains or the next build change.
- The Deploy window lists the staged changes that deploy takes live, and
  says so when it drops a staged image.

Not chosen: an Apply for one service only. A shared variable or a
reference to another service's variable has no single owner, and half an
environment applied is harder to reason about than a list read first.

## Consequences

- One more click where a change elsewhere waits.
- What Apply and a deploy do hasn't changed. `dock changes` names fewer
  services where a change needs no release.
