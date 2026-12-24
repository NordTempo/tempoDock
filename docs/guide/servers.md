# Servers and nodes

The server `install.sh` sets up is the first server. It accepts both kinds
of environment, production and non-production, so a single-server install
needs no setup. More servers [join as nodes](#add-a-server); then an admin
decides which kinds go where:

```sh
dock server list                                       # status, version, accepted kinds, builds, memory used
dock server update vps --no-non-production              # production only from now on
dock server update homelab --non-production --no-production
dock server update vps-2 --disable-placement            # nothing new lands here
dock server show homelab                                # what's placed there, current CPU, memory, disk
```

An environment's kind comes from its name (`production` is production, and
so is a name the organization already runs production under; everything
else is non-production) unless `dock environment create --kind`
says otherwise, and never changes. A project keeps all its environments of
one kind on one server: the first one picks the online server accepting the
kind that uses the smallest share of its memory, and later ones follow it.
What a server uses is the most it used in the past week, and a service
younger than that counts with its memory limit. Dock keeps a fifth of each
server's memory free: past that, new environments go to a server with more
room when there is one, and moves and drains to it are refused. Turning a kind off on a server only
stops new placements; environments already there stay.

To say where an environment runs, name its servers in the
[organization's environments](#which-servers-an-environment-runs-on). An
operator can also name the server when creating or cloning one environment
(the New environment dialog's Server, or `--server`), which puts
that one environment there (and its kind's later ones, if the project
has no server for the kind yet). The server has to accept the kind, be
online and not be disabled for placement, unless it is the project's
server for the kind anyway:

```sh
dock org environment set load-test --any-server       # the organization's environments, below
dock environment create load-test --server homelab-2
dock environment clone production staging --server homelab-2
```

When no server can take an environment, creating it fails and names the
servers that accept the kind and why each is out (offline or disabled).

### Which servers an environment runs on

An organization defines the environments its projects can have, and can
name the servers each of them runs on. It starts with `production` and
the previews of pull requests; a name it doesn't have is refused. An
operator creating an organization can add more and choose the servers
right there, when there are several servers open to every organization.
Its admins see the servers it may use (their names, and whether they are
online), and choose among them in the organization's settings, under
Environments, or from the CLI:

```sh
dock org environment list
dock org environment set production --server tools-1
dock org environment set staging --server lab-1 --server lab-2
dock org environment set previews --any-server        # previews of pull requests
```

New environments with that name then go only to those servers: where the
project already runs, or else to the one using the smallest share of its
memory. The servers still have to accept the environment's kind and take new
placements. When none of them can, creating it is refused. Environments
that exist stay where they are until someone moves them. A move or a drain
takes an environment only to one of its servers. An environment on any
server is placed by its kind as above. A server an operator names for a
new environment comes before the list.

Projects could be pinned to a server before. Those pins still say where a
project's new environments of a kind go, until an operator ends them in
the project's settings or with `dock project unpin shop --kind production`,
or moves such an environment to another server.

Every organization may use every server until an operator says which may,
on the server's page under Organizations or from the CLI:

```sh
dock server update tools-1 --allow-org tools          # only this one; repeat it for more
dock server update tools-1 --allow-every-org
```

An organization that no longer may use a server keeps what it runs there,
but its environments no longer list it, its projects' pins to it end, and
nothing new of the organization's goes or moves there. A move already
running finishes.

## How full a server is

The console's Servers page and `dock server list` show the memory each
server uses now. The console marks a server amber while its memory alert
is open: over 90% for five minutes, unless you changed `[alerts]`
`memory_warning_percent` and `memory_minutes`.

A service's memory limit is the most it may use, and nothing is set aside
for it. So the limits on a server can add up to more than it has, which is
fine while most services use far less. If too many grow at once, the
server runs out and services get killed. `dock server show` and Memory on
the server's page show what the limits of its running services add up to.

## Moving environments and draining a server

An environment moves to another server with its volumes, snapshots and
domains, without downtime: see [moving an
environment](environments.md#move-an-environment-to-another-server). To
empty a server for maintenance or before removing it, drain it:

```sh
dock server drain hetzner-1 --dry-run                 # the plan: each environment and its target
dock server drain hetzner-1 --to shop/staging=hetzner-2 --yes
dock server drain hetzner-1 --status                  # progress and the server's forwards
```

A drain moves the server's environments (or one kind's, `--kind`) one at a
time and stops the server taking new ones. Each goes to another server its
organization runs it on: one the project already runs on, or else the one
using the smallest share of its memory. `--to` picks one of them, for one
environment or for all of a project's (`--to shop=hetzner-2`). An
environment without another server is a problem in the plan, and an admin
of its organization has to add one first. Environments that share a database
go together, to one server with room for all of them that the organization
runs each of them on. A `--to` for one of them counts for all: one that names
an environment before one that names a project, and of those the last. A
failed move pauses the drain: `--resume` tries again, `--resume --skip` leaves
that environment, and those that share its database, where they are, and
`--cancel` stops after the move that runs. Drains are for operators.

Upgrading from a version with server roles keeps every environment where it
is. A production-role server accepts production, a non-production one
non-production; a lone server accepts both. Each project's placement per
kind is taken from its environments; a project whose environments of one
kind were already spread over servers keeps them there, and new ones follow
the most recently created.

## Every container on a server

Every container Docker has on a server, not only Dock's: your services',
Dock's own (BuildKit, the registry, jobs), and anything else running on
the machine, with its image, status, published ports, CPU and memory.
The server's page shows them in three groups (services, Dock's own, the
rest), kept current while the section is open.

```sh
dock server containers homelab
dock server container logs homelab plex -f
dock server container stop homelab plex
dock server container rm homelab plex
```

Containers Dock didn't start can be stopped, started, restarted and
removed from Dock, and their logs read, on a server whose root shell is on
(below), by the same people who may open it: an operator signed in to
the console or with `dock login --platform`, never a token. Remove takes
a stopped container only and leaves its volumes. Your services' and
Dock's own containers aren't touched from here. Every action is in the
platform's audit log as `server.container.<action>`.

## A root shell on a server

An operator can open a root shell on a server without SSH, over the same
link Dock already uses. In the console, turn it on in the server's
Shell section, then press Shell in the server's bar: the terminal gets its
own page, which you can keep open in a second tab. From the CLI:

```sh
dock server update homelab --shell   # every server starts with it off
dock server shell homelab
dock server update homelab --no-shell
```

The shell is the server's own (bash where it has one), as root, in
`/root`, outside the sandbox the dock service runs in. It needs a
person: an operator signed in to the console, or with a platform login
(`dock login --platform`), never a token, so an agent can't open one.
The console asks you to confirm who you are first when you signed in more
than 15 minutes ago. Every session is in
the platform's audit log as `server.shell`; what it shows isn't kept.
It ends when the shell exits, when you leave, when shells are turned off
on the server or your access changes, and after 24 hours, and ending it
stops what it started, except what it handed to systemd.

## Add a server

A node runs apps and builds for the control plane: Docker, Caddy, BuildKit
and `dock node`, but no API, UI or database. It dials out to the control
plane over TLS with pinned keys,
so it works behind NAT and needs no inbound ports. Images travel over the
same link, so nodes need nothing else.

A node reaches the control plane over whatever works: it tries the
control plane's Tailscale address first, then its public address. The
link pins keys on both sides, so the public path is as safe; Tailscale
only keeps port 7443 off the internet. The server page shows which path
each node uses ("connected 3h ago via Tailscale").

1. **Control plane, once:** a new control plane takes nodes on port 7443
   of every interface (`[node] listen = ":7443"`). Allow 7443/tcp in a
   cloud firewall in front of it for nodes off its tailnet, and run the
   [registry](registry.md) so images can move between servers. To keep the
   port on Tailscale only, set `NODE_LISTEN="$(tailscale ip -4):7443"`
   instead.

   ```sh
   sudo REGISTRY=1 DOCK_BINARY=./dock ./deploy/install.sh
   ```

2. **Anywhere you're logged in as an admin:** add the server. Choose the
   environment kinds it takes (`--production`, `--non-production` or both)
   and `--builder` if it builds images. It prints a join token, valid for an
   hour and usable once, inside the exact command for step 3. The token is
   not shown again; `dock server list` shows the server as `joining` until
   it connects.

   ```sh
   dock server add homelab --non-production --builder
   ```

3. **The new server:** run the printed command. On a bare Debian or
   Ubuntu server it does everything: it checks that the server reaches the
   control plane (and stops there, with nothing installed, if it doesn't),
   downloads the control plane's release, checks it against its signed
   SHA256SUMS, installs Docker when it is missing, and joins. Add
   `CLOUDFLARE_TUNNEL_TOKEN` (and `BASE_DOMAIN`) for a
   [tunnel](network.md#cloudflare-tunnel) server.

   ```sh
   export NODE_JOIN_TOKEN=dockjoin1_... && curl -fsSL https://dock.nordtempo.com/install.sh | sudo --preserve-env=NODE_JOIN_TOKEN DOCK_VERSION=v0.72.0 bash -s -- --yes
   ```

   The token goes through sudo's environment, so other users of the server
   can't see it in the process list. To keep it out of the shell's history
   too, read it instead (paste the token, Enter) and run the rest:

   ```sh
   read -rs NODE_JOIN_TOKEN && export NODE_JOIN_TOKEN
   curl -fsSL https://dock.nordtempo.com/install.sh | sudo --preserve-env=NODE_JOIN_TOKEN DOCK_VERSION=v0.72.0 bash -s -- --yes
   ```

   To install from a copy of the control plane's release instead (a build
   of your own, say), copy the `dock` binary and `deploy/` over (as in
   [Install](install.md)) and, with Docker installed, run the command below.
   It still downloads Caddy from github.com unless `/usr/local/bin/caddy`
   already is the release's version.

   ```sh
   read -rs NODE_JOIN_TOKEN && export NODE_JOIN_TOKEN
   sudo --preserve-env=NODE_JOIN_TOKEN DOCK_BINARY=./dock ./deploy/install.sh --node
   ```

   The script installs the same binaries, Caddy and app firewall as on the
   control plane, runs `dock node join` once (it creates the node's key in
   `/var/lib/dock/node.key`, pins the control plane's in
   `/var/lib/dock/node.toml` and prints the server's name), then starts
   `dock-node.service`. The node reports its ingress mode, public IP or
   tunnel hostname, Docker version and memory every time it connects.

4. **Check** that it's online. A `BASE_DOMAIN` given to the node's
   install becomes its base domain for generated hostnames when it joins;
   otherwise set one (this also changes it later):

   ```sh
   dock server list
   dock server update homelab --base-domain example-apps.dev
   ```

   A builder builds images for the kinds it accepts. Once it has joined,
   it can take production's builds off the control plane too:
   let it build production (`dock builder update homelab --builds all`,
   or the Builders page in the console). Production builds get production's
   variables, so only do that for a server you trust with them. The
   control plane then builds only while no other builder is online.

   What a builder scans for vulnerabilities is its own setting: each
   scanner keeps a database of a few GB. To build production on the
   control plane but scan everything on the homelab:

   ```sh
   dock builder update homelab --builds non-production,previews --scans all
   dock builder update <control plane> --scans none
   dock server prune <control plane>   # removes its database
   ```

   The control plane scans only kinds no other server scans.

The node daemon serves the control plane's registry on its own
`127.0.0.1:5000` (over the link) and answers Caddy's certificate checks
from the routes it last applied, so certificates keep issuing while the
control plane is unreachable. Stopping or upgrading it never stops apps.

| Command | What it does |
|---|---|
| `dock server revoke homelab` | Forgets its key and drops the link. It stays out until it joins again; its apps keep running, but nothing deploys there. Archiving a project there leaves its containers running; remove them on that machine |
| `dock server rotate-key homelab` | The online node switches to a new key |
| `dock server remove homelab` | Only once no live project uses it; archive projects first. Archived projects' environments move to the control plane's server. Containers a revoked or offline server still runs stay there; remove them by hand |

Nodes are updated with the control plane, over their link
([Upgrading](upgrading.md)). By hand, upgrade a node like the control
plane: re-run `install.sh` with the new binary; no token needed. Upgrade
the control plane first. To re-join (after
`dock server revoke`, or once the control plane's key changed), get a new
token with `dock server add` and re-run with it as `NODE_JOIN_TOKEN`. Node
logs: `journalctl -u dock-node`.

What to expect, measured on two LAN machines (control plane building,
node non-production only, plain HTTP): joining takes about 20 ms; a source
deploy to the node (build on the control plane, push, pull by digest over
the link, health check) 5 s with a warm build cache. Upgrading the control plane drops node links for about a
second. A stopped node turns `offline` at once, deploys to it fail
immediately with `server_offline`, and its apps keep serving. While a
server can't be reached its services' state is unknown, not failed:
`dock status` shows what it last reported. While the control plane
updates a node it says the server is updating, and holds the offline
alert for up to 6 minutes; a node still away after that is reported
offline as usual.
