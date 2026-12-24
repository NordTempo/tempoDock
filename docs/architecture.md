# Architecture

## Overview

```
 laptop / agent / CI                    server (VPS)
┌──────────────┐               ┌───────────────────────────────────────┐
│ dock CLI,    │──HTTPS+token─▶│ dock serve (one Go binary)             │
│ MCP client   │               │  ├─ HTTP API (OpenAPI) + SSE, /mcp     │
└──────────────┘               │  ├─ embedded web UI and console        │
┌──────────────┐               │  ├─ core: deploys, releases, rules     │
│   browser    │──────────────▶│  ├─ SQLite (state, audit log)          │
└──────────────┘               │  └─ node runtime                       │
                               │      ├─ Docker SDK ──▶ Docker Engine    │
                               │      ├─ BuildKit (capped container)    │
                               │      └─ Caddy config (socket) ─▶ Caddy  │
                               └───────────────────────────────────────┘
```

- The daemon is the only thing that talks to Docker, BuildKit and Caddy.
- The CLI, the UI and the MCP endpoint only talk to core through the API.
- Agents use the CLI, the API or MCP with a scoped token.
- This shows a single server. With more servers, the others run only a
  node runtime (`dock node`). See [Servers](#servers).

## Two halves inside one binary

The code is split into a **control plane** (API, core logic, SQLite) and a
**node runtime** (Docker, builds, proxy) behind the `node.Runtime`
interface. On the control plane's own server the interface is a plain
function call; for other servers it's a client that sends the same calls
over the node link.

This keeps the core testable with a fake runtime (`internal/node/fake`,
also behind `make dev`), makes remote servers a transport detail, and is
where a hosted control plane would split later.

## Tenancy: organizations and operators

- **Organizations** own projects, API tokens, org variables
  (`${{org.KEY}}`), groups and grants (data access among them), alert channels, Cloudflare
  connections, registry credentials, GitHub installations and the audit
  log. A user is a member of one or more with a role (`read`, `deploy`,
  `admin`); an API token belongs to one org.
- Every core call acts in one org, named by the API's `org` parameter (a
  token's own, or a user's only one, when left out). Lookups by name only
  find that org's, and live events are filtered by org (`canSee`).
- **Operators** (`users.operator`, `tokens.operator`) run the platform:
  servers, placement, the registry, storage connections, backups,
  updates, the public address, sign-in (passwords, SSO providers, the
  two-factor policy), accounts and platform alerts. They administer every
  org without being a member; such actions go into both audit logs.
- The **platform console** (`/console` in the UI) is the operators' area.
  Accounts and sign-in
  are the platform's, not an org's.

## Data model

```
User            accounts: password, passkeys/TOTP, SSO identities; operator flag
Org             members (user + role), invites, org variables, settings
Token           hashed, with scope, org, optional project/environment limits
Server          a node: accepts production and/or non-production, disabled
                for placement, total memory, version, ingress, and its
                builder settings (kinds, caps, parallel builds, scans, a
                limit to orgs or projects)
ServerStat      1-minute (24 h) and 10-minute (7 d) points per server
ServiceStat     the same per service, across releases

Project         belongs to an org
 ├─ Placement              per kind (production, non-production): the Server
 │                         its environments of that kind live on
 └─ Environment            production, staging, pr-12, ...; a kind that never
     │                     changes; lock, log drains, previews settings
     ├─ Variable           shared (environment-level), used by every service
     └─ Service            built from source or a prebuilt image
         ├─ Variable       service-level, overrides shared
         ├─ Domain         hostname → service port, TLS and verification status
         ├─ Volume         named Docker volume + mount path; snapshots, backups
         ├─ Job, Run       scheduled jobs and one-off commands
         ├─ UptimeCheck    probed from another server; the failure that would
         │                 make it down is first repeated from a second server,
         │                 when there is one and confirming is on
         └─ Release        immutable snapshot, one per deploy or config change
             └─ Event      build/deploy progress, status changes

AuditEvent      who did what, when, with which token (per org, and the platform's)
```

Around this sit alerts, error issues, access requests, analytics sites,
GitHub and Cloudflare connections and backup runs; their shapes are in
`internal/store/migrations`.

- A **Release** stores the image reference and the fully resolved config
  (variables, ports, limits, mounts, health check). Rolling back starts an old
  release exactly as it was.
