# Services move between projects

Status: accepted (Saile, 2026-12-25)

## Context

A service that ended up in the wrong project could only be made again in the
right one: a new database, a dump and a restore, new domains, no history. An
app and its database belong together, so moving one at a time leaves both
broken in between.

## Decision

| Topic | Decision |
|---|---|
| What moves | Any set of an environment's services, together, to another project's environment on the same server, of the same kind and in the same organization. Each may get another name there |
| How | It is a move of the environment they leave ([0053](0053-moving-environments.md)) with a second environment on the row, so whatever waits for a move waits for this one in both, and it stops a service the same way |
| Data | Stays in its volume, on its server. A volume belongs to the service, whichever project that is in, so nothing is copied |
| The stop | A service with a volume stops, and so do those that use it: their requests are held. The others start beside their old container and don't stop |
| All or nothing | Until one transaction hands them all over, they belong where they were. A failure, or a restart of Dock, before it removes what started and starts what stopped. After it, the move only goes forward |
| Variables | Keep their values. The old project's shared variables become the service's own. A reference to a service that moves along has its new name |
| Uses between one that moves and one that stays | Refused with their names, unless the caller lists them as uses that may break (`break`). The reference then becomes the value it had |
| Old names | Not taken along. In the other project a service doesn't answer to what it was called where it came from. Names it had in that project itself, from a rename there or from before it left and came back, still answer while used, as [after a rename](2026-12-25-a-service-can-be-renamed.md) |
| An address typed by hand | One that the move would change stops it, with the variable named, until it is a reference. Dock never rewrites what someone typed |
| Shared databases | The environment they go to has to be connected to the same data already |
| Names | Someone who sees one of the two projects isn't told what the other is called |
| Stays behind | The old project's shared variables, log drains, tokens limited to it and its people's access. Activity from before the move stays in its activity, and is on the service's own page too |
| Rolling back past a move | The old image, with today's name, variables and settings, as [past a rename](2026-12-25-a-service-can-be-renamed.md) |
| Who | An admin where they are, who may deploy where they go. Who may read secret values where they go has to be allowed to where they are: the values go along. A locked environment takes an approval; two locked ones take someone who may approve |
| Nodes | Protocol 51: an older node refuses a service its volume in another project, so the move asks for the update first |

## Consequences

- While services move, neither environment can move to another server, and a
  push to one of them deploys once the move ends.
- An app that ignores SIGTERM is killed after its stop timeout, and the wait
  is that much longer.
- Another server, organization or kind of environment is refused. Moving the
  environment to that server first works today.
- An image promoted from an environment that stays belongs to the old project:
  once it is gone from the server, that release has to be built again.
- Its old releases and logs go along like its data. Who may read secret values
  where it goes also reads what it printed before.
- Open previews that build what moves close. The next push opens them there.
