# Upgrading Dock

The platform console's Updates page (by the account, at the foot of its menu) shows when a newer
release is out, with its notes, and updates the platform: the control
plane first, then every node. The overview says when one is out. The CLI
does the same:

```sh
dock update             # versions, the newer releases' notes, each server's version
dock update apply       # update to the newest release and wait until every server runs it
dock update apply v0.4.0 --detach
```

Apps and routing keep running, and so does the console: while the
control plane is backed up it shows everything but takes no changes (they
answer `updating`; try again in a minute), and while it restarts pages
wait a few seconds and then load. What happens:

1. The control plane downloads the release (its binary for every server's
   architecture, the install tarball, `SHA256SUMS` and its signature) and
   refuses a release whose signature isn't Dock's and any file that
   doesn't match `SHA256SUMS`.
2. It asks its updater: `dock-update.service`, which runs as root,
   started by `dock-update.path`. The updater copies the release out of
   the daemon's reach and checks it again, signature included, writes a
   control plane backup to `/var/lib/dock-update/`, stops `dock`, and runs
   the new release's `install.sh`, which swaps the binary and refreshes
   the units, as below. From the request until then, Dock takes no
   changes, so the backup has every one it accepted.
3. If `install.sh` fails, or the new version doesn't answer on the API
   within 90 seconds, the updater puts the old binary, units and database
   (from the backup) back and starts it. Changes made in those seconds are
   lost. The console and `dock update` show the result and the end of the
   log; `journalctl -u dock-update` has all of it.
4. The control plane, now on the new version, updates each node behind
   it over its link, one at a time: the node gets the files, checks them,
   and its own updater applies them the same way (no backup: a node has
   no database). Offline nodes are skipped; `dock update apply` again
   takes them once they are back.

Everything is audited as platform events (`dock audit --platform`).

## The nightly channel

When main changed, its newest build that passed its checks is published
as a pre-release, at most one an hour: `vX.Y.Z-nightly.YYYYMMDD` (`.2`,
`.3` for more that day), signed like any release. A control plane on the
nightly channel is offered those too, so you can try changes on your own
servers before they are released to everyone:

```sh
dock update channel nightly   # offer nightlies as well as releases
dock update apply             # take the newest
dock update channel stable    # releases only again
```

Nothing updates by itself. Back on stable, the control plane keeps the
nightly it runs until a newer release is out. Only the newest 70 nightlies
are kept, about a week of them, less when main is busy. New installs,
`dock self-update --latest` and the Homebrew tap only ever take releases.

Coming from v0.14 or v0.23? Read
[Upgrading from 0.14 or 0.23](../upgrading/0.14-and-0.23-to-latest.md)
first: services that keep data in an anonymous Docker volume lose it on
their first restart after the update.

**The first update to a version with updates in the console is by hand**,
because the updater units come with it, and so is a node's first update
to protocol 4 (`dock update` lists such nodes with the command). By hand
means downloading the new release as in [Install](install.md) and re-running
the script from its tarball, so the units match the binary:

```sh
sudo DOCK_BINARY=./dock-linux-amd64 ./deploy/install.sh     # also refreshes units and caddy.json
# or let it download the tarball's version:
sudo ./deploy/install.sh
```

With several servers, upgrade the control plane first, then each node the
same way (re-run `install.sh` there; it stays a node). Then install the
matching CLI on laptops and in CI with `dock self-update` ([The CLI](cli.md));
`dock version` shows whether they are in step.

- Database migrations run on start and only go forward. Updates from the
  console back up first; by hand, run `sudo dock admin backup`
  ([Backups](platform-backups.md)).
- A deploy running during the restart is marked `failed`; the previous
  release keeps serving. Deploy again afterwards.
- Rolling back by hand (the old binary and `dock.db` from the backup the
  update took) leaves the containers of releases deployed since then
  running, unknown to the restored database: drift lists them. The
  database hands out their release numbers again, so the next deploy of
  such a service fails before changing anything, naming the container to
  remove. Run `docker rm -f` on the containers drift lists, then restart
  each service (`dock restart`).
- To upgrade Caddy, re-run with `CADDY_VERSION=x.y.z` and `CADDY_SHA256`
  (of that release's tarball for this server's architecture), then
  `sudo systemctl restart dock-caddy` (the script doesn't restart a running
  Caddy). Traffic blips briefly; `--resume` restores the routes. A
  rollback leaves an upgraded Caddy, cloudflared or BuildKit image as it
  is.
- BuildKit follows Dock: an update sets `[buildkit] image` to the image
  that release pins by digest, and the next build starts it. An image you
  set yourself stays when it comes from another repository or is a newer
  `moby/buildkit` than the release's.
- To upgrade `cloudflared`, re-run with `CLOUDFLARED_VERSION` and
  `CLOUDFLARED_SHA256` (from the release notes); the tunnel restarts.
- Upgrading an install from before the app firewall: the script moves Caddy
  to the `dock-caddy` user (one Caddy restart, `--resume` restores routes),
  takes `dock` out of the `docker` group, and enables `dock-firewall`.
  Existing app networks keep their Docker-assigned addresses; the firewall
  covers them too.
- Air-gapped: copy a release's assets to `<dir>/<version>/` on the
  control plane and set `[updates] source = "<dir>"`.
