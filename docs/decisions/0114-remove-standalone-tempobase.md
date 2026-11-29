# 0114: Remove standalone tempoBase

Status: accepted (Saile, through the coordinator, 2026-11-29). Supersedes
[0024](0024-tempobase-standalone.md).

## Context

[0024](0024-tempobase-standalone.md) made tempoBase a second binary built
from this repository: the Data panel on its own, with its own users,
saved connections and SQLite store, its own UI entry in `web/tempobase`,
an image at `ghcr.io/nordtempo/tempobase` and three release assets.

Nobody runs it. Every change to the panel still paid for it: a second
host for `internal/datapanel`, a second API spec and client to keep in
sync, a second UI build in `pnpm build`, its own perf checks (with a
Postgres service in CI), the `tempobase-deps` import check, and three
binaries and an image in every release.

## Decision

**Standalone tempoBase is removed.** `cmd/tempobase`,
`internal/tempobase` (App, tbhttp, tbstore, tbmcp, tbtypes),
`web/tempobase`, `deploy/tempobase` and `docs/tempobase` are deleted,
with their make targets, CI steps, perf checks and baseline rows, and the
release's `tempobase-*` assets and image (19 assets become 16).

**The Data panel in Dock is unchanged.** `internal/datapanel`,
`internal/data` and its engines, `internal/httpkit`, `internal/mcpkit`
and `web/src/features/data` stay, with the same API, behaviour and
tests. What only existed so a second host could differ goes with it:

- The engines' `Options` (other role names, another application name):
  they always use Dock's roles (`dock_reader`, ...) and `dock`.
- TLS on the panel's connection target: Dock reaches databases over its
  private networks. The MySQL wire client keeps its TLS support.
- The policy's `connection` scope, which Dock never used, leaves
  `apitypes` and the OpenAPI spec.
- The panel's `tableList` option and the components only tempoBase
  showed (`PolicyLegend`, `levelText`).

`datapanel.Host`, its generic `Ops` and `Words` stay: they keep
`datapanel` free of `core`, which depends on it.

## Consequences

- Less code, CI and release work: about 33,000 lines, a UI build, a
  Postgres service and several perf checks per CI run, and three assets
  and an image per release.
- Someone who wants the panel without Dock runs Dock. Bringing tempoBase
  back means a second host again; 0024 and this repository's history
  have how it was done.
- `ghcr.io/nordtempo/tempobase` and the `tempobase-*` assets of earlier
  releases stay where they are; no new versions are published.
