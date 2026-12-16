# Install a server

The first server runs everything: the `dock` daemon (API, UI, deploys),
Caddy (public traffic and TLS), and BuildKit (builds). Apps run as Docker
containers and keep running when the daemon is stopped or upgraded. More
servers can [join as nodes](servers.md#add-a-server) later; the first one stays the
control plane.

Upgrading, the registry, tunnels and moving or recovering a server have
their own pages: [Upgrading Dock](upgrading.md), [Registry](registry.md),
[Network and tunnels](network.md), [Move the control plane](move-control-plane.md)
and [Recover a lost server](recover.md).

## Requirements

| What | Needed |
|---|---|
| OS | Linux with systemd, `amd64` or `arm64`. Tested on every change: Debian 12 and 13, Ubuntu 22.04 and 24.04 (`e2e/fresh-install.sh`) |
| Docker | Docker Engine 28 or newer with its default iptables firewall backend. On Debian and Ubuntu, `install.sh` installs it when missing and starts it when stopped. Older versions expose ports published on 127.0.0.1 to the LAN; the script warns |
| Tools | `curl` (downloads, detects the public IP), `iptables` (the app firewall; installed with Docker on Debian and Ubuntu), OpenSSL 3 for the signature check |
| Access | root (`sudo`) |
| Size | 2 vCPU / 4 GB is comfortable. Idle platform is about 490 MB including Docker, Caddy and BuildKit ([measured](../measurements.md#m0-spike-2026-10)). Builds are capped at 2 GB by default |
| Ports | 80/tcp, 443/tcp and 443/udp public. The API port (7070) private: Dock goes public only through Caddy, at its [public address](network.md#public-address). No app ports on a [Cloudflare Tunnel](network.md#cloudflare-tunnel) server. The control plane's node port (7443) for [nodes](servers.md#add-a-server) off its Tailscale network, tunnel or not: the node link doesn't go through a tunnel |
| cgroups | cgroup v2 (the default on current distributions) for per-service statistics. Docker's systemd and cgroupfs drivers both work |
| Optional | Tailscale, so the API listens on the tailnet by default. Recommended for every server once there's more than one |

## Install

On the server, as a user who can `sudo`:

```sh
curl -fsSL https://dock.nordtempo.com/install.sh | sudo bash
```

That address serves a small script, the same on every release
([`site/public/install.sh`](../../site/public/install.sh)). It finds the
latest release, refuses one older than the release it was written for,
checks the release's `SHA256SUMS` against its signature, and runs the
release's `install.sh` only when the script matches its line in
`SHA256SUMS`, with your options and variables as they are. `cli.sh` ([the CLI](cli.md))
does the same for `install-cli.sh`.

dock.nordtempo.com counts requests for `install.sh` and `cli.sh` as
downloads: the day, the country and a hash of the address that changes
daily. The address itself isn't kept. When a new install of a published
release finishes, the script fetches `dock.nordtempo.com/installed/server`
(`node`, or `cli` for the CLI) once, counted the same way; nothing else
is sent. `DO_NOT_TRACK=1` leaves it out:
`curl -fsSL https://dock.nordtempo.com/install.sh | sudo DO_NOT_TRACK=1 bash`.

`install.sh` then downloads the release's
install tarball (`deploy/`: the script and the systemd units) and the
`dock-linux-<arch>` binary, checks both against the release's
`SHA256SUMS` and that file's signature, and runs. Piped like
this the signature check is required: it needs OpenSSL 3, which Debian 12,
Ubuntu 22.04 and later have (`DOCK_REQUIRE_SIGNATURE=0` accepts
`SHA256SUMS` alone). A download cut short runs nothing: the whole script is
one function, called on its last line. Everything it needs from GitHub
(the release, Caddy) is downloaded and checked before anything of Dock's
on the server changes, so a download that fails leaves the server as it
was: run it again. The release itself comes through GitHub's API, which
allows 60 requests an hour per address without a token (an install takes
five); behind a shared address, set `GITHUB_TOKEN`.

On Debian and Ubuntu it installs what's missing: Docker Engine (from
Docker's own apt repository, as [docs.docker.com](https://docs.docker.com/engine/install/)
does it) and `iptables`. It asks first; `--yes` doesn't. Elsewhere it
says what to install. On a new install with a terminal it also asks for
your email, the console login (`DOCK_ADMIN_EMAIL`, default
`admin@localhost`), and an optional domain for apps' generated hostnames
(`BASE_DOMAIN`). Options go after `bash -s --`, variables after `sudo`:

```sh
curl -fsSL https://dock.nordtempo.com/install.sh | sudo DOCK_ADMIN_EMAIL=you@example.com bash -s -- --yes
```

It ends with what to do next:

```
  Console   http://localhost:7070
            The console listens on this server only. On your laptop, open a tunnel first:
            ssh -L 7070:127.0.0.1:7070 you@203.0.113.7
  Sign in   you@example.com with password … (shown once)
  CLI       curl -fsSL https://dock.nordtempo.com/cli.sh | sh -s -- http://localhost:7070
            installs dock on your laptop (macOS, Linux or WSL) and signs it in
  Apps      get hostnames under apps.example.com; it needs DNS: *.apps.example.com  A  203.0.113.7
```

The tunnel line names the address you reached the server on when you
installed over SSH from your own network or tailnet. Behind a home router
with no SSH session, it prints two lines: the public address from the
internet, and the server's own address from your network.

The console and API listen on loopback, or on the Tailscale address when
the server has one ([Network access](network.md)); to reach Dock
from anywhere without a tunnel, give it a [public address](network.md#public-address).
The user you sign in as is the platform's operator and the admin of its
first organization. The output also has an operator token, `admin token:
dock_…`, shown once: keep it for scripts and for creating agent tokens.
It is both the first organization's admin token and the platform's; split
it in Console › Tokens (`dock platform token split`) once you have other
credentials. Operators run the platform: servers, backups and user
accounts, with a platform login (`dock login --platform`) beside their org
login; an organization's admins manage its projects, members' roles and
tokens (see [organizations](organizations.md)).

A given release: `DOCK_VERSION=<version>` after `sudo` installs that
version, and so does its own `releases/download/<version>/install.sh`. Running the script again is safe ([What it installs](#what-it-installs)).

### By hand

The same from files you copy over yourself: a release's
`dock-linux-<arch>` and `dock-install-<version>.tar.gz`, checked against
its `SHA256SUMS` (and that file's signature, see
[Verifying a release](../../SECURITY.md#verifying-a-release)):

```sh
v=v0.56.0
mkdir dock-$v && cd dock-$v
for f in dock-linux-amd64 "dock-install-$v.tar.gz" SHA256SUMS; do
  curl -fsSLO "https://github.com/NordTempo/tempoDock/releases/download/$v/$f"
done
grep -E " (dock-linux-amd64|dock-install-$v.tar.gz)\$" SHA256SUMS | sha256sum -c   # shasum -a 256 -c on a Mac
chmod +x dock-linux-amd64
scp -r ../dock-$v server:/tmp/
ssh server "cd /tmp/dock-$v && tar -xzf dock-install-$v.tar.gz && sudo DOCK_BINARY=./dock-linux-amd64 ./deploy/install.sh"
```

Without `DOCK_BINARY`, the tarball's `install.sh` downloads the binary of
its own version (or `DOCK_VERSION`), checked as above. From source
instead: `make web && GOOS=linux GOARCH=amd64 make build` builds
`bin/dock`; copy it and `deploy/` over and pass `DOCK_BINARY=./dock`. The
examples below say `DOCK_BINARY=./dock`; use whichever binary you have.

### install.sh options

`--yes` installs missing prerequisites without asking and asks nothing
else (no terminal is a no). `--uninstall` and `--purge`: see
[Uninstalling](#uninstalling). `--node` installs a [node](servers.md#add-a-server) instead of a control plane.
`--restore ARCHIVE` (with `--old-server-becomes-node`) installs a control
plane from a backup: see [Moving the control plane](move-control-plane.md).
`--restore-from-bucket` fetches that backup from backup storage first (a
bucket, SFTP server or WebDAV folder),
for a server that is lost: see [The server is gone](recover.md).
The rest are environment variables. `PUBLIC_IP`, `LISTEN`, `BASE_DOMAIN` and
`DISABLE_TLS` are only used when `/etc/dock/config.toml` doesn't exist yet;
the others also change an existing config, touching only their own keys.

| Variable | Default | Meaning |
|---|---|---|
| `DOCK_BINARY` | download | Path to a `dock` binary: a release's `dock-linux-<arch>`, or `bin/dock` from `make build` |
| `DOCK_VERSION` | the tarball's version, else the latest release | Without `DOCK_BINARY`: the release to download `dock-linux-<arch>` from, checked against its signed `SHA256SUMS`. A release from before v0.56.0, which has no signature, is taken on its `SHA256SUMS` alone only when named here |
| `DOCK_REQUIRE_SIGNATURE` | empty; `1` when piped | `1`: fail that download without a signature checked on this machine: a release from before v0.56.0, or no OpenSSL 3 here. `0` accepts `SHA256SUMS` alone when piped (for a release before v0.56.0, with `DOCK_VERSION`) |
| `DOCK_ADMIN_EMAIL` | asked, else `admin@localhost` | The first admin's email, the console login. Only when the first admin is created |
| `DOCK_YES` | empty | `1` is `--yes` |
| `DOCK_RELEASE_DIR` | empty | Take the release from this directory instead of GitHub: its `dock-install-<version>.tar.gz`, `dock-linux-<arch>`, `SHA256SUMS` and `SHA256SUMS.sig`, as `make release-local` builds them |
| `DOCK_TRUSTED_KEYS` | empty | More release keys to trust, base64 Ed25519, space separated, as `[updates] trusted_keys`: for builds you sign yourself |
| `GITHUB_TOKEN` | empty | For that download, only from a private repository: a token that can read its releases (pass it with `sudo --preserve-env=GITHUB_TOKEN`) |
| `CADDY_VERSION`, `CADDY_SHA256` | `2.11.7`, pinned | Caddy release to download from GitHub, checked against a SHA-256 the script holds; another release needs the SHA-256 of its `caddy_<version>_linux_<arch>.tar.gz` |
| `PUBLIC_IP` | auto (`api.ipify.org`), empty on tunnel servers | Address users point DNS at → `public_ip`. Only an address is taken, from you or from the lookup |
| `LISTEN` | Tailscale IPv4`:7070`, else `127.0.0.1:7070` | API and UI address → `listen`. Control plane only |
| `BASE_DOMAIN` | asked, else empty | Base for generated hostnames → `base_domain`. Needs a wildcard DNS record. Later: `dock server update <server> --base-domain <domain>` |
| `DISABLE_TLS` | `false` | `true` serves plain HTTP only → `[caddy] disable_tls`. For LAN/Tailscale-only setups. Ignored on tunnel servers |
| `CLOUDFLARE_TUNNEL_TOKEN` | empty | Serve public traffic through a [Cloudflare Tunnel](network.md#cloudflare-tunnel): installs `cloudflared` and `dock-cloudflared.service`, sets `[ingress]` |
| `CLOUDFLARED_VERSION`, `CLOUDFLARED_SHA256` | `2026.10.3`, pinned | Another `cloudflared` release and the SHA-256 of `cloudflared-linux-<arch>` from its release notes |
| `INGRESS` | `direct` | `cloudflare_tunnel` without a token: tunnel mode, with the tunnel made and run by Dock ([Tunnels managed by Dock](network.md#tunnels-managed-by-dock)); `dock server add --tunnel` prints it. Once Dock runs a tunnel this script installed, a re-run removes `dock-cloudflared.service` |
| `NODE_LISTEN` | `:7443` on a new control plane | Accept nodes on this address → `[node] listen`: `:7443` every interface, `100.64.0.10:7443` Tailscale only, empty no nodes. Control plane only |
| `REGISTRY` | empty | `1` runs the [image registry](registry.md) → `[registry] enabled`. Control plane only |
| `REGISTRY_NAME` | `dock-registry` with `REGISTRY=1` | The registry's name in its tokens → `[registry] public_name` |
| `REGISTRY_LISTEN` | `127.0.0.1:5000` | Host address the registry container is published on → `[registry] listen` |
| `REGISTRY_STORAGE` | asked, else `local` | Where a new registry keeps its images: `local` (this server's disk) or `s3` (a bucket, see [Images in object storage](registry.md#images-in-object-storage)). Asked when install.sh turns the registry on and there is a terminal |
| `REGISTRY_S3_ENDPOINT`, `REGISTRY_S3_REGION`, `REGISTRY_S3_BUCKET` | empty | With `s3`: the store's base URL (`https://fsn1.your-objectstorage.com`, no bucket), its region (empty signs as `us-east-1`) and the bucket |
| `REGISTRY_S3_ACCESS_KEY_ID`, `REGISTRY_S3_SECRET_ACCESS_KEY` | empty | With `s3`: the keys, passed to dock on stdin |
| `REGISTRY_S3_PATH_STYLE` | `true` | `false` puts the bucket in the host name instead of the path |
| `REGISTRY_S3_NAME` | the bucket's name | The storage connection's name in dock |
| `NODE_JOIN_TOKEN` | empty | From `dock server add`; implies `--node`. Needed on the first run, and to re-join |

### What it installs

| Thing | Where |
|---|---|
| `dock` binary | `/usr/local/bin/dock` |
| Caddy binary | `/usr/local/bin/caddy`, checked against the release's published SHA-512 checksums (skipped if the right version is already there) |
| System users | `dock` runs the daemon, `dock-caddy` runs Caddy. Neither has a login shell or is in the `docker` group itself |
| Daemon config | `/etc/dock/config.toml` (root:dock, 0640). Written once; later runs only change the keys their options set, and only after the new binary accepts the result |
| Caddy bootstrap config | `/etc/dock/caddy.json` (regenerated on every run) |
| Daemon unit | `dock.service`: `dock serve --config /etc/dock/config.toml` as `dock`, with the `docker` and `dock-caddy` groups for this process only. `MemoryMax=768M` (sized for builds), `GOMEMLIMIT=64MiB` |
| Node unit (nodes only, instead of `dock.service`) | `dock-node.service`: `dock node --config /etc/dock/config.toml`, same user, groups and limits. No API, UI or SQLite |
| Tunnel unit (tunnel servers only) | `dock-cloudflared.service`: `cloudflared tunnel run` as a throwaway user with no capabilities; the token is in `/etc/dock/cloudflared.env` (root, 0600). `cloudflared` binary in `/usr/local/bin`, checked against a pinned SHA-256 |
| Registry (control plane, `REGISTRY=1`) | `dock-registry` container, `registry:3.1.2` pinned by digest, Docker restart policy `unless-stopped`. See [Registry](registry.md) |
| Proxy unit | `dock-caddy.service`: `caddy run --resume` as `dock-caddy`, only binds 80/443. No Docker access |
| Firewall unit | `dock-firewall.service`: runs `dock admin firewall apply` as root whenever Docker starts. See [App firewall](network.md#app-firewall) |
| Updater units | `dock-update.path` starts `dock-update.service` (`dock admin update`, root) when the daemon asks for an update in `/var/lib/dock/update`. See [Upgrading](upgrading.md) |
| Daemon data | `/var/lib/dock` (0700): `dock.db`, `secret.key`, `link.key` (what nodes trust), `registry.key`, `builds/`, `uploads/`, `update/` (staged releases) |
| Updater data | `/var/lib/dock-update` (root, 0700): the release being applied, the binary and units it replaced, and the backup taken before the last update |
| Caddy data | `/var/lib/dock-caddy`: certificates and the last loaded config |
| Upstream files | `/var/lib/dock-upstreams` (dock:dock-caddy, 2750): one file per service with its container's address, which Caddy reads per request; dock writes it again on start |
| Caddy admin socket | `/run/dock-caddy/admin.sock` (dock-caddy:dock-caddy, 0660: only the daemon can change routing) |
| Kernel setting | `/etc/sysctl.d/90-dock.conf`: `net.ipv4.tcp_migrate_req = 1`, so Caddy reloads hand queued connections over instead of resetting them |
| BuildKit image | `moby/buildkit:v0.34.1`, pinned by digest, pulled now; the `dock-buildkit` container is created before the first build |

Re-running the script is safe: config and data are kept, binaries and units
are replaced, and no second admin is created. A server installed with
`--node` is upgraded as a node without the flag; the script refuses to turn
a control plane into a node or back.

### Uninstalling

```sh
curl -fsSL https://dock.nordtempo.com/install.sh | sudo bash -s -- --uninstall
```

removes Dock's services, binaries (`dock`, Caddy, `cloudflared`), kernel
setting and app firewall, and every container Dock made, the apps'
included: nothing would route to them without Caddy. Its data stays:
`/etc/dock`, `/var/lib/dock` (the database and secrets) and the apps'
volumes, so installing again brings the projects back, ready to
redeploy. `--uninstall --purge` removes those too, with Dock's networks
and system users. Docker stays either way. On a node, remove the server
on the control plane first (`dock server remove`).
