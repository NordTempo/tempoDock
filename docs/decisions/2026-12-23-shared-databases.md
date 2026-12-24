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
| Types | Postgres, pgvector, MySQL and MariaDB. Restoring one project's data and moving in and out are for Postgres only: MySQL can't rename a database, which trading places at once takes |
| Who creates one | Admins, and roles with the new permission `databases.manage` |
| Connecting | A project's environment gets a login of its own (10 connections by default), to a new database or, when asked, to one another project has there |
| The same tables | One project owns them and alone changes their structure. The others read, or change rows too. A database nobody owns goes to whoever connects to it next. Connecting to one that has an owner takes the right to change variables in the owner's environment |
| In the project | A connection is a scope of variables, as a service is: `${{main.DATABASE_URL}}`. No password is in a variable |
| Isolation | Only a database's own logins may connect to it, whatever its owner granted. Dock's own sessions ignore the settings a project gave its database. Tables belong to a role nobody logs in as, so they outlive a login. A login that something still names when it goes stays behind, able to do nothing, until nothing names it; on MySQL and MariaDB, which can't always say so, until its database is deleted. Who only reads makes nothing, large objects included; on MySQL and MariaDB it can still lock the rows it reads. Whoever an owner lets create things in its data is trusted with all of it: what they made becomes the owner's when their login goes, and in a restore |
| Network | The database's container joins each connected environment's network under the connection's name. Projects still don't reach each other |
| Keeping it true | The store says who is connected; Dock makes the server match after each change, when the database deploys and at start, and tries again what fails |
| Removing access | The login ends and its sessions are cut; the data stays until someone deletes it |
| A new password | A second login beside the old one. The project's services deploy with it, and the old one ends once nothing has it: no release that serves, starts or drains, no command, no job. Until then the two share the connection's limit and what the server has left. Dock keeps the replaced logins, so a release rolled back to gets the present one for exactly those |
| Copies of an environment | A clone or a preview gets a new, empty database and a login of its own, never its source's. A preview's goes when it closes; a fork's gets none |
| Same server, same kind | Networks end at a server, and production data stays with production |
| Backups | One snapshot with the server's roles and one dump per database, so one can be read back without the others. A dump is loaded by a temporary login that is no superuser, in the owner's role: what a project wrote into its database can't run as the server's superuser. The superuser makes the dump's grants after that, which run no code. A database that can't be loaded is named and keeps no other back. On MySQL and MariaDB each dump is loaded by a login with rights to that one database. Its views, triggers, routines and events work as that login afterwards, so it stays, locked |
| Restoring one project's data | In place, from the shared snapshot: into a new database first, then both databases change names in one transaction. The new one belongs to the same roles from the start, so the policies and grants in the backup hold; a load that can't make one of them fails. What was there gets roles of its own and stays as data no project uses. The server says what a restore replaced and what one that was cut short left, and Dock follows it. A failure changes nothing |
| Project files | They name a connection, the shared database and whose data it is, never a login. Applying makes what is missing at once and changes limits. It never disconnects, and never changes whose data a connection opens: both could take data away from a project without anyone deciding it |
| Moving in and out | The project's own Postgres is locked for writing, dumped straight into the other server as the project's login, and made read only. Numbers its sequences gave out meanwhile and the database's settings follow; anything else made or changed in the database meanwhile, other than grants, fails the move. Then every reference changes and its services deploy, and Dock waits for them. When none went live on the new place, the old one is writable again and the references go back. Once one did, even if a later deploy put it back, the move stands, as only the new place has what was written since: the others stay on the old one, read only, until their next deploy, as every variable names the new place from then on. The source is kept. Grants stay behind, as they name its server's logins. A move is written down before anything changes, so Dock settles by the same rule what it was doing when it stopped |
| Moving to another server | A database and the projects connected to it, and what those share others with, go as one move: every step is done for all before the next, projects stop before the database and start after it, and one transaction switches them. Each environment keeps a move of its own, so what a restart finds is settled one by one, and before the switch that always means back. Someone has to ask for it (`--together`), as it holds requests of projects they didn't name. Nobody connects or disconnects meanwhile. When one fails, all run on the old server again, the database first, before anything is cleaned up on the other. They go only to a server the organization runs every one of them on. A drain takes them together too, to one such server, and fails or skips them together |
| Restore to a time | Refused: it would take every project back at once |

## Alternatives

- **A new kind of object beside projects.** Every feature a service has
  would have to learn it.
- **One dump of the whole server** (`pg_dumpall`). Restoring one
  project's data would need the whole file, and it loads as superuser.

- **One network all connected projects join.** They would reach each
  other through it.
- **The database's own superuser in each project.** One project could then
  read and drop every other's data.

## Consequences

- A project and a shared database can't have the same name.
- Projects see the names of the server's other databases and logins:
  Postgres shows them to everyone.
- A shared database and the projects connected to it are on one server, so
  a server has to have room for all of them.
