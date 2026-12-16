# Recover a lost server

The only server is lost: disk, provider or account. Everything comes back
from backup storage onto a fresh server, in two commands. It works when
backups went to an S3 bucket, an SFTP server or a WebDAV folder; a local
repository was lost with the server.

What you need, kept outside the platform:

- Where the backups are: the bucket's endpoint, name and folder and keys
  that can read it, or the repository `dock backup status` names
  (`sftp://...` or `webdav:...`) and how to sign in.
- For an SFTP server, its host key's fingerprint, as the provider
  publishes it.
- The backup repository's password.

**1. Bring the control plane back.** On the new server, as root:

```sh
curl -fsSL https://dock.nordtempo.com/install.sh | sudo bash -s -- --restore-from-bucket
```

It installs Docker and Dock, asks where the backups are and for the
password, fetches the newest control plane backup (`dock admin
fetch-backup`) and installs from it as `--restore` does: same identity,
users, tokens, secrets and history. To run it without questions, set
these (with `sudo`, pass them through with `--preserve-env=`). For a
bucket:

| Variable | Meaning |
|---|---|
| `DOCK_RESTORE_S3_ENDPOINT` | The store's URL, like `https://fsn1.your-objectstorage.com` |
| `DOCK_RESTORE_S3_BUCKET` | The bucket |
| `DOCK_RESTORE_S3_PATH` | The folder in the bucket; may be empty |
| `DOCK_RESTORE_REPOSITORY` | Instead of those three: the whole restic URL, `s3:https://<endpoint>/<bucket>/<folder>` |
| `DOCK_RESTORE_S3_ACCESS_KEY_ID`, `DOCK_RESTORE_S3_SECRET_ACCESS_KEY` | The bucket's keys |
| `DOCK_RESTORE_S3_REGION` | Its region, if the store wants one |
| `DOCK_RESTORE_S3_PATH_STYLE` | `0` puts the bucket in the host name. Default `1`: in the path |
| `DOCK_RESTORE_PASSWORD` | The backup repository's password |

For an SFTP server or WebDAV folder:

| Variable | Meaning |
|---|---|
| `DOCK_RESTORE_REPOSITORY` | The repository as `dock backup status` names it: `sftp://<user>@<host>[:<port>]/<folder>` or `webdav:https://<host>/<path>/<folder>` |
| `DOCK_RESTORE_SFTP_PASSWORD` or `DOCK_RESTORE_SFTP_KEY_FILE` | The SFTP password, or a file with the private key |
| `DOCK_RESTORE_SFTP_HOST_KEY` | The server's host key or its fingerprint (`SHA256:...`). Without it the fetch shows the key the server has and asks; with `--yes` it stops and names it |
| `DOCK_RESTORE_WEBDAV_USER`, `DOCK_RESTORE_WEBDAV_PASSWORD` | The WebDAV user and password |
| `DOCK_RESTORE_PASSWORD` | The backup repository's password |

Add `PUBLIC_IP`, `BASE_DOMAIN`, `NODE_LISTEN` or `CLOUDFLARE_TUNNEL_TOKEN`
as for a new install. The fetched archive stays in
`/root/dock-recovered-<time>.tar`. It holds every secret of the platform:
delete it once the install works.

**2. Bring the apps back.** The control plane is running, but in recovery
mode: no app runs yet, and nothing should start on an empty volume.

```sh
sudo dock admin recover
```

It shows a plan and asks before it changes anything: each stateful
service of this server with its newest backup and how old it is, and
what has none.

```
SERVICE                   KIND      PLAN       BACKUP    TAKEN   SIZE
acme/shop/production/db   postgres  restore    4cf53263  5h ago  2.1 MB
acme/shop/production/api  volume    restore    91be07aa  5h ago  340 MB
acme/blog/production/db   postgres  no backup
```

Once you agree, services come back one at a time, databases first. A
service's volumes are filled before it starts, and a database loads its
dump before anything that uses it starts, so nothing comes up on empty
data that has a backup. Each service starts from its last release. A
service that was never backed up starts on empty volumes, and the report
at the end says so, next to what was restored and what failed.

| | |
|---|---|
| `sudo dock admin recover --yes` | Don't ask; end recovery mode when nothing failed |
| `sudo dock admin recover --report` | The latest run's report again |
| `sudo dock admin recover --json` | The plan alone, for scripts |
| `sudo dock admin recover --done` | End recovery mode |

If something failed, fix what the report names and run it again: what
already runs is left alone. An image that was only in the lost server's
registry is gone: a service with a GitHub source is built again from the
commit it ran (the report says `rebuilding`), one deployed with `dock
deploy` needs a new deploy. Images
[in a bucket](registry.md#images-in-object-storage) come back on their own.

No scheduled backup runs while recovery mode is on, so an empty volume
is never backed up over a good one. End it once the apps check out, then
point DNS at the new server
([the new server replaces the old one](move-control-plane.md#the-new-server-replaces-the-old-one))
and check `dock backup status`.
