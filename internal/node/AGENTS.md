# internal/node

Core sees servers only through `node.Runtime` (`runtime.go`; read its doc
comments first).

## Changing the Runtime interface

The compiler finds every implementation (`docker/` and friends through
`local.go`, `fake/`, `remote.Client`, core's `offlineRuntime`). Make the
fake faithful enough for core's tests to mean something. A remote server
also needs the op: an `op...` constant in `remote/protocol.go`, wire types
in `wire.go`, the `Client` method and its handler in `node.go`.

The remote protocol is versioned. Within `dock-node/1` changes are
additive only: new ops and new optional JSON fields. A new op bumps
`Protocol`, says so in its comment, and the `Client` calls `needProtocol`
first so an older node gets a clear error. Wire types are separate from
the `node` structs on purpose: JSON names are the contract, durations
travel as milliseconds.

## Rules

- Only touch resources labelled `dock.managed` for this control plane
  (`dock.control_plane`); another install's are ignored, never removed.
- Named volumes are never removed by the runtime, except
  `RemoveAnalyticsStore` (after its data was copied and checked) and
  `RemoveVolume` (an archived preview's volumes, never forced).
- Anonymous volumes may hold a service's only copy of its data: `Remove`
  keeps them for a container that served
  (`RemoveOptions.KeepAnonymousVolumes`). Containers that never serve
  (jobs, a failed start, infrastructure, tests) are removed with
  `RemoveVolumes: true`, or their volumes pile up.
- Stats read files, not the Docker API (except once per new container,
  to name it).
