# Database backups

| What | How |
|---|---|
| Postgres template | The server's roles (`pg_dumpall --roles-only`) and `pg_dump -Fc`, in a short-lived container of the same image (so the tools match the server), streamed into restic |
| MySQL and MariaDB templates | `mysqldump` (MariaDB: `mariadb-dump`) of every database but the server's own, with routines, triggers and events. `--single-transaction` makes it a consistent snapshot of InnoDB tables; writes to other engines during the dump can leave them inconsistent |
| Redis template | `redis-cli --rdb`: a consistent snapshot over the replication protocol |
| MongoDB template | `mongodump --archive` of every database. A single server has no oplog, so writes during the dump can leave it inconsistent, within a collection too: for an exact copy, stop the app's writes while it runs, or take a volume snapshot. No point-in-time restore |
| ClickHouse template | ClickHouse's own `BACKUP` of every database but the server's, written into its volume and stored in restic file by file, so table parts that didn't change cost nothing the next day. Each table is read at one moment; tables aren't read at the same moment. Users created with `CREATE USER` aren't in it. While it runs, the volume needs free space for a copy of the data |
| libSQL template | The server's own SQL dump (`GET /dump`), read in one transaction. A restore loads it into the new server in one transaction. The dump can't write a table whose name holds a double quote (`"`), so a backup of one fails rather than leave it out |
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

A volume snapshot ([Snapshots](databases.md#snapshots)) is the whole server: passwords, grants and
every database included. Backups from before roles were saved restore as
they did: create a role they name first, on the restored service.

Backups run daily at 03:00 (the control plane's local time) and after a
server that was offline at that time reconnects. One runs at a time.
The backup of a project's own Postgres, MySQL or MariaDB that has waited
for a lock for 30 minutes, as when someone left a transaction open, fails
and raises the usual alert, so the next one can start; how long the dump
itself takes doesn't matter. Look in `dock db sessions` for a session that
is idle in a transaction or has long been idle: it may hold the lock.
The backup of any database whose server hasn't answered at all for 10
minutes, as when it is frozen or out of resources, fails the same way. A
server that is only slow still answers, and its backup takes the time it
needs.

```sh
dock backup list -s db             # schedule and the latest runs, with snapshot IDs
dock backup run -s db              # now, and wait for it
dock backup schedule -s db --hour 4
dock backup schedule -s worker --off
```

The service's **Backups** tab shows the same, with Run now and Restore. A
failed backup marks the service ▲ on the project page until the next one
succeeds.
**View log** on a run (or `dock backup log <id> -s db`) shows what its job
printed: the last 16 KB, with the repository's and database's secrets
masked, for a service's newest 20 runs, to anyone with deploy access.

## Where backups go

Out of the box each server keeps a local restic repository in a Docker
volume: **not off-box**. Losing the server loses them. Send them to any
S3-compatible bucket (AWS S3, Hetzner, Cloudflare R2, Backblaze B2, MinIO,
Garage), an SFTP server (a storage box, a NAS) or a WebDAV folder
(Nextcloud, a NAS share): add it once as a storage connection, then move the
backups there:

```sh
printf %s "$SECRET" | dock storage add hetzner-backups --endpoint https://hel1.your-objectstorage.com \
  --region hel1 --bucket backups-dock --access-key-id "$KEY_ID" --secret-access-key-stdin
dock backup move --storage hetzner-backups          # folder dock-backups in the bucket
dock backup status                                   # where the backups are, and how the move went
```

```sh
dock storage add storagebox --sftp u41233@u41233.your-storagebox.de:23 --key-file ~/.ssh/dock_backups
printf %s "$APP_PASSWORD" | dock storage add nas --webdav https://nas.example.com/remote.php/dav/files/dock \
  --user dock --password-stdin
```

Dock signs in before saving an SFTP server or WebDAV folder, so a wrong
password fails at once. An SFTP server signs Dock in with a password
(`--password-stdin`) or a private key without a passphrase (`--key-file`).
Before it sends either, Dock asks the server for its host key alone and
shows its fingerprint: compare it with the one your provider publishes and
say yes, or give it as `--host-key SHA256:...` (needed without a terminal,
as with `--password-stdin`). Dock pins it and signs in only then, so a
password or key never reaches a server nobody checked. If the server's key is
ever replaced, backups stop until you trust the new one with
`dock storage set storagebox --trust-host-key`. Backups go in a folder
(`dock-backups` unless `--path` says otherwise) under the login directory
or the WebDAV URL. Jobs reach both through rclone, which a server pulls the
first time it backs up there. Point-in-time restore keeps its WAL in a
bucket, so it needs backups in one. A lost control plane comes back from
any of the three ([Recover a lost server](recover.md)).

The console has the same: the Storage page (one address field:
`s3://host/bucket`, `sftp://user@host:port` or a WebDAV `https://` URL),
and **Move to storage** on the Backups page. A move copies every repository
holding backups into the new place, checks the copy, points each backup at
its copy (restores keep working), makes it where new backups go, and then
empties the old repositories. Backups and restores wait while it runs; a
failure before the switch changes nothing. Between two buckets, both
connections need the same endpoint and keys. A repository URL set with
`dock backup configure` before this became a storage connection on update.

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

## Checked backups

A backup that was written is not yet one that restores. Once a week, in
the backup hour and after that night's backups, Dock proves both:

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
daemon started, a new database's first drill for the first one after it
was created, and a failed one is tried again the next night.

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
