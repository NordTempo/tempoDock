# An old address is said, and a redeploy settles it

Status: accepted (decided by the owner, 2026-12-25)

## Context

`DOCK_PUBLIC_DOMAIN` is resolved when a release is created. After a domain
is swapped, a service whose variables use it kept running with the old
address and nothing said so: no staged change, and a restart copies the old
value. Sign-in then failed for reasons that pointed elsewhere.

## Decision

| Topic | Decision |
|---|---|
| Who is told | Services whose variables get a service's `DOCK_PUBLIC_DOMAIN`, directly or through shared variables and other services. An app that reads it in code gets no notice: Dock can't know |
| Where | On the domain, on each service's Overview, in `dock status`, and after `dock domain add` and `remove` |
| What is compared | The hostname in the address's place in the variable's own text. A value that text can't have given isn't called an old address. Only hostnames Dock gave out are named, never a value |
| The fix | Redeploy: the running image with current variables, settings and domains, no build. Restart still copies the running release, and staged changes stay staged |
| Dock doing it itself | No. A domain change shouldn't restart apps, least of all ones with a volume |
| Which domain is the address | The service's first own domain that has worked, else the first added; a wildcard only when there is no other. A failed check later doesn't change it. It used to be the first added, so a generated domain stayed the address until it was removed |
| A domain's checklist | TXT record, DNS, certificate and the apps that use it, a line each, open until all are done |

## Consequences

- After the update, a service that has a generated domain and a later one of
  its own, and uses the address, is told to redeploy. Its next deploy uses
  its own domain.
- The project overview opens the environment's variables, and the active
  releases of services that use an address.
