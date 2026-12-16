# Import a dump into a database

Status: accepted (decided by the agent, asked for by Saile)

## Context

Dock restores its own copies of a database: backups and snapshots
([0061](0061-one-restore-model.md)), a time
([0093](0093-point-in-time-restore.md)), and copies into previews
([0092](0092-preview-database-copies.md)). A dump made anywhere else had no way in
but `dock run -i ... psql < dump.sql`, which needs the right client in
the image, runs as whatever the app's URL names, stops on the first
owner or grant that names a role this server doesn't have, and leaves
half a dump behind when it fails.

## Decision

`POST {service}/import?file=<name>` takes the dump as the raw body;
`dock db import <file> -s <db>` and an Import action on the database's
Backups section send it.

| Topic | Decision |
|---|---|
| Where it goes | Into the template database itself, in place, replacing everything it holds. Unlike a restore (0061, a new service), the usual target of an import is a database made for it, often empty, and the person picks it; one who wants the old data beside the new creates a second database first and imports there |
| Safety first | A snapshot of the database's volume (trigger `before_restore`, note "before importing <file>") before anything is touched; restoring it in place undoes the import. The import holds the service's backup/snapshot claim from the snapshot to the end |
| Formats | Postgres plain SQL and custom format (pg_dump -Fc); MySQL/MariaDB SQL; a MongoDB archive (mongodump --archive, with or without --gzip); a Redis RDB. gzip around any (zstd isn't taken: its decoder would add about 165 KB to the binary for an input few dumps come in). Detected from the first bytes after decompressing (mongodump's --gzip gzips the whole archive, so it needs nothing more), and checked against the database's engine before the snapshot; text that doesn't start as SQL (a JSON or CSV export) is refused there too. Not taken: tar and directory pg_dump formats, pg_dumpall, zip, zstd, bzip2, xz (each refused with what to send instead) |
| Postgres | One transaction: every non-system schema dropped and `public` made anew, then the dump, then COMMIT. A custom archive goes through `pg_restore -f - --no-owner --no-acl` in the job; a plain dump is filtered on the control plane, statement by statement with quotes, dollar quotes and comments lexed, leaving out owners, grants, database and role statements, session authorization, transaction control, `\connect` and `\restrict`; any other psql command is refused. The COMMIT is only sent once the dump was read to its end, so a cut upload, a refused statement or a cancel changes nothing. The drop locks every table until the commit, so apps wait for the import; a 10 s lock timeout makes the import give up instead of queueing every app query behind an app's long transaction. Statements that end the transaction (END, ROLLBACK, ABORT) are refused. Large objects and publications, which live outside schemas, are dropped too |
| MySQL, MongoDB | Every database but the server's own is dropped, then the dump loads into the running server (MySQL's default database made anew for statements without USE). Not atomic: a failure says the safety snapshot puts back what it held. A dump that loads MySQL's own `mysql` or `sys` database (--all-databases) is refused, since its users would replace the root login Dock uses |
| Redis, Valkey | Stopped, snapshotted, the RDB written as the AOF base of its volume, started again (the restore's in-place path; one stopped on purpose stays stopped and reads the import when it starts). The server's own `redis-check-rdb` (or `valkey-check-rdb`) reads the file before it replaces anything. A failed write puts the snapshot back. Stopping, the snapshot, putting it back and starting run to the end even when the upload's client goes away. The start command must keep the default AOF layout (no `--appenddirname`, `--appendfilename` or `--dir`), checked again once the volumes are locked |
| Streaming | The body goes from the request through decompression (and the Postgres filter) into the job's standard input on the database's server, over the node link for a remote server. Nothing holds more than a buffer; a 1 MB statement is held at most to decide whether to keep it. A read that fails stops the job before its input closes, so no job takes part of a dump for the whole |
| Progress | The answer comes when the import is done. The server reads the upload only as fast as the database takes it, so the client's own upload progress is the import's: the CLI prints it, the UI shows it. No progress rows on the server |
| Locked environment | A token's upload is checked, kept in the requests directory (up to `max_upload_mb`) and filed as an access request, one per service (a newer upload replaces it); approving runs the import from the kept file, which goes with the request. People import directly unless the lock holds people too, as for other changes |
| Scope | Deploy, permission config.write, like restores. Audited as `database.import` or `database.import_failed`, naming the file, format, size and the safety snapshot |

## Consequences

- An import into a database the app is writing to races the app; the
  guide says to stop or lock the app first for a clean copy.
- Large objects, extensions that need files on the server and dumps from
  a newer major version than the template's fail with the database's own
  error; the import changes nothing (Postgres) or names the snapshot.
- A plain dump made with `--clean` needs `--if-exists` too: its DROPs
  find nothing in the emptied database.
- The import reads the decompressed dump on the control plane, so a
  compressed upload crosses the node link uncompressed.
