# Restore a database

## Restore

[Backups](backups.md) and [snapshots](databases.md#snapshots) are both **restore points** of a service.
The **Backups** tab lists them together, and one Restore action restores
either:

- A **template database** restores into a **new** service, `db-restored`
  by default, and `db` keeps running untouched. Look at the data (the Data
  panel works on it), then **Use db-restored**: every `${{db.KEY}}`
  reference in the environment's variables becomes `${{db-restored.KEY}}`
  and the services using it redeploy. Switching back is the same action
  the other way, and `db` stays until you archive it. The new service
  runs the image, start command and memory limit `db` has, with the
  variables you added to `db`, so a database on your own build of
  Postgres restores onto that build. A Redis or Valkey backup restores
  with the template's start command, which reads the files the restore
  writes; set yours again on the new service.
- **Any other service** restores a backup or a snapshot **in place**,
  after a safety snapshot (see [Snapshots](databases.md#snapshots)): nothing refers
  to it by name. The service stops, the safety snapshot keeps what its
  volumes hold, the volumes in the backup are emptied and filled, and it
  starts again. If that fails, the safety snapshot is put back. If Dock is
  killed before the restore is done, it puts the snapshot back the next time
  it starts. When putting it back fails too, the service stays stopped.
  Restoring the safety snapshot later undoes the restore. A volume added
  after the backup is left as it is; one removed since must be added back
  first. To look at old data without stopping anything, restore a backup into a copy instead
  (`--as NAME`): a new service with the same settings, variables and
  volumes and no domains, filled from the backup before it starts on the
  image the service runs. The copy runs with the same variables as the
  original, so one that sends mail or calls other systems does that
  too. Archive the copy when you are done.

- **One project's data in a [shared
  database](databases.md#a-database-several-projects-can-use)** restores in
  place, and what it held is kept beside it.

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

## Import a dump

A dump made somewhere else (another host, a laptop, a managed database)
goes into a template database with **Import a dump** on its Backups
section, or:

```sh
dock db import shop.dump -s db
dock db import backup.sql.gz -s mysql -e staging --yes
```

The import **replaces everything the database holds**. A snapshot of
its volume is taken first; to undo the import, restore that snapshot in
place (`dock volume snapshot restore <id> -s db --in-place`). The file
streams to the database as it uploads, so the upload's progress is the
import's, and closing the page or pressing Ctrl-C cancels it.

| Database | Takes | How it loads |
|---|---|---|
| Postgres, pgvector | `pg_dump` plain SQL or custom format (`-Fc`) | in one transaction: if anything fails nothing changes. Apps wait for it to finish, and an import that waits more than 10 seconds for an app's open transaction gives up. The dump's owners and grants are left out; everything belongs to the database's owner |
| MySQL, MariaDB | `mysqldump` SQL, of named databases (`--databases a b`) or one database's tables (they go into the database it was created with: `MYSQL_DATABASE` or `MARIADB_DATABASE`, `app` by default) | into the running server, after every database but the server's own is dropped. Not one transaction: if it fails, restore the snapshot. Dumps of the server's own `mysql` database (`--all-databases`) are refused |
| MongoDB | `mongodump --archive`, with or without `--gzip` | into the running server, after every database but `admin`, `config` and `local` is dropped. Not one transaction |
| Redis, Valkey | an RDB file (`dump.rdb`, `redis-cli --rdb`) | the database stops, the file goes into its volume once the server's checker read it whole (a cut file, or one from a newer version, is refused), and it starts again. One you stopped stays stopped and has the import when you start it. A start command that moves its data (`--appenddirname`, `--appendfilename`, `--dir`) is refused |
| libSQL | SQL from `sqlite3 app.db .dump` or a libSQL dump | in one transaction, after every table and view is dropped: if anything fails nothing changes. Refused: a SQLite database file itself (dump it first), a dump cut short or ending in `ROLLBACK` (sqlite3 writes one when it hit errors), and several dumps one after another |

After an import that failed into MySQL, MariaDB or MongoDB, its snapshot
is kept until a restore in place or an import succeeds, or you delete it.
With five of them (`[backup] snapshot_keep`) the next import is refused:
restore the one with the data you want in place, or delete one you don't
need. Each holds what the database had just before a failure, so a later
one may hold half of an earlier dump. Once a restore succeeds, the others
stay for `snapshot_days` more (7), in case it was the wrong one. One that
also holds another volume of the service stays until a restore in place
of all of them succeeds, or you delete it.

Any of them may be gzipped; the format is read from the file itself.
Not taken: `pg_dumpall` files, pg_dump's tar and directory formats,
zip, zstd, bzip2 and xz. A plain Postgres dump made with
`--clean` needs `--if-exists` too.
ClickHouse takes no dump: load data with `clickhouse-client` (an
`INSERT` from a file in any format it reads).

The import doesn't stop the apps that use the database: stop or lock
them first if they write while it runs. In a [locked environment](locks.md)
a token's import waits for an admin's approval like any other change;
the file is kept (up to `max_upload_mb`) until then.

## Point-in-time restore

A daily dump loses up to a day. A Postgres template database (`postgres`,
`pgvector`) with **point-in-time restore** on restores to any moment of the
last days instead: Postgres hands each finished piece of its write-ahead
log (WAL) to a small archiver next to the database, which stores it,
encrypted, beside the backups; a base backup joins each daily dump (a
`dock backup run` by hand takes the dump alone). It
needs backups on a storage connection ([Where backups go](backups.md#where-backups-go)),
and an operator turns it on per database:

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

- **"can't be restored to a point in time"** is an alert for an archive
  that holds two histories, which an in-place restore could leave in
  earlier versions of Dock. Turn point-in-time restore off and on again:
  that starts a new archive, and the alert resolves.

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
