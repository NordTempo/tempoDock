# 0113: Builders set from Dock

Status: accepted (asked by Saile through the coordinator, 2026-11-28;
mock A of three, with B's memory-per-build bar). Amends
[0014](0014-node-protocol.md) (configure-builder carries BuildKit's
caps, builder-status, the file's caps in hello: protocol 43) and
[0089](0089-faster-builds.md) (the caps it set in `[buildkit]` are
Dock's now). Builds on its 2026-11-28 amendment, parallel builds.

## Context

A builder was a server whose config file said `[buildkit] enabled`, with
`memory_mb`, `cpus` and `timeout_minutes` beside it. What it built was the
server's Builds setting in Dock, and how many at once its parallel
builds (0089's amendment). So changing a builder meant SSH, an edit and a
restart on that server, and the console showed builders only as a select
on each server's page. Saile asked for builders as a thing of their own,
set in the UI, CLI and API, never a config file.

## Decision

**A Builders page in the platform console**, a tab beside Servers and
Security: console only, since orgs never see server names
([0027](0027-organizations.md)). One row per builder: its server,
BuildKit's state (building, idle, stopped, or unknown while offline),
what it builds, how many of its parallel builds run, its caps and what
it scans, and under it what builds and waits there now (the console's
deploy queue, live from events). A builder opens its own page: Builds,
then Settings rows (memory, CPUs, build timeout, parallel builds with a
bar split per build that turns amber under about 1 GB a build, the
kinds, a limit to orgs or projects, scans, Remove). The server page's
Placement line links to its builder, or to Add builder. Without the
registry the page says builds run where the app runs, because there's
no registry: images can't move between servers then.

**Add builder, then pick a server.** Dock turns building on there; Remove
turns it off (builds running finish). A new builder builds every kind
for every org, one at a time, with a quarter of the server's memory (2
to 8 GB). Every server can build now: a node always has a BuildKit
builder, and `[buildkit] enabled` is no longer read (a log line says so
when it is false); BuildKit only runs while there are builds.

**Settings live in Dock's database**, as columns on the server's row
(`build_memory_mb`, `build_cpus`, `build_timeout_minutes`,
`builds_previews`, with `parallel_builds` from 0089's amendment) and a
`builder_scopes` table, migration 0146. Not a builders table of its own:
a builder is one server, and every reader already has the row.

- They reach the node with `configure-builder` (protocol 43 adds the
  caps): at the control plane's start, on every connect and on a
  change. A node applies new caps when no build runs: right away when
  idle, or as the next build starts with none running (the gate's
  `starting` hook), which recreates BuildKit with them. A build is
  never recreated under.
- **Migrated once.** `build_from_file` marks a server whose caps are
  still its file's. The control plane copies its own `[buildkit]`
  caps at start, and its `timeout_minutes` into every server (it was the
  control plane's for every builder). A node reports its file's caps in
  hello (protocol 43) and the control plane copies them on its next
  connect. From then on the database wins, and a control plane whose
  file says otherwise logs it at start. A node before 43 keeps its
  file's caps and is sent none. Saving any builder setting ends the
  file's part too.
- `[buildkit] image` stays in the file: it is pinned with each release
  and changes with Dock's updates, not per builder.
- The build timeout is per builder, read by the control plane.

**What it builds.** Kinds: production, non-production and previews (a
preview is a non-production environment; its builds can now go
elsewhere). `dock server update --builds` still works; previews follow
non-production there. An optional limit to orgs, or projects of them
("this server builds only enhet14 production"). No per-environment
rows. A limited builder stays limited (`builds_limited`) when the orgs
and projects it names are deleted: it then builds for nobody, never for
every org, since a build gets the environment's secrets. `builderFor` keeps its order: the app's own server when it builds
that kind for that project, then other builders that do, the control
plane last. So a homelab that builds everything still builds production
for the Hetzner control plane, which runs it from the registry.

**Scans move to the builder's settings.** Only builders scanned already
(they have the network the vulnerability database downloads through),
so it is one more row there rather than a server setting. The columns
stay where they were.

**CLI and API.** `dock builder list/add/update/remove`, `GET/POST
/builders`, `PATCH/DELETE /builders/{server}`, every write audited
(`builder.add`, `builder.update`, `builder.remove`), operators only, the
list for platform viewers too. `dock server update --builds`,
`--parallel-builds` and `--scans` stay as aliases. MCP has only read-only
server tools (`list_servers`), whose servers gain `builds_previews`; no
builder tool.

## Consequences

- An operator changes a builder from a browser or a script; nothing on
  the server is edited and nothing restarts but BuildKit.
- The Builders page asks each builder for BuildKit's state when it
  opens (`builder-status`, side by side, 3 s each). Nothing polls:
  what builds and waits is the queue's events, and a page opened again
  reads the state again.
- A config file's `[buildkit]` caps lie once they've been copied; the
  start log and the install guide say they are no longer read.
- The control plane's own server no longer takes its builder flag from
  its file at every start, so tests and operators set it in Dock.
