# Databases and backups

Postgres, MySQL, MariaDB, Redis, Valkey and MongoDB come as templates: a regular service with a pinned
image, a volume, generated credentials and defaults tuned for a small
server. Every service with a volume is backed up daily with restic, and a
database restores into a new service, never over the live one; once it
checks out, the environment switches to it in one step. Design:
[ADR 0019](../decisions/0019-templates-and-backups.md) and
[ADR 0061](../decisions/0061-one-restore-model.md).

## Add a database

```sh
dock service create db --template postgres     # or pgvector, mysql, mariadb, redis, valkey, mongodb
dock env set -s api DATABASE_URL='${{db.DATABASE_URL}}' --deploy
```

In the UI: **New service › Template**, under Databases. Apps that need a
database bring their own from a [template](templates.md).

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
  by hand.

## Backups

| What | How |
|---|---|
| Postgres template | The server's roles (`pg_dumpall --roles-only`) and `pg_dump -Fc`, in a short-lived container of the same image (so the tools match the server), streamed into restic |
| Redis template | `redis-cli --rdb`: a consistent snapshot over the replication protocol |
| MongoDB template | `mongodump --archive` of every database. A single server has no oplog, so writes during the dump can leave it inconsistent, within a collection too: for an exact copy, stop the app's writes while it runs, or take a volume snapshot. No point-in-time restore |
| Any other service with a volume | The volume's files, mounted read-only. A database writing while it is copied can leave an inconsistent copy: use a template for databases |

A Postgres backup is the template's database (`POSTGRES_DB`) and the
server's roles. A restore creates the roles the new service lacks, with
their settings and memberships, before the data, so a dump that names one
(a row-level-security policy `TO tenant`) restores. Three things are not
in it:

- **Role passwords.** A restored role has none and can't log in until you
  set one: `ALTER ROLE tenant PASSWORD '...'` on the restored service
  (the Data tab or `dock db`).
- **Grants and ownership.** A restored copy's objects belong to its own
  user; grant your roles their tables again.
- **Other databases** in the same server.

A volume snapshot (below) is the whole server: passwords, grants and
every database included. Backups from before roles were saved restore as
they did: create a role they name first, on the restored service.

