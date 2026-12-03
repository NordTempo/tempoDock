# internal/node

The boundary between the control plane and a server. Core only sees
`node.Runtime` (`runtime.go`) and never imports Docker, BuildKit or Caddy
(depguard in `.golangci.yml`).

```
runtime.go   the interface, specs, labels; read its doc comments first
local.go     Local: the control plane's own server, composed of the below
docker/      containers, networks, volumes, logs, events, health checks, jobs
build/       BuildKit and Railpack builds, image pushes
caddy/       renders the full Caddy config from routes, the TLS ask endpoint
stats/       /proc and cgroup v2 reads (Docker only to name a new container)
traffic/     request counts from Caddy's access log (ADR 0033)
uptime/      uptime probes run from the server (ADR 0055)
collect/     the server's analytics spool and the analytics store's
             container (ADR 0037)
logarchive/  removed containers' logs kept on their server (ADR 0046)
probe/       embeds dock-probe (health checks, ADR 0043) and dock-sync
             (volume copies, ADR 0063) from cmd/
remote/      the node link (ADR 0014): Hub and Client on the control
             plane, Node on the server, wire types, join
fake/        in-memory Runtime for core tests and `make dev`
firewall/    iptables rules keeping apps and builds off private networks
```

## Changing the Runtime interface

A new or changed method has to land everywhere at once, or the build or
a remote server breaks:

1. The interface and its doc comment in `runtime.go`.
2. The real implementation (`docker/`, `build/`, `caddy/`, `stats/` or
   the package that owns it), wired through `local.go`.
3. `fake/fake.go`, faithful enough for core's tests to mean something.
4. `remote/`: an `op...` constant in `protocol.go`, request and result
   types in `wire.go`, the `Client` method in `client.go` and its handler
   in `node.go`.
5. `offlineRuntime` in `internal/core/placement.go`.

The remote protocol is versioned. Within `dock-node/1` changes are
additive only: new ops and new optional JSON fields. A new op bumps
`Protocol`, says so in its comment, and the `Client` calls `needProtocol`
first so an older node gets a clear error instead of a 404. Wire types are
separate from the `node` structs on purpose: JSON names are the contract,
durations travel as milliseconds.

## Rules

- Only touch resources labelled `dock.managed` for this control plane
  (`dock.control_plane`). Another install's containers, networks and
  volumes are ignored, never removed. Named volumes are never removed by
  the runtime, with two exceptions: `RemoveAnalyticsStore` removes the
  analytics store's own volume, which core calls only once the store's
  data was copied to its new server and checked, or the operator chose
  to start empty (ADR 0037); and `RemoveVolume`, which core calls only
  for an archived preview environment's volumes, never forced
  (ADR 0056). Anonymous volumes (an image's `VOLUME` that
  no Dock volume covers) may hold a service's only copy of its data
  (ADR 0052): `Remove` keeps them for a container that served
  (`RemoveOptions.KeepAnonymousVolumes`, one kept copy per service) and
  removes them otherwise. Containers that never serve (jobs, a failed
  start, infrastructure, tests) are removed with `RemoveVolumes: true`,
  or their volumes pile up on the disk.
- No polling: follow Docker's event stream. Periodic work (stats
  samples, uptime probes) is scheduled by core (`TestEveryTimerIsListed`);
  stats read files, not the Docker API (except once per new container,
  to name it in the memory breakdown).
- Stream logs, build output and image layers; never read them whole.
- Real-Docker tests are `integration_test.go` / `*_integration_test.go`
  behind `//go:build integration` (`make test-integration`).
