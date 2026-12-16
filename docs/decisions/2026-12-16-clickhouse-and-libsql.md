# ClickHouse and libSQL as database templates

Status: accepted (decided by the agent for the coordinator)

Extends [0019](0019-templates-and-backups.md) (templates and backups),
[0061](0061-one-restore-model.md) (one restore model),
[0096](0096-checked-backups.md) (checked backups) and
[0110](0110-mongodb.md) (MongoDB, the last template added).

## Context

The database templates are Postgres (and pgvector), MySQL, MariaDB,
Redis, Valkey and MongoDB. Two kinds of database people self-host were
missing: a column store for analytics and event data (ClickHouse, which
analytics apps such as Plausible need), and SQLite served over the
network (libSQL's server, `sqld`), which apps written against libSQL's
clients or SQLite want. On Dock they ran as plain image services: a
volume backed up file by file while the server wrote it (an inconsistent
copy), no restore that loads a backup, and a Compose import that said
"Dock has no template".

KeyDB was the third candidate. Its last release is v6.3.4 (October
2023) and its main branch has had no commits since March 2024, with 300
open issues: effectively unmaintained. A template is a promise to keep
an image pinned and patched, so KeyDB isn't one. Valkey, a template
already, covers the same need (a Redis-compatible server under a BSD
licence) and is maintained.

## Decision

### ClickHouse

| Topic | Decision |
|---|---|
| Template | `clickhouse`, on the vendor's `clickhouse/clickhouse-server:26.8-alpine` (the 26.8 LTS line), pinned by digest and following its tag like every template. Apache-2.0 |
| Credentials | `CLICKHOUSE_USER` (`default`), `CLICKHOUSE_PASSWORD` (generated), `CLICKHOUSE_DB` (`app`) and `CLICKHOUSE_DEFAULT_ACCESS_MANAGEMENT=1`, which the image's entrypoint turns into the user's password, the database and the right to create users and grants. Others reference **`CLICKHOUSE_URL`**, `http://default:...@db:8123/app`: HTTP is the protocol every ClickHouse client speaks (JS, Python, Go, Elixir), and they all read the user, password and database from that URL |
| Memory | 1 GB. Idle, a new server holds about 170 MB; ClickHouse sizes its caches and its memory limit from the container's limit |
| Configuration | The start command writes `config.d/dock.xml` before the entrypoint runs: logs on the console only, and none of the system log tables that grow on a quiet server (metric, asynchronous metric, trace, text, part, processors profile, error and the like), measured at 1.6 MB a minute for `metric_log` alone. `query_log` stays, with a 7-day TTL. It also allows BACKUP into `/var/lib/clickhouse/dock-backups/` |
| Health | A TCP connect to 8123. The entrypoint creates the database on a server bound to its loopback, so the port opens only once the real server runs |
| Backups | ClickHouse's own `BACKUP ALL EXCEPT DATABASES system, information_schema, INFORMATION_SCHEMA TO File('dock/')`, run with `clickhouse-client` from the template's own image over the native port. The server writes the backup into its volume, which the job mounts at the same path; restic stores the folder file by file and the job removes it, also when it fails. Table parts are immutable, so parts that didn't change since the last backup cost nothing in restic. Each table is read at one moment, not all tables at the same moment. While it runs, the volume needs room for a copy of the data: BACKUP to a file copies, it doesn't link |
| Why not a dump | A per-table `SELECT ... FORMAT Native` dump would have to recreate tables, materialized views, dictionaries and their order itself; BACKUP and RESTORE do that, compressed, and are what ClickHouse supports |
| Restores | Into a new service (0061): the job restores the snapshot's files into the new, running server's volume, gives them to the `clickhouse` user, and the server RESTOREs them, then the job removes them. The new server's empty `app` and `default` databases don't stand in the way. Users and grants live in the users configuration (and in SQL-created entities, which `BACKUP ALL` of the databases doesn't hold), so they are the new server's own, as with MySQL and MongoDB. Recovering a lost server (0098) loads the same way |
| Drills | Restore the newest snapshot and check the copy runs ("restored and running"): there is no Data panel for ClickHouse yet, which is how a drill counts tables |
| Previews | `snapshot` works (any volume). `copy` and `masked` don't: a copy would need the base's server to write a BACKUP and the preview's to read it, through two volumes. The error says so and points at `snapshot` |
| Compose import | `clickhouse/clickhouse-server` and the Docker library's `clickhouse` become the template. `CLICKHOUSE_PASSWORD` is generated (copies elsewhere become references), `CLICKHOUSE_SKIP_USER_SETUP` is dropped (the template always sets a password), a user or database other than the template's is kept. `http://` and `clickhouse://` URLs pointing at it keep their path and take the template's user and password, so Plausible's `CLICKHOUSE_DATABASE_URL` keeps working. Other repositories (`bitnami/clickhouse`, the old `yandex/clickhouse-server`) stay image services with a warning |
| Store | Migration 0162 widens the CHECKs on `services.template` and `backups.kind`, and on `services.database` and `data_access.engine` for the Data panel engines that follow, for both ClickHouse and libSQL: one migration for the feature |

### libSQL

| Topic | Decision |
|---|---|
| Template | `libsql`, on `ghcr.io/tursodatabase/libsql-server:v0.24.33`, pinned by digest. The server has had no release since then (the libSQL repository is active, its server less so); the tag is fixed, so the daily check has nothing newer to offer until a new release. MIT |
| Server | `sqld --db-path iku.db --http-listen-addr 0.0.0.0:8080`, standalone: no gRPC port for replicas, which the template doesn't run |
| Credentials | JWT, the only login libSQL's clients send (`authToken` as a bearer token; the server's basic auth is a legacy form they don't speak). Dock derives an Ed25519 key from the generated password, gives the server its public half (`SQLD_AUTH_JWT_KEY`) and signs one token with full access, no expiry (`LIBSQL_AUTH_TOKEN`): a credential like the other templates' passwords. The private key isn't kept. Others reference **`LIBSQL_URL`** (`http://db:8080`) and **`LIBSQL_AUTH_TOKEN`**, the two values every libSQL client takes |
| Memory | 256 MB |
| Health | A TCP connect to 8080 |
| Backups | The server's own SQL dump (`GET /dump`), consistent: it reads in one transaction. The image has no curl or sqlite3 but has perl (Debian's essential `perl-base`), so a short perl script fetches it over HTTP/1.0 with the token and checks the answer is 200 and ends in `COMMIT;`, which a cut connection would lose. Copying the database file isn't safe while the server writes it, and the server refuses `VACUUM INTO` and `ATTACH` |
| Restores | Into a new, running server: the same perl script sends the dump through the HTTP API as `sequence` requests in one stream, so the dump's own `BEGIN ... COMMIT` holds the load in one transaction. It sends about 4 MB at a time, cut only between row inserts, which the dump writes one per line, before its indexes, triggers and views, which may span lines. A 24 MB dump loads in 2 s and reads back byte for byte |
| Drills | "restored and running" until the Data panel reads libSQL |
| Previews | `copy` dumps the base into the scratch volume and loads it into the preview's server; the server's size (its pages) is checked against `copy_max_mb` and free disk before the dump. `masked` is the same copy while nothing can be marked, as MongoDB's was, and starts empty with that reason once something is. `snapshot` works |
| Compose import | `ghcr.io/tursodatabase/libsql-server` becomes the template; a `SQLD_AUTH_JWT_KEY` it set is replaced, and services that held a token or URL for it get the template's references |

### The Data panel

Separate, after the templates. ClickHouse fits the panel's table model
read-only: databases and tables, pages of rows, a SQL console for reads,
and column-level SELECT grants for masked readers. Rows aren't edited:
ClickHouse changes rows with mutations that rewrite parts, not as
transactions. libSQL fits fully (SQLite tables, rows by rowid or primary
key) except masking: a token is all or read-only, never per column, so
the engine masks itself (`data.MasksItself`), as MongoDB's does.

### Dump import

`dock db import` (its own decision) streams a dump into a running
server. ClickHouse has no single-stream dump that carries a whole
server: its BACKUP output is a folder of parts, and a per-table dump is
a format choice the user makes. So ClickHouse refuses imports, the
console hides Import for it, and data goes in with clickhouse-client.
A libSQL SQL dump, or SQLite's own `.dump`, fits the import path
through the same loader as restores. To replace what the server holds,
the loader drops every table and view inside the dump's transaction
(or one it opens), so a failed import changes nothing, as for Postgres.
A SQLite database file is refused with the command that dumps it.

## Consequences

- Two more images to keep pinned (`scripts/templates pin-db` covers
  them). ClickHouse's image is large (about 1 GB unpacked), paid once per
  server that runs it.
- A ClickHouse backup needs free space for a copy of its data in the
  volume while it runs.
- libSQL's backups depend on perl in its image; the integration test
  fails if a new image drops it.
- KeyDB users move to Valkey.
