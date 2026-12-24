# config.toml

`/etc/dock/config.toml`. Every field has a default; a missing file means all
defaults. Restart after editing: `sudo systemctl restart dock` (apps keep
running).

| Field | Default | Meaning |
|---|---|---|
| `data_dir` | `/var/lib/dock` | SQLite DB, secrets key, build logs, uploads |
| `listen` | `127.0.0.1:7070` | API and UI. Tailscale IP or loopback; not meant to be public |
| `internal_listen` | `127.0.0.1:7071` | Loopback-only endpoints (Caddy's TLS `ask`). Must be loopback or the daemon refuses to start |
| `pprof` | `false` | Serve Go's runtime profiles on `internal_listen` at `/debug/pprof/`, for debugging. Any local user can reach them |
| `public_listen` | `127.0.0.1:7073` | Where Caddy proxies Dock's [public address](network.md#public-address): the API and UI again, trusting the client address Caddy sends. Must be loopback |
| `public_ip` | empty | Address shown in DNS instructions and used to check domains |
| `base_domain` | empty | Enables generated hostnames under it. Needs `*.<base>` pointing at `public_ip` |
| `max_upload_mb` | `512` | Largest source upload for `dock deploy` |
| `[host_ports] min`, `max` | `20000`, `29999` | Loopback ports published app containers bind to, one per release |
| `[caddy] admin_socket` | `/run/dock-caddy/admin.sock` | Caddy admin API socket |
| `[caddy] http_port` | `80` | |
| `[caddy] https_port` | `443` | |
| `[caddy] acme_email` | empty | Contact email for the certificate authority |
| `[caddy] acme_directory` | empty (Let's Encrypt) | ACME directory for base domains' wildcard certificates ([domains](tls.md#wildcard-certificates-for-generated-hostnames)) |
| `[caddy] disable_tls` | `false` | Serve every route over plain HTTP |
| `[caddy] tunnel_port` | `7075` | Where a direct server's Caddy also serves its Cloudflare tunnel, on `127.0.0.1`, when Dock runs one next to the public IP ([Tunnels managed by Dock](network.md#tunnels-managed-by-dock)). Only domains added from Cloudflare go that way, and Caddy listens there only while there are some. `0` turns it off. Changing it after a tunnel exists also needs the tunnel's route in Cloudflare changed |
| `[caddy] traffic_listen` | `127.0.0.1:7074` | Loopback UDP address where Caddy sends the access log of service domains, counted for traffic statistics. Must be a loopback IP; empty turns counting off |
| `[caddy] upstreams_dir` | `/var/lib/dock-upstreams` | Where Dock keeps each service's container address for Caddy, which reads it per request, so switching a service to a new release reloads no config and drops no connection. install.sh makes it, writable by `dock` and readable by Caddy. Empty, or a directory Dock can't write, puts the addresses in Caddy's config, and every switch reloads it |
| `[buildkit] enabled` | `true` | No longer read: Dock decides which servers build (the console's Builders page, or `dock builder add` / `remove`). A new control plane starts as a builder when it is `true` |
| `[buildkit] image` | `moby/buildkit:v0.34.1@sha256:9936…` | BuildKit image, pinned by digest |
| `[buildkit] memory_mb` | `2048` | Read once: Dock takes it as the builder's memory cap, then its own setting wins (`dock builder update NAME --memory 4096`) |
| `[buildkit] cpus` | `0` | Read once, like `memory_mb` (`dock builder update NAME --cpus 4`); 0 is half the server's cores, at least two. A node on a Dock from before builders were set in Dock (node protocol 43) keeps its file's `memory_mb` and `cpus` until it is upgraded |
| `[buildkit] timeout_minutes` | `30` | Read once, on the control plane, as every builder's build timeout (`dock builder update NAME --timeout 60`). A release's build log stops at 16 MB |
| `[backup] restic_image` | `restic/restic:0.18.1@sha256:39d9…` | Where backup jobs get the restic binary, pinned by digest. Retention is set with `dock backup configure`, the repository with `dock backup move` |
| `[backup] rclone_image` | `rclone/rclone:1.76.0@sha256:7cbe…` | Where backup jobs get the rclone binary that reaches SFTP and WebDAV storage, pinned by digest. Only servers backing up there pull it |
| `[backup] snapshot_keep`, `snapshot_days` | `5`, `7` | [Volume snapshots](databases.md#snapshots) kept per service, and for how many days at most |
| `[network] pool` | `10.213.0.0/16` | IPv4 range app networks get their addresses from, a /24 per environment. Keep it clear of your LAN and VPNs |
| `[network] allow_private` | `[]` | Private CIDRs apps and builds may reach, servers may pull images from, and GitLab or Gitea hosts may be at, e.g. `["192.168.10.20/32"]` for a NAS. See [App firewall](network.md#app-firewall) |
| `[defaults] memory_mb` | `512` | Memory limit for services that don't set one |
| `[defaults] cpus` | `1` | CPU limit for services that don't set one |
| `[defaults] health_check_timeout_seconds` | `60` | Health check timeout for services that don't set one |
| `[defaults] pids_limit` | `4096` | Processes and threads each container on this server may have (apps, databases, jobs), so one that forks without end stops at its own limit. Each server reads its own config. An app at its limit can't start a process or thread and says so in its own words (`Resource temporarily unavailable`, `can't fork`, `unable to create native thread`, `failed to create new OS thread`); Dock doesn't name the limit. Raise it, restart the daemon (`dock`, or `dock-node` on a node) and `dock restart` the service: a container keeps the limit it started with. Negative is no limit. Build steps aren't counted |
| `[defaults] keep_releases` | `5` | Releases kept for rollback per service: their images and history are never pruned |
| `[ingress] mode` | `direct` | `direct`: public IP, Caddy issues certificates. `cloudflare_tunnel`: Caddy serves plain HTTP on `127.0.0.1:<http_port>` only, for the local `cloudflared`; `disable_tls` must stay `false` (apps are `https://` at Cloudflare) |
| `[ingress] tunnel_hostname` | empty | `<tunnel-id>.cfargotunnel.com`, the CNAME target for hostnames on a tunnel server. Set by `install.sh` from the tunnel token |
| `[ingress] cloudflared_image` | `cloudflare/cloudflared:2026.10.3@sha256:…` | The `cloudflared` image of the `dock-cloudflared` container, when Dock runs the server's tunnel ([Tunnels managed by Dock](network.md#tunnels-managed-by-dock)). Pin it by digest |
| `[node] listen` | empty (`:7443` on new installs) | Control plane: where nodes connect. Every interface (`:7443`), or one address (`100.64.0.10:7443`, Tailscale only). Empty: no nodes |
| `[node] addrs` | empty | Control plane: where nodes dial it, in order (`["100.64.0.10:7443", "cp.example.com:7443"]`), written into join tokens and sent to nodes on every connect. Empty: `listen` when it names an address; on every interface, this server's Tailscale address, then `public_ip` |
| `[node] control_plane` | empty | Node: overrides the control plane address in `node.toml` (`host:port`). Its key stays pinned. When the control plane moves, `dock node set-control-plane` is the usual way |
| `[registry] enabled` | `false` | Control plane: run the image registry |
| `[registry] listen` | `127.0.0.1:5000` | Control plane: where the `dock-registry` container listens, on the host's network. Node: where `dock node` serves the registry over the link. Image references use it on every server |
| `[registry] gateway_listen` | `127.0.0.1:5001` | Control plane: the storage gateway the registry reaches a bucket through ([Slow or degraded buckets](registry.md#slow-or-degraded-buckets)). Must be loopback |
| `[registry] spool_dir` | `registry-spool` in `data_dir` | Where pushes land before they upload to the bucket. `dock.service` may write `data_dir`; another dir needs a `ReadWritePaths=` drop-in |
| `[registry] spool_max_gb` | `0` | The spool's cap; 0 is the smaller of 20 GB and a quarter of its disk. Past it, or with less than 10% of the disk free, pushes are refused |
| `[registry] storage_dir` | `/var/lib/dock-registry` | Registry blobs and manifests, unless they are in a bucket ([Images in object storage](registry.md#images-in-object-storage)) |
| `[registry] config_dir` | `/etc/dock/registry` | The registry's `config.yml` and `jwks.json`, written by dock (owned by `dock`, setgid `dock-registry`). `dock.service` may write only there: another dir needs a `ReadWritePaths=` drop-in |
| `[registry] public_name` | empty | The registry's name: the audience of its tokens. Required when enabled |
| `[hooks] public_host` | empty | Control plane: a public hostname GitHub delivers pushes to, e.g. `hooks.example.com`, with DNS pointing at this server like an app domain. Not needed when Dock has a public address, which serves `/hooks/github/` too; set it to keep the API off the internet. Caddy routes only `/hooks/github/` on it, to `[hooks] listen`. Empty, and no public address: [push-to-deploy](git-push.md) can be connected but receives nothing |
| `[hooks] listen` | `127.0.0.1:7072` | Loopback listener for webhook deliveries; serves nothing else. Must be loopback |
| `[hooks] ui_url` | empty | The UI's URL, e.g. `https://dock.example.com`, for the Details link of GitHub commit statuses and the link in Slack alerts. Empty: Dock's public address, if it has one |
| `[retention] build_log_days` | `30` | Build logs, saved output and progress lines of releases outside the rollback window are deleted after this many days |
| `[retention] audit_days` | `365` | Audit events older than this are deleted |
| `[retention] audit_max_events` | `0` | Also cap the audit log at this many events; `0` no cap |
| `[retention] alert_days` | `90` | Resolved alerts older than this are deleted |
| `[retention] prune_disk_percent` | `80` | When Docker's disk on a server is this full, what nothing needs is pruned, at most hourly: images no release keeps (archived services', out of rollback windows, older versions of Dock's own), what cut-off downloads left beside the vulnerability database, and dock's own BuildKit cache above `build_cache_keep_mb`. Images other work pulled and other build caches are never touched. `0` never |
| `[retention] keep_images` | `[]` | Images no prune removes, by reference (`"alpine:latest"`): on a server shared with other work, the images it uses without always running them, when a Dock release used them too. Images other work named under another repository are never removed anyway |
| `[retention] build_cache_keep_mb` | `2048` | BuildKit cache left after such a prune |
| `[logs] keep_mb_per_service` | `64` | When dock removes a container, its output is kept on its server (`<data dir>/logs/`) so `dock logs --release N` can read it. Each service keeps at most this much, compressed; the oldest releases' logs go first. Applies to every server. At least `1` |
| `[logs] keep_mb_per_server` | `2048` | All services' kept output on one server together, compressed; the oldest go first, whatever their service. Nothing is kept while the disk has less than 1 GB or 5% free. At least `1` |
| `[logs] keep_days` | `30` | A release's kept output is deleted this many days after its container was removed. At least `1` |
| `[alerts] disk_warning_percent`, `disk_critical_percent` | `85`, `95` | Disk use that raises a warning or critical alert |
| `[alerts] server_offline_minutes` | `5` | How long a server may be unreachable before an alert |
| `[alerts] crash_loop_restarts`, `crash_loop_minutes` | `3`, `10` | This many restarts within this many minutes is a crash loop |
| `[alerts] memory_warning_percent`, `memory_critical_percent`, `memory_minutes` | `90`, `97`, `5` | A server's memory use above this for this many minutes raises a warning or critical alert |
| `[alerts] cpu_percent`, `cpu_minutes` | `90`, `15` | A server's CPUs busier than this for this many minutes raise a warning; `0` never |
| `[alerts] settle_minutes` | `3` | How long an unhealthy, uptime down, crash loop or server offline alert's condition must stay clear before the alert resolves; if it comes back sooner it is the same alert, counted again. `0` resolves at once |
| `[analytics] ingest_listen` | `127.0.0.1:7077` | Loopback address Caddy sends [Dock Analytics](analytics.md) events to. Must be loopback; empty turns the ingest off |
| `[analytics] stats_listen` | `127.0.0.1:7078` | Loopback address of sites' public dashboards. Empty turns them off |
| `[status] listen` | `127.0.0.1:7079` | Loopback address of [status pages](status-pages.md). Empty turns them off. Control plane only |
| `[analytics] spool_max_mb` | `256` | Events waiting for the store, at most; past it the oldest go. At least `16` |
| `[analytics] site_day_events`, `site_day_replay_mb`, `max_gb` | `0`, `0`, `0` | Control plane: what a site keeps a UTC day of events and of replay recordings (anyone can send a site more; the rest of that day's is dropped), and the size of the analytics store's database and replay files together; past it the oldest days of replays go early, then the oldest days of raw events, whose daily totals stay. `0` is the store's default: `1000000` events, `1024` MB, and the smaller of 10 GB and a tenth of the store's disk |
| `[analytics] store_port`, `store_memory_mb` | `7076`, `512` | On the analytics server: the store's loopback port and memory limit (at least `256`) |
| `[traces] store_port`, `store_memory_mb`, `retention_days` | `7080`, `512`, `7` | The trace store, beside the analytics store on the analytics server (`dock tracing on`): its loopback port and memory limit (at least `256`), and how many days of spans it keeps (1 to 30; control plane only) |
| `[traces] ingest_listen`, `spool_max_mb`, `metrics_spool_max_mb` | `127.0.0.1:4318`, `128`, `64` | This server's trace ingest (OTLP/HTTP) on loopback, and in tunnel mode on the same port of Docker's bridge for Dock's containers, which takes spans and app metrics while tracing is on (empty turns it off). After changing the port or `[ingress] mode` run `sudo systemctl restart dock-firewall` too, and the caps on spans and on metric points waiting for the trace store; past either the oldest go |
| `[traces] service_day_spans`, `org_day_spans`, `error_day_spans`, `max_gb` | `2000000`, `5000000`, `200000`, `4` | Control plane: spans a service and an org keep a day; past either only spans with an error are kept, up to `error_day_spans` a service. `max_gb` caps the trace store's data; past it the oldest day goes early, first for an organization that holds more than half of it, and with only today left the organizations at an equal share or more keep no new spans until it fits again |
| `[traces] metric_series`, `metric_names` | `2000`, `200` | Control plane: the app metrics' series and metric names a service keeps a day; past either its new series are cut (the series it already sent go on) |
| `[scan] syft_image`, `grype_image` | `anchore/syft:v1.57.1@sha256:0321…`, `anchore/grype:v0.121.3@sha256:1311…` | The image scanners, pinned by digest. Builders pull them the first time they scan |
| `[scan] memory_mb`, `quiet_seconds` | `1024`, `60` | Each scan job's memory limit, and how long no build, deploy, wake or move may have run before a scan starts. Console › Features or `dock scanning off [--remove-database]` turns scanning off, keeping or removing its 3.4 GB database |
| `[scan] offline` | `false` | For installs without internet access: builders never download a vulnerability database or check base images; import one with `dock scanning import FILE` (a Grype database archive) |
| `[previews] copy_max_mb` | `2048` | The largest database a preview copies from its base; a larger one starts empty |
| `[updates] source` | `github.com/NordTempo/tempoDock` | Where [updates](upgrading.md) come from: a GitHub repository's releases, or an absolute path to a directory of releases (`<dir>/<version>/` with the release's assets and an optional `notes.md`), for a mirror or an air-gapped install. Control plane only |
| `[updates] trusted_keys` | none | Ed25519 public keys (base64) whose signatures count as Dock's, for releases you build and sign yourself. Only with a directory `source` on the control plane; on a node, for what its control plane sends. Set it in this file only |
| `[updates] token_file` | `/etc/dock/github-token` | A GitHub token that can read the repository's releases, used when the file exists. Only releases in a private repository need one |

Where alerts are sent (webhook, Slack, email) is set with `dock alerts
channel add`, not in this file: an organization's channels get its
alerts, platform channels (`--platform`) the platform's (see [alerts](alerts.md)).
Alerts also come from failing health checks (`unhealthy`) and uptime checks
(`uptime_down`, a check's confirmed downtime); those have no settings here.

Changing a builder's caps in Dock (or `[buildkit] image`) recreates the
`dock-buildkit` container before the next build that starts with none
running. So does finding its memory cap loosened: before each
build the daemon checks the container's cgroup, because with Docker's
systemd cgroup driver a `systemctl daemon-reload` resets its swap limit to
unlimited.

**One dock runtime per Docker host.** A server runs `dock serve` or `dock
node`, not both, and not two of either against the same Docker: they would
share the `dock-buildkit` container (and Caddy's ports). The container
records the data dir of the runtime that created it; a second runtime's
builds fail saying so, instead of recreating it under the first one's
builds. If the runtime that made it is gone for good (reinstalled with
another data dir), remove it with `docker rm -f dock-buildkit`; the next
build creates it again and its cache volume is reused. Docker shared with
other work is fine: dock only ever prunes images it built or pulled from
its registry, and only its own BuildKit's cache.