- **Variable references** like `${{postgres.DATABASE_URL}}` and
  `${{org.KEY}}` are resolved when a release is created, so every release
  is self-contained. Values are sealed with AES-GCM before they reach
  SQLite, bound to their row and column.
- Settings live in the database; a repo's [dock.toml](dock-toml.md) can
  set how its code builds and runs, and wins where it does. A whole
  project's config can be exported and
  applied as a [project file](project-file.md).
- **Staged changes.** Setting variables, changing service settings and adding
  volumes or domains are staged next to the live values.
  Applying an environment's changes is one transaction that also queues
  one `config` release per affected running service, including services
  whose variables reference a changed one; it is refused while the server
  is offline, and a service already deploying keeps its own changes
  staged. Each release records the changes it carried; if it fails (or
  the daemon stops before it finishes) they are staged again, so live
  values always match the active release. A source or image deploy of a
  service takes that service's own staged changes with it (redeploying
  the services that reference a changed variable, as an apply does), and
  a failed one puts the image setting back; shared variables wait for an
  explicit apply because they affect every service.
- **Locked environments**:
  tokens can't change anything in them; what they try becomes an access
  request a person approves. The check is core's `checkEnv`. See the
  [safety model](safety-model.md#locked-environments).

## Deploy flow

A deploy is a state machine persisted in SQLite, so it survives a daemon crash.

```
queued → building → starting → health_checking → active → superseded
                         └──────────┴───────────→ failed
```

1. Client uploads source (tarball), names an image, or a push arrives from
   GitHub. Core takes the per-service lock and creates a Release in
   `queued`.
2. **building:** BuildKit build on a builder server (Dockerfile or
   Railpack), or an image pull. Build logs stream to clients and are kept
   as a file per release.
3. **starting:** the pre-deploy command, if any, runs in a one-off
   container of the new image,
   after a snapshot when asked. Then the new container starts next to the
   old one, on the environment's network, with resource limits.
4. **health_checking:** HTTP path or TCP port until it passes or times out.
   A Postgres template must also accept connections: its port is open
   while it starts up or recovers.
5. **active:** switch the Caddy route (the service's upstream file, so
   Caddy doesn't reload),
   drain the old container for 12 s and stop it (the old release becomes `superseded`). From here Docker
   runs `dock-probe` inside the container as the ongoing health check;
   core restarts the service when it keeps failing.
   **failed:** stop the new container. The old one never stopped serving.
6. Write an AuditEvent, release the lock, publish events to SSE subscribers.

If the daemon restarts mid-deploy, any release not yet `active` is marked
`failed` and its container stopped. The previous release keeps serving.
Stopping the daemon never stops app containers: in-flight deploys are
abandoned and finished by recovery on the next start, which also removes
containers of replaced releases left running. A release keeps its host port
until its container is confirmed removed.

**Stateful services** (any service with a volume, including databases) use a
recreate strategy instead: stop the old container, then start the new one,
because two processes must never share a volume.

Other ways a release starts: rollback, restart, `service start`, a config
apply, `dock environment clone --deploy` (an image by digest, no rebuild) and preview
environments, which clone a base environment per GitHub pull request and
deploy its commits.
GitHub pushes arrive through a GitHub App: the platform's, shared by every
org with installations assigned to orgs, or an org's own, whose
installations on its owner account are that org's,
or through a per-service webhook.
GitHub delivers to `/hooks/github/` on `[hooks] public_host` or Dock's
public address; Caddy routes only that path to a loopback listener.

## Servers

```text
 control plane server                      other servers
 dock serve                    ◀────────  dock node
  ├─ control plane                outbound   ├─ node runtime
  ├─ registry (127.0.0.1:5000)    link       ├─ registry proxy (127.0.0.1:5000)
  └─ node runtime                            └─ BuildKit on builders
```

- One control plane. Other servers run `dock node`, dial out to it and
  receive calls over that connection: TLS 1.3 with pinned keys, then
  HTTP/2 with the roles reversed (the node is the HTTP server, so it never
  listens). Keepalive pings after 15 s of silence; reconnects back off 1 s
  to 30 s. Nodes join with a one-time token from `dock server add`.
- An environment lives entirely on one server: its services, volumes and
  private network. See [Placement](#placement).
- Builds run only on builder servers. Images go to the registry next to
  the control plane (CNCF Distribution in a container, on local disk or a
  storage connection's bucket, reached through the daemon's storage
  gateway, which takes pushes onto local disk first);
  nodes push and pull through a proxy on their own loopback that tunnels
  over the link, so image references are the same everywhere.
- Running apps never depend on the control plane: if it is down, apps
  everywhere keep running; deploys stop. NordTempo runs production on a
  Hetzner VPS and non-production on a homelab, which production never
  depends on.
- Environments move between servers with their volumes, and a server can
  be drained, without downtime: volumes copy in passes while services
  serve, then requests are held for a few seconds for the switch; the old
  server forwards the service's port for a while.

## Placement

- Every environment is **production** or **non-production**, decided when
  it's created (`production` by name, or explicitly) and never changed.
- Servers **accept** production, non-production or both, and can be
  **disabled for placement** (nothing new lands there).
- A project keeps all its environments of one kind on **one server**,
  recorded as a placement `(project, kind) → server`. The first environment
  of a kind picks it: among online servers that accept the kind and aren't
  disabled, the one using the smallest share of its memory, then fewer
  projects. What it uses is the most it used in the past week, with
  services younger than that counted by their limit (`weighServers`). Later
  ones go elsewhere once less than a fifth of its memory is free and
  another server has more. Pins from before organizations
  said where environments run hold until an operator ends them. No eligible server: the environment isn't created and
  the error names the servers that accept the kind and why they're out.
- An organization can name the servers an environment runs on. New ones,
  moves and drains then use only those (`environmentRunsOn`), and accepting
  the kind is still required.
- Core reaches a server through `runtimeFor(server)`: the local runtime for
  the control plane's own server, the node link for others; calls to a
  server that isn't connected fail with `server_offline` (503).

## Networking

- Each (project, environment) gets its own Docker network, with addresses
  from a dedicated pool. Services reach each other by service name.
- Services with a domain publish their port on `127.0.0.1` only. Caddy proxies
  to it, so app containers are never directly exposed. The address is in a
  file per service (`/var/lib/dock-upstreams`) that Caddy reads per
  request, so a switch changes the file, not Caddy's config.
- A root-installed firewall (`dock-firewall.service`) keeps apps and builds
  off private networks and the host ([safety model](safety-model.md#network-isolation)).
- Public firewall: 22, 80, 443. The daemon's API and UI listen on a private
  address (Tailscale or loopback). An operator can also give Dock a public
  address: Caddy serves it over HTTPS and proxies it to a loopback listener.
- A server's ingress is `direct` (a public IP) or `tunnel`: cloudflared
  carries public traffic from Cloudflare to Caddy, either as
  `dock-cloudflared.service` with a tunnel made in Cloudflare's dashboard, or as
  a `dock-cloudflared` container whose tunnel the control plane creates or
  adopts through a Cloudflare connection.

## Domains

Users add domains from the CLI or UI; nobody edits proxy config.

```
CLI / UI ──add domain──▶ API ──▶ Domain row in SQLite
                                     │
                     render full Caddy config from DB
                                     │
                         load into Caddy (atomic swap)

first HTTPS request for a new hostname:
Caddy ──"is this hostname ours?"──▶ daemon ask endpoint ──▶ yes: issue certificate
                                                        └─▶ no: refuse
```

- Any hostname works: apex, subdomains, several per service, and generated
  subdomains under a server's base domain.
- A custom hostname routes only after a TXT record proves the org controls
  it; generated hostnames, Cloudflare ones and operators' need none.
- Domains from a connected Cloudflare zone get their proxied CNAME and
  tunnel route made by Dock; Cloudflare connections can also hold
  redirects at Cloudflare's edge.
- DNS can be set up before or after adding the domain; status updates live.
- Release cutovers use the same render-and-load path.
- A service's domains can require a password or a Dock login.
- Requests to service domains are counted on each server from Caddy's
  access log and collected with the minute statistics: requests, errors,
  time taken and the most requested paths.

## Docker as the runtime source of truth

- Every container gets labels: `dock.project`, `dock.env`,
  `dock.service`, `dock.release`, and `dock.control_plane`, the control
  plane's install ID (created once in its database). Networks and volumes
  get it too. A control plane ignores resources labelled for another one
  (no drift, never removed), so two can share a Docker host, though only
  one of them can build there: the `dock-buildkit` container belongs to
  the runtime that created it ([install](guide/install.md)). Resources
  from before the label count as its own only when every other label
  matches its records; new containers get the label on the next deploy.
- Containers run with `restart: unless-stopped`, so they survive daemon and
  host restarts without the daemon's help.
- On start-up the daemon reconciles SQLite (desired) against Docker labels
  (actual), reports drift, and never touches containers it didn't create.

## Live data without idle cost

The rules and every timer are in [performance](performance.md).

- An in-process event bus feeds SSE streams to the UI and CLI.
- The daemon subscribes to Docker's event stream instead of polling.
- Resource statistics are the one periodic job. Once a minute the node
  runtime reads `/proc` (host CPU, memory, load, disk of Docker's data
  root, which is what "disk" means in the API and UI, and of the data dir
  when it is on another filesystem) and each active container's cgroup
  v2 files (`cpu.stat`,
  `memory.current` minus inactive file cache, `memory.max`, `io.stat`),
  found at `system.slice/docker-<id>.scope` or `docker/<id>` depending on
  Docker's cgroup driver. No Docker API calls. Core turns counters into
  rates and writes one point per server and service in one transaction;
  each 10-minute boundary averages the last ten points and prunes points
  older than 24 hours (1-minute) and 7 days (10-minute), all as range
  queries on time-first keys. It then publishes the samples on the event
  bus as `usage` events, one per server (operators only) and one
  per environment with its services, so open pages update their numbers
  and append the new point to their charts without polling. Watching a
  server or service live samples every 3 seconds, and only while someone
  watches. Alerts, retention, traffic, error issues and health restarts
  ride on the same tick.
- Uptime checks have their
  own scheduler: one goroutine with a heap of checks and one timer to the
  next due one, armed only while checks exist. Another server probes over
  the node link (`probe`); each result is one upsert into the minute's row
  of `uptime_stats`, which the statistics tick rolls into hour rows.
- App logs are read from Docker (`local` log driver with rotation) while
  the container exists. When dock removes a container (a release
  replaced or failed, drift, an archive), it stops it, has its server
  stream the whole Docker log through gzip into
  `<data dir>/logs/<service>/<release>.jsonl.gz`, then removes it. The release
  records that server (`logs_server_id`), and an earlier release's logs
  are read from there, through the node link for a remote server. Each
  service keeps `[logs] keep_mb_per_service`, each server
  `keep_mb_per_server`, for `keep_days`, and nothing is written on a disk
  with less than 1 GB or 5% free; the hourly
  retention pass applies them and drops archives of services that no
  longer exist. Each running container's log is also followed for error
  issues and for an environment's log drains.

## Dock Analytics

- A site belongs to one service and counts its verified domains.
- Caddy routes `/_dock/a/*` on analytics-enabled hostnames to an ingest
  listener on loopback in every daemon. Events go to a capped spool on
  that server first.
- Dock's own Caddy build (`cmd/dock-caddy`, with the `dock_inject`
  handler) adds the script tag to those hostnames' pages, so the app
  changes nothing.
- The store, `dock-analytics` (its own Go module with CGO and DuckDB,
  `cmd/dock-analytics`), runs as a container on one server, started the
  first time analytics is turned on. `dock` never links DuckDB
  (`make analytics-deps`).
- The control plane forwards each server's spool to the store over the
  node link, exactly once by spool position, and reads dashboards from it
  over loopback HTTP.

## Image scanning

Every live image is scanned for vulnerabilities on a builder, never next to a build
or deploy: each build, deploy, wake and move counts itself busy, a scan
starts only after a quiet minute, one at a time, and a busy cancel kills
its job container. Syft makes the image's SBOM once, inside a container of
the image itself; the control plane keeps it gzipped in the data dir, and
Grype matches it against the builder's vulnerability database. One scan
per image digest, shared by every release that runs it; the overview, the
org's Images page, `dock vulns` and MCP `list_vulnerabilities` read it.
Once a day a builder gets a newer database and live images are matched
again from their SBOMs; a new critical in a live release alerts. An org's
ignores (a reason and an expiry) apply when findings are read, since a
scan is shared across orgs. SBOMs export as CycloneDX or SPDX, converted as they
stream; a Dockerfile build records its base image, whose tag the daily
refresh checks; air-gapped installs import the database instead.

## Backups and updates

- Stateful services are backed up daily by restic job containers, to a
  repository on the service's server or in a storage connection's bucket.
  Volume snapshots stay on the server. A database restores into a new
  service the environment can switch to; other services restore in place
  or into a copy.
- The control plane backs itself up daily the same way, and `dock admin
  backup` / `restore` move it to another server.
- Updates: the
  daemon finds releases at `[updates] source` (GitHub releases, or a
  directory), downloads and verifies one, and a root updater (`dock admin
  update`, started by `dock-update.path`) swaps the binary and units,
  checks health and rolls back if needed. Nodes are then updated over
  their links.

## Process layout per server

| Process | Managed by | Restarting it affects |
|---|---|---|
| Docker Engine | systemd | Everything (rare) |
| Caddy (`dock-caddy.service`, Dock's own build from `cmd/dock-caddy`) | systemd, `caddy run --resume` | Traffic, briefly |
| dock daemon (`dock.service` running `serve`, or `dock-node.service` running `node`) | systemd | Only the API/UI, or that node's link to the control plane |
| Updater (`dock admin update`, root) | systemd, `dock-update.service` started by `dock-update.path` when the daemon asks | Runs only during an update |
| App firewall (`dock-firewall.service`) | systemd, oneshot as root | Nothing; it installs the rules |
| BuildKit (builders, while they build; stopped after 5 idle minutes) | Docker, capped CPU/RAM | Only builds |
| Registry (control plane server only) | Docker | Image pushes and pulls |
| cloudflared (tunnel servers): `dock-cloudflared.service`, or the `dock-cloudflared` container Dock runs | systemd or Docker | Traffic through the tunnel |
| Analytics store (one server, when analytics is on) | Docker, 512 MB limit | Dashboards; events wait in the spools |
| Job containers (backups, snapshots, volume copies, `dock run`, jobs, pre-deploy, image scans on builders) | Docker, removed when done | That job |
| App containers | Docker restart policy | That app |

Upgrading the platform means swapping the binary and restarting the systemd
unit. Apps and routing are unaffected.

## Code layout

```
cmd/dock/            entry point: CLI commands, `dock serve`, `dock node`, `dock admin`
cmd/dock-analytics/  the analytics store: its own module (CGO, DuckDB), run as a container
cmd/dock-probe/      the health probe Docker runs inside app containers (embedded in dock)
cmd/dock-sync/       copies volumes between servers in job containers (embedded in dock)
cmd/dock-caddy/      Dock's Caddy build: its own module, Caddy plus the analytics script handler
cmd/dock-demo/       the public demo's entrypoint: a fake-runtime dock, reset every hour
internal/apitypes/   the API's JSON contract; no server dependencies, so the CLI imports it
internal/api/        HTTP handlers (Huma), auth, SSE, the MCP mount, loopback endpoints
internal/mcp/        the MCP endpoint's tools, over core
internal/core/       domain logic: orgs, projects, environments, services, staged
                     changes, variables, releases, deploy state machine, domains,
                     permissions, audit, event bus, alerts, backups, analytics forwarding
internal/store/      SQLite: migrations, sqlc queries
internal/node/       runtime interface; docker/, build/ (BuildKit), caddy/, remote/
                     (node link), stats/, traffic/, uptime/, collect/ (analytics
                     spool), logarchive/, firewall/, probe/, fake/
internal/cli/        Cobra commands, human and --json output
internal/registry/   the platform registry next to the control plane; gateway/ in front of its bucket
internal/analytics/  analytics events, store interface, client and ingest (stdlib only)
internal/restic/     restic jobs; internal/cpbackup the control plane's own backup
internal/update/     finding and verifying releases; internal/updater applies them
internal/cloudflare/ the slice of Cloudflare's API Dock uses
internal/datapanel/  the Data panel's rules (policy, setup, changesets, masking, cursors) behind a Host interface core implements
internal/data/       database engines for the Data panel (pg, mysql, redis, mongo); data/conncache their connection cache
internal/repoconfig/ dock.toml; internal/projectfile project files; internal/compose import
internal/secrets/    AES-GCM encryption of values at rest, key file
web/                 React app; build output embedded into the binary
site/                the landing page (Astro, static), deployed on Dock
docs/                design docs; docs/guide is Dock's guide
```

- `core` depends on the `store` package and the `node.Runtime` interface,
  never on Docker or HTTP directly. Every core operation takes the calling
  actor and checks permissions itself (one code path for users and tokens).
- Tests: unit tests for `core` with the fake runtime and a temp SQLite;
  integration tests (`-tags integration`) in CI against a real Docker
  Engine, Caddy and BuildKit; UI tests where logic is non-trivial.
