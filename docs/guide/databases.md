# Databases

Postgres, MySQL, MariaDB, Redis, Valkey, MongoDB, ClickHouse and libSQL come as templates: a regular service with a pinned
image, a volume, generated credentials and defaults tuned for a small
server. Every service with a volume is backed up daily with restic, and a
database restores into a new service by default, not over the live one;
once you've checked it, you switch the environment to it in one step.
Backups and restores have their own pages: [Database backups](backups.md)
and [Restore a database](restore.md).

## Add a database

```sh
dock service create db --template postgres     # or pgvector, mysql, mariadb, redis, valkey, mongodb, clickhouse, libsql
dock env set -s api DATABASE_URL='${{db.DATABASE_URL}}' --deploy
```

In the UI: **New service › Template**, under Databases. Apps that need a
database bring their own from a [template](templates.md).

**Databases** in the left menu lists every database of the organization
that you can see, one environment at a time: first the [shared
ones](#a-database-several-projects-can-use) with their projects, then
those in one project with the services that use them, each with its type,
memory, latest backup and server. A backup that failed or left a database
out is marked, on the environment's name too. Databases of pull
request previews are left out. `dock db list` prints the same
(`-e staging` for one environment).

| | Postgres 17 | Redis 8 |
|---|---|---|
| Others reference | `${{db.DATABASE_URL}}` | `${{cache.REDIS_URL}}` |
| Variables it gets | `POSTGRES_USER` (`postgres`), `POSTGRES_PASSWORD` (generated), `POSTGRES_DB` (`app`), `DATABASE_URL` | `REDIS_PASSWORD` (generated), `REDIS_URL` |
| Memory limit | 512 MB (`shared_buffers` 128 MB, 50 connections) | 256 MB (`maxmemory` 200 MB, `noeviction`, append-only file) |
| Volume | `data` at `/var/lib/postgresql/data` | `data` at `/data` |

The others follow the same pattern:

| Template | Image | Variables | Memory | Backups |
|---|---|---|---|---|
| `pgvector` | Postgres 17 with the vector extension | as Postgres | 512 MB | `pg_dump`, restored in the same image |
| `mysql` | MySQL 8.4 LTS | `MYSQL_ROOT_PASSWORD` (generated), `MYSQL_DATABASE` (`app`), `DATABASE_URL` (`mysql://root:...@db:3306/app`) | 768 MB | `mysqldump` of every database but the server's own |
| `mariadb` | MariaDB 11.8 LTS | `MARIADB_ROOT_PASSWORD`, `MARIADB_DATABASE`, `DATABASE_URL` | 512 MB | `mariadb-dump`, as MySQL |
| `valkey` | Valkey 9, the BSD fork of Redis | as Redis | 256 MB | as Redis |
| `mongodb` | MongoDB 8.0 (SSPL) | `MONGO_INITDB_ROOT_USERNAME` (`root`), `MONGO_INITDB_ROOT_PASSWORD` (generated), `MONGODB_URI` (`mongodb://root:...@db:27017/app?authSource=admin`) | 512 MB (WiredTiger cache 256 MB) | `mongodump` of every database; restores leave out `admin` and `config` |
| `clickhouse` | ClickHouse 26.8 LTS | `CLICKHOUSE_USER` (`default`), `CLICKHOUSE_PASSWORD` (generated), `CLICKHOUSE_DB` (`app`), `CLICKHOUSE_URL` (`http://default:...@db:8123/app`) | 1 GB | ClickHouse's own `BACKUP` of every database, its files stored as they are |
| `libsql` | libSQL server 0.24 (SQLite over HTTP) | `LIBSQL_URL` (`http://db:8080`), `LIBSQL_AUTH_TOKEN` (generated), `SQLD_AUTH_JWT_KEY` (the server's half of the key) | 256 MB | The server's SQL dump, read in one transaction |

- Creating a template service deploys it at once. Afterwards it is an
  ordinary service: change its memory or start command, roll it back, and
  so on.
- Its image follows the template's tag (`postgres:17-alpine`). Once a day
  Dock checks whether the tag has a newer image; when it has, the
  database's Overview offers **Update**, which deploys that image by
  digest (`dock deploy -s db --image postgres:17-alpine@sha256:...`).
  **Check now** on its image's page asks at once. Turn on automatic
  updates (Settings, Deploys, Image updates, or `dock image-updates auto
  -s db`) and Dock does it itself after the daily check: it snapshots the
  volume, deploys the newer image, and if the new release doesn't come
  up the old one starts again. A new database starts on the newest image
  Dock has seen. Moving to a newer major version (Postgres 18) comes with
  a Dock release.
- It publishes no port. Other services reach it by name on the
  environment's private network; the health check connects there too.
  A Postgres database counts as healthy once it accepts connections, not
  when its port opens: one that is still starting up, or recovering after
  a crash or a restore, waits until it is ready.
  From your laptop use the Data tab, `dock db`, or your own client through
  [`dock connect`](data.md#connecting-from-your-machine).
- Postgres templates get the [Data tab](data.md) set up automatically.
- Changing `POSTGRES_PASSWORD` later doesn't change the database's
  password (Postgres only reads it when the volume is first initialised).
  The same goes for `MONGO_INITDB_ROOT_PASSWORD`.
- MongoDB 5.0 and later need a CPU with AVX (any x86 server from the
  last ten years; some virtual machines hide it).
- A MongoDB restore, like a MySQL one, brings the databases' data and
  indexes, not the server's users: users the app created
  (`db.createUser`) live in `admin` and are created again by the app or
  by hand. A ClickHouse restore is the same: tables, views and their
  data, not users created with `CREATE USER`.
- ClickHouse answers apps over HTTP on port 8123, which every ClickHouse
  client speaks; `CLICKHOUSE_URL` holds the user, password and database.
  Its metric, trace and text log tables are turned off, and `query_log`
  keeps a week, so a quiet server doesn't fill its disk on its own. It
  has no Data tab.
- libSQL clients take two values: `url` from `LIBSQL_URL` and
  `authToken` from `LIBSQL_AUTH_TOKEN`. The token has full access and no
  expiry; a restored copy gets its own. It has no Data tab yet.

## A database several projects can use

One Postgres, MySQL or MariaDB for several small projects takes less memory
than one each. It is an option: a database inside its project stays the simplest.

```sh
dock db create main                  # for production
dock db create main -e staging       # its staging, with data of its own
dock db create vectors --type pgvector
dock db create shop-data --type mysql  # or mariadb
```

It is an ordinary database service in a small project of its own that
holds nothing else, listed under **Databases** and not under Projects:
`main` is the service `main` in the project `main`, so
`dock logs -p main -s main` and every other command work on it. It has
room for 100 connections.

In the UI: **Databases › Add database**. Then connect projects to it:

```sh
dock db connect main -p docs -s web                 # a database of its own
dock db connect main -p stats -s web --data docs \
  --variable DOCS_URL                               # docs' tables, read only
dock db connections main                            # who is connected
dock db disconnect main -p stats
dock db password main -p docs                       # a new password for docs
dock db delete-data main blog                       # data no project uses
```

In the UI: **Connect project** on the database's page, which lists its
projects, or **New › Database** in the project. **Database** is a new one
of the project's own or one that is there; **More settings** has the
rest.

- Each project gets its own login. By default it also gets a database of
  its own, which no other project's login opens. The names of the
  databases and logins are visible to all of them; the data isn't.
- `--data` uses the tables another project has there instead, read only,
  or with `--write` to change rows. Only the project that owns the tables
  creates, changes or drops them, and it sees what the others wrote.
  It can let another project create things there too, with a `GRANT CREATE`
  of its own. What that one made becomes the owner's when its login goes or
  the data is restored, functions included, so do that only for a project
  you trust with all of the data.
- On MySQL and MariaDB a project that only reads can still hold rows it
  reads (`SELECT ... FOR SHARE`), which makes a write to them wait.
- The service gets `DATABASE_URL='${{main.DATABASE_URL}}'` and deploys.
  Other services of the project may reference `${{main.DATABASE_URL}}`
  too; they share its login.
- A project has 10 connections at once unless `--limit` says otherwise.
  Dock never gives out more than the server takes.
- Projects reach it by its name from their own private networks, and
  still don't reach each other.
- Both must be on the same server, and they
  [move to another together](environments.md#move-an-environment-to-another-server).
  A production environment connects to a production
  database, others to one that isn't.
- Disconnecting ends the login at once and unsets the variables that used
  it. So does archiving or deleting the project. The data stays; the next
  project connected to it owns it.
- `dock db password` makes a new login beside the old one and deploys the
  services that use it. The old one ends by itself once nothing runs with
  it, a command or job included; `--end-old` ends it now. A stopped
  service keeps the old one alive until it starts. A rollback to a release
  from before gets the new one.
- On MySQL and MariaDB a view made before the new password is changed with
  `CREATE OR REPLACE VIEW`; `ALTER VIEW` is refused, for it still works as
  the old login.
- `dock db delete-data` deletes a database no project is connected to,
  with all in it. Backups keep it for as long as they are kept.
- A shared database can't be archived or deleted while a project uses it.
- A cloned environment, and a pull request's preview, gets a new, empty
  database of its own there, whatever its source uses. The connection
  keeps its name, so the variables work as they are; the database is
  named after the copy. A preview's is deleted when it closes, and can't
  be restored; a fork's preview gets none.
- A copy gets none when the shared database has none for its kind or on
  its server, when there is no room, or when whoever clones may not
  connect projects. Then the variables that use it aren't copied, and Dock
  says which and why.

A project's own Postgres moves into a shared one with its data, and back.
MySQL and MariaDB don't yet: load a dump with the `mysql` client from a
service of the project, at the address in its variable. `dock db import`
replaces all a server holds, so it refuses a shared database.

```sh
dock db connect main -p shop --from db       # db's data moves into main
dock db disconnect main -p shop --into db    # and back into db
```

In the UI, pick "New, with db's data" when connecting, or "Move to its own
database" in the project's ··· menu. Every service that uses
`${{db.DATABASE_URL}}` uses `${{main.DATABASE_URL}}` afterwards, and
deploys; one with the address written out has to use the reference first.
While the data is copied, reading goes on and writing waits. When the copy
fails, or no service starts with the new database, everything is back on the
one it came from, also when Dock itself stopped halfway.

- When some services start with the new database and others don't, the move
  stands: going back would lose what the first ones wrote since. The others
  can only read the old one until you put them right and deploy them again.
- After moving in, `db` keeps its data and refuses writes. Archive it once
  all works.
- Moving back replaces everything in `db`; a snapshot keeps what it held.
  What the shared database had stays there until you delete it.
- Settings of the database (`ALTER DATABASE ... SET`) move along. One that a
  project's login may not set on the shared server, such as
  `log_statement`, stops the move before anything is copied: reset it first.
  Grants don't move: they name logins of the server they were made on.
- A service that was rolled back to a release with the other database stops
  a move too: deploy it again first.
- Data other projects use too can't move out before they are disconnected.

A [project file](../project-file.md) names the shared databases an
environment uses, without their passwords, so applying it to a new project
connects that too:

```toml
[[environments]]
name = "production"
shared_databases = [{ name = "main" }, { name = "ledger", database = "main", data = "ledger", access = "read" }]
```

Its daily backup holds every database in the server, with who owns each,
and restores into a new service beside it, as [any
other](restore.md#restore); the projects stay connected to the one they
use. When one database can't be backed up or read back, Dock names it and
keeps the others. Restoring to a time is not available for it.

On a shared Postgres, one project's data comes back by itself, in place,
while the others go on (its ··· menu, or):

```sh
dock backup list -p main -s main
dock backup restore main -p main --snapshot 4cf53263 --database docs
```

Dock names the projects that use it first: with the same tables, all of
them get the restored data. It loads beside the present data and takes its
place at once when it is complete, which cuts those projects' connections
for a moment; when anything fails, nothing changes. What its owner lets the
others see and do comes back with it, as it was then. What it held before
stays as data no project uses, `docs_20261223_2115`: connect a project to it
with `--data`, or delete it. A backup from before that database was made
doesn't hold it, so it isn't offered.

## Snapshots

A snapshot is a quick copy of a service's volumes on its own server, for
the minutes before something risky: a migration, a bulk edit, a
`dock run`. It works for
any service with a volume.

```sh
dock volume snapshot -s db --note "before 2.0"   # take one now
dock volume snapshot list -s db                  # snapshots and restores
dock volume snapshot restore 12 -s db            # into a new service db-restored
dock volume snapshot restore 12 -s db --in-place # replace db's data
dock volume snapshot delete 12 -s db
```

The service's containers are paused (not stopped) while its volumes are
copied: requests wait for a few seconds instead of failing, and the copy
is what a power cut at that moment would leave, which databases recover
from. The **Backups** tab lists them with Take snapshot, Restore and
Delete.

| | Snapshot | Backup |
|---|---|---|
| Where | the service's server | a restic repository, ideally off-box |
| When | by hand, and before risky actions | daily |
| Kept | the newest 5 per service, at most 7 days | 7 daily, 4 weekly, 6 monthly |
| Restore | seconds: files copied back | a dump loaded into a new service |

A template database restores into a **new** service, with the
credentials of the snapshot's data, and the original keeps running; switch
to it as in [Restore](restore.md#restore). Any other service restores **in place**:
it stops, its current data is snapshotted first (the *safety snapshot*,
which undoes the restore), the snapshot is copied in, and it starts again.
Deploys wait meanwhile. (`--in-place` also works for a template database,
for scripts; the console doesn't offer it.)

These take one by themselves, and stop if it fails:

| Before | When | Skip it |
|---|---|---|
| A pre-deploy command | the service's `pre_deploy_snapshot` is on (off by default): every deployed stateful service in the environment, since a migration may touch any of them | `dock service update --pre-deploy-snapshot=false` |
| `dock run` | it mounts the service's volumes with `--volumes write` | `dock run --no-snapshot` |
| [Importing a dump](restore.md#import-a-dump) | always | can't be skipped |

Snapshots count against the server's disk: a snapshot that would leave
less than a tenth of the disk free is refused. Change retention with
`[backup] snapshot_keep` and `snapshot_days` in `config.toml`.

## Permissions

Backups are the platform's: they run on their own, and the platform's
operator decides where they go and when.

| Action | Needs |
|---|---|
| See backups, snapshots and settings | read |
| Create a database several projects can use, connect and disconnect projects, give them new passwords, restore a project's data, delete unused data | admin, or a role with *Shared databases* that may also change services in the shared database's project, and variables in the project it connects |
| Back up now, restore, import a dump; take, restore and delete snapshots | deploy |
| Restore to a time (new service or in place) | deploy |
| Change a service's schedule, turn point-in-time restore on or off, configure retention, move the backups, reveal the repository password | operator |
