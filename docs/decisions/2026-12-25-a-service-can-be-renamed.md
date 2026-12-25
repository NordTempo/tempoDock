# A service can be renamed

Status: accepted (Saile, 2026-12-25)

## Context

A service's name couldn't change. It is more than a label: other services
reach it by that name on the environment's network, variables refer to it
(`${{db.DATABASE_URL}}`), and a release keeps the addresses it was resolved
with. A move to another project needs the same thing, as the name may be
taken there.

## Decision

| Topic | Decision |
|---|---|
| Order | The service first gets a release that answers to both names. Once that runs, its name, the references to it and its open alerts change in one transaction, and the services whose variables changed deploy |
| When it fails | Before the transaction nothing is renamed. A service that doesn't start with the new address after it keeps running with the old one, which still answers |
| The old name | Answers while a running service, a command or a job uses it as an address, and isn't given to another service until then. The new one is reserved from the first deploy on |
| Addresses typed by hand | In variables and commands: listed, not changed |
| Rolling back past a rename | The old image, with today's name, variables and settings. The same for a service whose old release names an address that is gone. References it brings back name what the service is called now |
| Deploys meanwhile | A rename waits for them, or is refused when one runs already: a deploy that fails puts back the references it had |
| Backups, restores and imports meanwhile | The rename is refused while one has the service, since it reaches the database by name. One asked for before the rename doesn't start after it |
| Directories linked to it | `dock link` stores the ID, so they follow it |
| History | `service_places` has every name a service had, and when. Its activity follows it, and a later service with the old name doesn't get it |
| Old page addresses | Lead to the new one until another service has the name |
| Who | An admin, as for renaming an environment |

## Consequences

- A database stops for as long as a deploy of it takes, once.
- Other environments, Compose files and project files are matched by name
  and don't follow. Dock says so before the rename.
