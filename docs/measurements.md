# Measurements

One-off measurements kept as the record behind design decisions. Current
numbers for the daemon, CLI and UI, and the budgets CI holds them to, are
in [performance](performance.md).

## M0 spike (2026-10)

Measured once, on `dock-lab`, a homelab VM (Debian 13, 4 vCPU, 4 GB RAM,
Docker 29), unless noted. "Private" is anonymous memory (what the process
really costs); RSS also counts mapped binaries.

| What | Measured | Notes |
|---|---|---|
| Caddy idle | 12.8 MB private, 0% CPU | 53 MB RSS with 50 routes loaded |
| BuildKit idle | 13-15 MB, 0% CPU | Capped container, `CPUShares=256` |
| Registry idle | 15 MB, 0% CPU | `registry:3` |
| BuildKit peak, Next.js build | ~410 MB | Cold cache, 42 s, 1 CPU cap (dev VM) |
| Build over its memory cap | Fails in 3 s, clear error | BuildKit keeps running |
| App latency during a build | p99 1.2 ms idle, 1.3 ms during | 0 failed requests (dev VM) |
| Caddy config reload | p50 2-3 ms, p95 3-18 ms | Full config, ~50 routes |
| Requests during 50 route swaps | 0.01% of new connections dropped, 0 wrong responses | Upstream Go limitation, see `internal/node/caddy` |
| Daemon idle (M0's daemon) | 14.5 MB private, 0 CPU ticks in 60 s | 15.5 MB per systemd; 40 MB RSS incl. binary |
| Whole server idle | ~490 MB used | Docker, Caddy, daemon, one app, BuildKit idle |

Known limits found in the spike:

- Caddy reloads drop a handful of brand-new connections and can leave HTTP/2
  connections on the old route until its 10 s grace period ends. Cutovers
  therefore drain the old container for longer than that before stopping it.
- Railpack downloads a 150 MB version-resolver binary to `/tmp/railpack` on
  the first zero-config build.

## Registry storage (ADR 0034)

`scripts/registry-spike.sh` on the development VM (Debian 13, 8 vCPU,
32 GB RAM, Docker 29), 2026-10-30. No real bucket was available, so the
bucket is MinIO in a container on the same machine: these numbers show
the registry's S3 driver overhead, not a network to a provider. The same
script measures a real provider with its `S3_*` variables.

The image is `node:24-slim` plus 200 MB of random data (281 MB pushed);
the one-layer change adds a few bytes. Pushes are `docker push`; pulls
fetch the manifest's blobs over the registry API with curl, as a server
without them would (Docker's local cache otherwise hides the registry).
Median of three runs:

| Registry storage | Push 281 MB | Pull 281 MB | Push one-layer change | Pull one-layer change |
|---|---|---|---|---|
| Local disk | 0.5 s | 0.15 s | 0.16 s | 0.01 s |
| S3 (MinIO, same machine) | 1.2 s | 0.20 s | 0.12 s | 0.02 s |

- Pushes into a bucket cost about 0.7 s more per 281 MB here: the driver
  writes each layer in chunks and moves it into place with a copy at the
  end. Pulls stay close to the disk, since every pull goes through the
  registry either way (`redirect: disable`).
- A one-layer deploy fetches one small blob and the manifest: well under
  a second either way. Against a provider, expect a round trip per blob
  on top, a second or two per deploy.