Backups run daily at 03:00 (the control plane's local time) and after a
server that was offline at that time reconnects. One runs at a time.

```sh
dock backup list -s db             # schedule and the latest runs, with snapshot IDs
dock backup run -s db              # now, and wait for it
dock backup schedule -s db --hour 4
dock backup schedule -s worker --off
```

The service's **Backups** tab shows the same, with Run now and Restore. A
failed backup is a problem on the project page until the next one succeeds.
**View log** on a run (or `dock backup log <id> -s db`) shows what its job
printed: the last 16 KB, with the repository's and database's secrets
masked, for a service's newest 20 runs, to anyone with deploy access.

### Where backups go

Out of the box each server keeps a local restic repository in a Docker
volume: **not off-box**. Losing the server loses them. Send them to any
S3-compatible bucket (AWS S3, Hetzner, Cloudflare R2, Backblaze B2, MinIO,
Garage): add it once as a storage connection, then move the backups there
([ADR 0039](../decisions/0039-backups-on-storage-connections.md)):

```sh
printf %s "$SECRET" | dock storage add hetzner-backups --endpoint https://hel1.your-objectstorage.com \
  --region hel1 --bucket backups-dock --access-key-id "$KEY_ID" --secret-access-key-stdin
dock backup move --storage hetzner-backups          # folder dock-backups in the bucket
dock backup status                                   # where the backups are, and how the move went
```

The console has the same: the Storage page, and **Move backups** on the
Backups page. A move copies every repository holding backups into the
bucket, checks the copy, points each backup at its copy (restores keep
working), makes the bucket where new backups go, and then empties the old
repositories. Backups and restores wait while it runs; a failure before the
switch changes nothing. Between two buckets, both connections need the same
endpoint and keys. A repository URL set with `dock backup configure`
before this became a storage connection on update.

The repository password is made on first use; **store it** in your password
manager: without it nobody can read the backups, including you after losing
the server. Operators show it with `dock backup status --reveal`.

Retention per service: 7 daily, 4 weekly and 6 monthly snapshots of the
scheduled backups, and apart from those the last 5 manual ones
(`dock backup run`, Back up now): a manual backup never pushes out a
daily one, nor the other way round. An operator changes the daily, weekly
and monthly numbers, and the hour every service follows by default, with
`dock backup configure --keep-daily 14 --keep-weekly 4 --keep-monthly 6 --hour 2`.

A store on your LAN (MinIO on a NAS) is a private address: allow it with
`[network] allow_private` in `config.toml`, since backup jobs run on the
app network.

### Checked backups

A backup that was written is not yet one that restores. Once a week, in
the backup hour and after that night's backups, Dock proves both
([ADR 0096](../decisions/0096-checked-backups.md)):

- **Repository check**: `restic check` on every repository holding
  backups (the bucket, or each server's local one): the whole structure,
  and a random 1 GB of the data read back and re-hashed. A small
  repository is read in full every week.
- **Restore drill**: every template database's newest snapshot is
  restored into a throwaway service `<name>-drill`, asked a question
  (Postgres and MySQL count their tables, Redis its keys), and removed
  with its volume. The database itself is never touched. A snapshot over
  2 GB is skipped by the weekly drill, and says so, since restoring it
  needs that much free disk for a moment; run it by hand when the server
  has room. Volume backups have no drill; the repository check covers
  them.

A new install's first check waits for the first backup hour after the
daemon started, and a failed one is tried again the next night.

```sh
dock backup list -s db     # repository check: passed 3d ago, restore drill: passed 3d ago: 42 tables in 18 s
dock backup status         # weekly checks on or off, and each repository's latest check
dock backup check          # check every repository now, and wait (operator)
dock backup drill -s db    # run db's drill now, whatever its size (operator)
dock backup check --off    # turn the weekly checks and drills off; --on turns them back on
```

The service's **Backups** tab shows the same lines. A failed check or
drill raises a "backup failed" alert (a warning): the platform's for a
repository, the service's for a drill. The next one that passes resolves
it.

"Checked" means the structure is sound and a sample of the data read
back, not every byte. To read all of it, run restic yourself with the
repository password (it downloads the whole repository from a bucket):
`restic -r <repository> check --read-data`.

## Restore

Backups and snapshots (below) are both **restore points** of a service.
The **Backups** tab lists them together, and one Restore action restores
either:

- A **template database** restores into a **new** service, `db-restored`
  by default, and `db` keeps running untouched. Look at the data (the Data
  panel works on it), then **Use db-restored**: every `${{db.KEY}}`
  reference in the environment's variables becomes `${{db-restored.KEY}}`
  and the services using it redeploy. Switching back is the same action
  the other way, and `db` stays until you archive it.
- **Any other service** restores a backup or a snapshot **in place**,
  after a safety snapshot (see [Snapshots](#snapshots)): nothing refers
  to it by name. The service stops, the safety snapshot keeps what its
  volumes hold, the volumes in the backup are emptied and filled, and it
  starts again. If that fails the safety snapshot is put back; restoring
  it later undoes the restore. A volume added after the backup is left as
  it is; one removed since must be added back first. To look at old data
  without stopping anything, restore a backup into a copy instead
  (`--as NAME`): a new service with the same settings, variables and
  volumes and no domains, filled from the backup before it starts on the
  image the service runs. The copy runs with the same variables as the
  original, so one that sends mail or calls other systems does that
  too. Archive the copy when you are done.

From the CLI:

```sh
dock backup restore -s db --snapshot 4cf53263          # into db-restored
dock volume snapshot restore 12 -s db                  # the same, from a snapshot
dock backup restore -s uploads --snapshot 9d2c11f0 --in-place   # a service's volumes, in place
dock backup restore -s uploads --snapshot 9d2c11f0 --as uploads-old   # or into a copy, nothing stops
dock service switch-references db --to db-restored --dry-run   # who would redeploy
dock service switch-references db --to db-restored     # use it
dock service switch-references db-restored --to db     # switch back
```

A backup's restore gets new credentials, a snapshot's keeps the
snapshot's. The switch needs every referenced key on the new service, and
is refused while the environment has other staged changes (apply or
discard them first). Literal URLs naming the host (`postgres://db:5432`)
are not rewritten; use references so a switch catches them.

The new service is no place to switch to until its restore succeeded: the
switch is refused while the restore runs, and after it failed. A failed
restore raises an alert and archives its service as
`db-restored-failed-<restore id>`, volume kept for a look, so the name is
free: run the restore again.

Restores read only the repository backups go to now. A backup whose
snapshot is in another one (its storage connection's endpoint or bucket
changed, say) says so on Settings, Backups, Restore is off for it, and it is
restored by hand.

By hand, with the repository password: `restic -r <repository> restore
<snapshot> --target <dir>` (locally, the repository is the
`dock_backups_*` volume on the server). A volume backup holds one folder
per volume. A service's scheduled snapshots are tagged `dock-s<id>`, its
manual ones `dock-s<id>-manual`.

A Postgres backup read by hand is one file, `/postgres.dump`: a 21-byte
line `DOCKPG1 <length>`, the roles as SQL of that length, then the
`pg_dump -Fc` archive. Take the two apart before `pg_restore`:

```sh
restic -r <repository> dump <snapshot> /postgres.dump > backup.bin
n=$(head -c 21 backup.bin | cut -c9- | sed 's/^0*//')        # the length of the roles
tail -c +22 backup.bin | head -c "${n:-0}" > roles.sql        # psql -f roles.sql
tail -c +$((22 + ${n:-0})) backup.bin | pg_restore --no-owner --no-acl -d app
```

A file that starts with `PGDMP` is a backup from before roles were saved:
pipe it into `pg_restore` as it is.

## Point-in-time restore

A daily dump loses up to a day. A Postgres template database (`postgres`,
`pgvector`) with **point-in-time restore** on restores to any moment of the
last days instead: Postgres hands each finished piece of its write-ahead
log (WAL) to a small archiver next to the database, which stores it,
encrypted, beside the backups; a base backup joins each daily dump (a
`dock backup run` by hand takes the dump alone). It
needs backups on a storage connection ([Where backups go](#where-backups-go)),
and an operator turns it on per database ([ADR 0093](../decisions/0093-point-in-time-restore.md)):

```sh
dock backup pitr on db --days 7     # restarts db once, then takes a base backup
dock backup list db                 # the restorable window, and how archiving does
dock backup restore db --to-time 2026-11-17T14:01Z              # into db-restored
dock backup restore db --to-time 2026-11-17T15:01+01:00 --in-place
dock backup restore db --to-time latest --as db-now             # the newest moment archived
dock backup pitr off db             # restarts db without archiving
```

- **The window** runs from the oldest base backup to the newest archived
  WAL, usually under a minute behind (`archive_timeout` is 60 s). Times are
  UTC unless they carry an offset. It is a list of ranges: usually one,
  and one more each time archiving stopped and started again (turned off
  and on, an in-place restore). `dock backup list` and the Backups tab
  show each; a time between two is refused.
- **Latest** (`--to-time latest`, the "latest" shortcut in the dialog)
  restores the newest moment archived without naming a time: up to a
  minute behind a running database, the last commit of a stopped one.
  The restore says which moment it was.
- **Into a new service** (`db-restored`, or `--as`) with the credentials
  db had; check it, then **Use db-restored** as for any restore.
  `--in-place` stops db, keeps what it holds in a safety snapshot
  (restoring that one undoes it), restores, and starts it again; the
  window starts over with a new base backup.
- **Refusals** name what is possible: a time before the oldest base
  backup, or past what the archive holds, or a lost WAL segment, says the
  latest time it can reach. A quiet database's last minute may not be
  archived yet: wait a minute and ask again. While the storage can't be
  reached nothing restores to a time, and the refusal says so.
- **Storage**: base backups deduplicate from day to day, so they cost
  about the database's size; WAL costs about the database's writes for
  the days kept, compressed. Retention runs with the daily backup. A
  backup move (`dock backup move`) starts the window over in the new
  storage.
- **Turning it off** keeps the window until it ages out with the daily
  backups; it ends with the database's last commit before the restart.
  Turned on again, the window starts over with a new base backup: times
  before it was off and after it came back restore, a time in between is
  refused with the gap's ends and the ranges that restore. If the restart
  fails before the database stopped, it still archives, so point-in-time
  restore stays on and the audit log says so: fix what failed the release
  and turn it off again.
- **A stopped database** keeps its window, up to its last commit, and
  restores into a new service like a running one; `--to-time latest`
  gets that last commit.

### When archiving stalls

If the storage stops answering, or its keys stop working, Postgres keeps
every WAL file it couldn't archive, and the database's disk fills until
archiving catches up. Before that happens, the archiver's health check
fails and an alert opens ("Archiving of shop/production/db is behind"): a
finished WAL file waited over 5 minutes, or the waiting WAL takes over
1 GB or a tenth of the database's disk. The alert and `dock backup list db`
say how much waits, how long, and the last upload error. It resolves by
itself once archiving catches up.

To recover:

1. Fix the storage (`dock storage`), and the archiver uploads what waits;
   nothing is lost meanwhile, it is only not off the server yet.
2. If the disk is close to full and the storage can't be fixed in time,
   `dock backup pitr off db`. db restarts without archiving, and Postgres
   frees the waiting WAL at its next checkpoint (within 5 minutes). The archive
   settings are on db's command line, so only that restart drops them, not
   a reload. Turn it on again when the storage works; it starts a new
   window with a base backup.
3. A database whose disk already filled stops writing. Free space on the
   server (or grow the volume), then turn point-in-time restore off as in 2.

## Snapshots

A snapshot is a quick copy of a service's volumes on its own server, for
the minutes before something risky: a migration, a bulk edit, a
`dock run` ([ADR 0047](../decisions/0047-volume-snapshots.md)). It works for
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
to it as in [Restore](#restore). Any other service restores **in place**:
it stops, its current data is snapshotted first (the *safety snapshot*,
which undoes the restore), the snapshot is copied in, and it starts again.
Deploys wait meanwhile. (`--in-place` also works for a template database,
for scripts; the console doesn't offer it.)

Two actions take one by themselves, and stop if it fails:

| Before | When | Skip it |
|---|---|---|
| A pre-deploy command | the service's `pre_deploy_snapshot` is on (off by default): every deployed stateful service in the environment, since a migration may touch any of them | `dock service update --pre-deploy-snapshot=false` |
| `dock run` | it mounts the service's volumes with `--volumes write` | `dock run --no-snapshot` |

Snapshots count against the server's disk: a snapshot that would leave
less than a tenth of the disk free is refused. Change retention with
`[backup] snapshot_keep` and `snapshot_days` in `config.toml`.

## Permissions

Backups are the platform's: they run on their own, and the platform's
operator decides where they go and when.

| Action | Needs |
|---|---|
| See backups, snapshots and settings | read |
| Back up now, restore; take, restore and delete snapshots | deploy |
| Restore to a time (new service or in place) | deploy |
| Change a service's schedule, turn point-in-time restore on or off, configure retention, move the backups, reveal the repository password | operator |
