# Backups to SFTP and WebDAV

Status: accepted (decided by the agent for the coordinator). Amends
[0039](0039-backups-on-storage-connections.md).

## Context

Backups go to the servers' disks or an S3 bucket on a storage
connection. Many people who self-host already have somewhere else to
put files: a storage box or NAS reached over SFTP, a Nextcloud or NAS
share over WebDAV. They should not need a bucket to get backups off
the box.

restic reads SFTP itself, but by running `ssh`, which the database
images backup jobs run in (postgres, mysql, redis, mongo) don't have.
It has no WebDAV backend. Its `rclone:` backend runs `rclone serve
restic --stdio` and talks to it over a pipe; rclone is one static Go
binary with SFTP and WebDAV built in.

## Decision

| Topic | Decision |
|---|---|
| Kinds | A storage connection has a kind: `s3` (every existing one), `sftp` or `webdav` (migration 0157: `kind`, `username`, `host_key`) |
| Transport | restic's `rclone:` backend for both new kinds. rclone comes from a pinned image (`backup.rclone_image`), copied into its own per-server volume (`dock_rclone_*`) the first time a job there needs it, and mounted read-only at `/dock-rclone`. Servers that only back up locally or to a bucket never pull it. The remote is configured through `RCLONE_CONFIG_*` variables in the job's environment, never a file |
| Dock binary | Grows only by a connection check: an SSH handshake and an SFTP `realpath` (golang.org/x/crypto/ssh, already a dependency's module) and a WebDAV `PROPFIND` (net/http). No storage client in the daemon's data path |
| SFTP | Host, port (22 default), user, a password or a private key (OpenSSH or PEM, no passphrase), and the server's host key. Adding a connection pins the key the server shows then (or takes `--host-key`); jobs refuse any other (rclone `host_keys`). A rotated key is trusted again with `dock storage set NAME --trust-host-key`. rclone runs no shell commands on the server (`shell_type none`), so restricted accounts work |
| WebDAV | A URL (the folder Dock may write in), user and password. Vendor `other` |
| Folder | As for buckets: backups go to a folder (default `dock-backups`) under the connection, relative to the SFTP login directory or the WebDAV URL |
| Repository names | `sftp://user@host:port/folder` and `webdav:https://host/base/folder`, beside `s3:...`. They label snapshots and checks as today |
| Checks | The connection check runs on add and on any change but a rename. The weekly repository check and the restore drill ([0096](0096-checked-backups.md)) and restores run the same restic jobs with the rclone remote, so they work unchanged |
| Moves | `dock backup move` copies to and from any kind; restic copies with the source's credentials beside the target's (a second rclone remote, `dockfrom`). Between two buckets it still needs one set of keys. An SFTP or WebDAV source is emptied by `rclone purge` of its folder in a job. Two connections can reach one place (an SFTP login and a WebDAV URL of the same box), so the copy refuses a target whose repository ID is the source's, and the purge leaves a source alone that holds another repository in a folder inside it |
| Bucket only | The registry's images and point-in-time restore's WAL archive are written by Dock itself through its S3 client. They refuse an SFTP or WebDAV connection and say a bucket is needed |

## Left out

- `dock admin recover` and `dock admin fetch` from SFTP or WebDAV:
  recovering a lost control plane still reads a bucket. The control
  plane's own backup goes to SFTP and WebDAV like the rest, and a
  running Dock restores from it. Rebuilding with a new server needs a
  bucket or the files copied to one.
- SSH key passphrases, SFTP absolute paths outside the login directory,
  WebDAV vendor quirks (Nextcloud chunked uploads). restic's packs are
  small enough for plain PUTs.
- Other rclone backends (Google Drive, Dropbox, SMB). Each needs its
  own fields and check; SFTP and WebDAV cover what people already run.
