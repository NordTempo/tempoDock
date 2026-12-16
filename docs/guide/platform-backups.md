# Back up the platform

The control plane backs itself up every day at the install's backup hour
(default 03:00), into the same restic repository as the databases. Out of
the box that repository is a Docker volume on this server, not off-box:
configure an S3 repository ([databases and backups](backups.md#where-backups-go))
and keep its password outside the platform.

```sh
dock backup status                   # control plane: succeeded 5h ago (snapshot 4cf53263, 2.1 MB), next Thu 03:00
dock backup run --control-plane      # now (admin)
```

For a file in hand (before an upgrade, or to [move](move-control-plane.md)),
on the control plane, as root or the `dock` user. It is safe while dock
runs: the database is copied with SQLite's `VACUUM INTO`, never the live
file.

```sh
sudo dock admin backup                               # ./dock-backup-<host>-<time>.tar.gz
sudo dock admin backup -o /root/dock.tar.gz --include-registry
ssh server 'sudo dock admin backup -o -' > dock.tar.gz
```

| In the archive | Holds |
|---|---|
| `dock.db` | Projects, services, releases, domains, users, tokens, audit log, sealed variable values and credentials |
| `secret.key` | The AES-256 key that opens every sealed value. Without it the database's secrets are lost for good |
| `link.key` | The control plane's identity: what nodes pin |
| `registry.key` | Signs registry tokens |
| `builds/` | Build logs and saved container output |
| `config.toml` | `/etc/dock/config.toml` |
| `registry/` | Only with `--include-registry` (root): the image registry's storage, so rollbacks to old releases work right after a move. Otherwise their images are built or pushed again. Not needed when the images are [in a bucket](registry.md#images-in-object-storage): the restored database points the new registry at it |

**The archive holds every secret of the platform.** It is created 0600 and
never overwrites a file; keep it that way, store it encrypted, and delete
copies you no longer need.

Not in it:

- App volumes: backed up per service ([database backups](backups.md)).
- `/var/lib/dock-caddy`: certificates, issued again on demand (slow, and it
  counts against CA rate limits with many domains).
- The Cloudflare Tunnel token: in `/etc/dock/cloudflared.env` and the
  Cloudflare dashboard.

To get the latest control plane backup out of a bucket, SFTP server or
WebDAV folder as a file,
on any machine with Docker and the `dock` server binary:

```sh
sudo dock admin fetch-backup -o /root/dock.tar
```

It asks where the backups are, how to sign in and the repository password (or reads
them from `DOCK_RESTORE_*`, see [The server is gone](recover.md)),
finds the newest control plane snapshot, streams it to the file and checks
it from start to end before giving it its name. Restore it as in
[Moving the control plane](move-control-plane.md).

From a local repository, on the server holding it, run restic by hand
(`docker volume ls --filter name=dock_backups_` finds the volume;
`read -rs RESTIC_PASSWORD` keeps the password out of shell history):

```sh
docker run --rm -v dock_backups_<id>:/repo -e RESTIC_REPOSITORY=/repo -e RESTIC_PASSWORD \
  restic/restic:0.18.1 dump --tag dock-control-plane latest /dock-control-plane.tar > dock.tar
chmod 600 dock.tar
```
