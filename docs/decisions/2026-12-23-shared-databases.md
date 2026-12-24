# A database several projects can use

Status: accepted

## Context

Every project that needs Postgres runs its own, about 100 MB of memory
each before it holds anything. Small projects could share one server,
and some want to share the data too. Dock had no place for a database
that belongs to no single project.

## Decision

| Topic | Decision |
|---|---|
| Default | A database stays inside its project. Sharing is an option |
| What it is | An ordinary database service in a project of its own, of kind `database`, that holds nothing else. Deploys, logs, metrics, volumes and backups work on it as they are |
| Names | The project, its environment's service and the name projects reach it by are the same. A second environment is made by creating it again with `-e staging`, with data of its own |
| Where it is listed | Under Databases. Project lists leave it out |
| What is refused in it | Other services, clones, app templates, `dock apply`, sleep |
| Types | Postgres and pgvector |
| Who creates one | Admins, and roles with the new permission `databases.manage` |
| Backups | One snapshot with the server's roles and one dump per database, so one can be read back without the others. A dump is loaded by a temporary login that is no superuser, in the owner's role: what a project wrote into its database can't run as the server's superuser |
| Restore to a time | Refused: it would take every project back at once |

## Alternatives

- **A new kind of object beside projects.** Every feature a service has
  would have to learn it.
- **One dump of the whole server** (`pg_dumpall`). Restoring one
  project's data would need the whole file, and it loads as superuser.

## Consequences

- A project and a shared database can't have the same name.
- Until projects can be moved with it, a shared database stays on its
  server.
