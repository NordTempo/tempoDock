# Move the control plane

A move takes the control plane's state to another server with the same
identity: same link key, so nodes keep trusting it and never re-join; same
install ID, users, tokens, secrets and history. There are two shapes:

| | The old server becomes a node | The new server replaces the old one |
|---|---|---|
| When | Only the control plane moves; apps stay (the homelab hands over to a VPS and keeps running staging) | The old server is gone, or everything moves to a bigger server |
| Apps on the old server | Keep running there, untouched; it joins as a node under its name | Are expected on the new server: redeploy them, restore databases from their backups |
| `install.sh` | `--restore ARCHIVE --old-server-becomes-node` | `--restore ARCHIVE` |

The new server runs the same dock release or a newer one. The restore keeps
the old `config.toml` except what describes the machine (API and node
addresses, public IP, ingress, BuildKit size, app network, registry
address and storage), which is set as for a new install from the same
variables (`LISTEN`, `NODE_LISTEN`, `PUBLIC_IP`, `CLOUDFLARE_TUNNEL_TOKEN`,
...). The base domain and `DISABLE_TLS` carry over only when replacing,
unless given. The old file stays in `/etc/dock/config.from-backup.toml` for
reference. Without `NODE_LISTEN`, nodes are taken on this server's
Tailscale address with the old port, if the old control plane took any.

## The old server becomes a node

1. **New server:** install Docker, join the tailnet and copy the release
   over, as in [Install](install.md). Don't run `install.sh` yet.
2. **Old server:** stop the daemon and take the last backup. `--move` needs
   the daemon stopped, so nothing changes after the backup, then retires
   this control plane: `dock serve` refuses to start here again. Apps,
   Caddy and the tunnel keep serving; nodes keep their apps running while
   they have no control plane.

   ```sh
   sudo systemctl stop dock
   sudo dock admin backup --move --include-registry -o /root/dock-move.tar.gz
   sudo systemctl disable dock
   ```

   Leave out `--include-registry` without a registry, or with its images
   [in a bucket](registry.md#images-in-object-storage).
3. **Copy the archive** over SSH only, keeping it owner-only:

   ```sh
   ssh old 'sudo cat /root/dock-move.tar.gz' | ssh new 'sudo sh -c "umask 077; cat > /root/dock-move.tar.gz"'
   ```

4. **New server:** install from it. Nodes need an address here, and the old
   server joins as one:

   ```sh
   sudo DOCK_BINARY=./dock NODE_LISTEN="$(tailscale ip -4):7443" \
     ./deploy/install.sh --restore /root/dock-move.tar.gz --old-server-becomes-node
   ```

   Add `PUBLIC_IP`, `BASE_DOMAIN` or `CLOUDFLARE_TUNNEL_TOKEN` as for a new
   install. The old server's environments stay placed on it; this server
   registers as a new server that accepts both kinds of environment.
5. **Laptops and CI:** the API moved, the tokens didn't. Log in again at
   the new address and check:

   ```sh
   dock login http://100.64.0.20:7070
   dock server list            # the old server: revoked (waiting to join); this one: online
   ```

6. **The old server joins.** Add it under its old name (the command wants
   a kind, but a server joining again keeps the kinds and builder setting
   it had), then run the printed command on it:

   ```sh
   dock server add dock-lab --non-production
   # on the old server (paste the token, Enter):
   read -rs NODE_JOIN_TOKEN && export NODE_JOIN_TOKEN
   sudo --preserve-env=NODE_JOIN_TOKEN DOCK_BINARY=./dock ./deploy/install.sh --node
   ```

   `install.sh` sees the retired control plane: it removes `dock.service`
   and the `dock-registry` container, moves the old data dir to
   `/var/lib/dock-retired-<time>`, and joins. The containers already there
   are taken over as they are: no app restarts. Its Cloudflare Tunnel, if
   it has one, stays as it is.
7. **Other nodes:** point each at the new address; they reconnect within
   30 seconds, no restart or new join:

   ```sh
   sudo dock node set-control-plane 100.64.0.20:7443
   ```

8. **Settle:** decide which kinds go where (`dock server update`), move
   DNS for anything that pointed at the old server itself (the
   `[hooks] public_host`, the UI's name), and check `dock backup status`.
   Then delete `/var/lib/dock-retired-*` on the old server and every copy
   of the archive: they hold every secret.

## Onto a node

A node can take over the control plane it belongs to, with its apps
running: when it is the server that stays, or one server is left. Do the
steps above with these differences:

- Step 1 needs nothing: Docker and Dock are there. The node must be on the
  old control plane's release or a newer one.
- Step 4 is `install.sh --restore ARCHIVE` on the node. It checks that
  the backup knows the node, stops `dock node`, and starts the control plane in its
  place. The node keeps its name, settings, address, ingress and
  environments; its containers aren't touched. `NODE_LISTEN` is only
  needed when the old control plane took nodes on one address, not on
  every interface.
- The old server waits to join either way: `--old-server-becomes-node` is
  implied. Join it again (step 6), or, with its environments moved away
  first (`dock server drain`), remove it: `dock server remove <name>`.
  While it waits, it doesn't forward requests for the environments that
  moved off it, so point DNS that still names it at the new server first.

The archive is first restored in a temporary directory on the node,
which needs room for it twice: one that can't be restored is refused
with the node running. If the restore fails after that, install.sh
starts the node again as it was: fix the cause and run it again. Ctrl-C
waits for the step at hand once the node has stopped; over SSH, run it
in tmux. Once the control plane is restored, a run that stops is
finished with `install.sh` without `--restore`.

## The new server replaces the old one

As above, with these differences:

- Step 2 only if the old server still runs; otherwise see
  [The server is gone](recover.md), which fetches the latest
  control plane backup from the bucket and restores the volumes too. Never
  start the old server's dock again: wipe it, or run `sudo dock admin
  backup --move` on it first thing.
- Step 4 without `--old-server-becomes-node` (and `NODE_LISTEN` only if
  there are nodes).
- Step 6 is replaced by bringing the apps back. `dock status` shows the
  services of the old server stopped, with a drift note. Redeploy them
  (`dock deploy`, or Deploy in the UI). Don't redeploy a database to get
  its data back: its volume here is new and empty. Restore its latest
  backup into a new service (`dock backup restore`, [databases](restore.md#restore))
  and point references at it.
- DNS: point app domains, the wildcard of the base domain and the hooks
  host at the new public IP. Certificates are issued again on demand.

## With a Cloudflare Tunnel

The node link never goes through Cloudflare: nodes dial the control
plane's node port directly, over Tailscale first and its public address
otherwise ([add a server](servers.md#add-a-server)), wherever its apps are served.

| Old server | New server | What to do |
|---|---|---|
| Tunnel, becomes a node | Anything | Nothing for the tunnel: the old server keeps it and serves its apps as before. The new server gets its own ingress and base domain |
| Tunnel, replaced | Tunnel | Use the same tunnel: pass its token as `CLOUDFLARE_TUNNEL_TOKEN` in step 4 (from the old `/etc/dock/cloudflared.env` or the dashboard). Stop the old connector first (`sudo systemctl disable --now dock-cloudflared`), or Cloudflare splits traffic between both. DNS stays as it is |
| Tunnel, replaced | Direct | `install.sh` warns. Replace the tunnel CNAMEs (`*.<zone>` and custom domains) with A records for the new public IP, and delete the tunnel |
| Direct, replaced | Tunnel | Set up the tunnel as in [Cloudflare Tunnel](network.md#cloudflare-tunnel) and pass its token; point DNS at it |

## If something goes wrong

- `install.sh --restore` fails before dock starts: fix the cause and run
  the same command again; a restore cut short leaves no database behind.
- To call off a move before restoring anywhere: on the old server, delete
  `/var/lib/dock/MOVED` and `sudo systemctl enable --now dock`. Nodes and
  apps pick up where they were.
- A node logs `control plane key ... does not match the pinned`: the
  address reaches a different control plane (a fresh install rather than a
  restore). Point it at the restored one.
