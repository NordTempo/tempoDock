# 0063: Moves without downtime, and draining a server

Status: accepted (decided by the agent, on Saile's direction, 2026-11-07).
Amends [0053](0053-moving-environments.md).
Amended by [0091](0091-switches-without-reloads.md): the hold listens on
a fresh port before the containers stop, and that port becomes the
forward.

## Context

Saile: an operator taking a server into maintenance, or taking a kind off
it, adds a stand-in server, moves everything over and removes the old one.
That has to happen without downtime and without losing a write, including
the writes that land while the move runs, and the platform's users should
not notice.

0053 moves one environment: stateful services stop for the whole copy (a
`tar` stream), generated domains change hostname, requests in the switch
are refused, snapshots and log history stay behind, and deploys during a
move are refused. Removing a server after a move failed on foreign keys
(its move history and snapshot rows). Nothing moves a whole server.

| Force | Means here |
|---|---|
| No write lost | Every write acknowledged before the switch is on the target, every one after it goes to the target |
| No refusal | Requests wait a few seconds, they don't fail; deploys wait, they aren't refused |
| Any volume | Postgres, Redis, SQLite in an app, uploads: one mechanism, no engine plugins |
| Bounded hold | The few seconds requests wait are budgeted; a move that can't keep them fails before anything stops |
| Any pair | Local and remote servers, behind NAT or a tunnel, over the node link only |

## Decision

| Topic | Decision |
|---|---|
| Steps | prepare, **sync**, stop, copy, start, switch, cleanup (0053's, with sync added and stop and copy redefined) |
| Sync | Volumes copy while their services run, in passes: each sends only what differs. Passes repeat until one takes at most 2 s, stops getting quicker (more than 90% of the one before), or six ran. The last one predicts the final copy. A service stopped on purpose gets one exact pass. The environment's snapshots copy here too (one exact pass each) |
| Budget | `max_hold` per move, default 30 s (5 to 600). If the predicted final copies of all services together exceed half of it, the move fails during sync, before anything stopped: "move at a quieter time, or allow a longer hold" |
| The fence | stop: new commands are refused (deploys wait, below), running ones end first (up to 5 min), Caddy holds the environment's requests, and every container of it stops cleanly on the source, stateless services first so no request is in flight when the databases stop (each group side by side, and under Docker's init, so an app that would be PID 1 gets the SIGTERM instead of waiting out the 30 s stop timeout). What else still runs of it ends in prepare, before the hold: a replaced release finishes its requests, and one that failed or was stopped but kept running is stopped. A move that finds something it can't stop fails there, saying what, before it stops any of that. A command's container that is still there 30 s after its run ended fails the move before the hold; a node below protocol 45 can't list these, so there only services' containers are checked. After this nothing can write to the source volumes: the only processes that could are stopped, which stop checks |
| Final copy | copy: one exact pass per volume, then a check pass that compares every entry's type, size, time, mode, owner and links without changing anything and must find no difference, or the move rolls back. It reads no file: the bytes are checked by each file's SHA-256 as it arrives |
| Hold | Routes of a held service (and every forwarded one) get `Route.Hold`: Caddy's `try_duration` (60 s) and `try_interval` (250 ms), so a refused connection is tried again instead of answering 502. Dial failures are always retried, POSTs included. Caddy's retries end at any reload of its config (a deploy on the same server), each with a 502, so once a service with domains stopped, the source listens on its port itself and its connections wait in the control plane for the end of the hold (at most 60 s), then go to the active container: a connection Caddy made survives a reload. The switch turns that listener into the forward; a rollback closes it before the containers start again. A forward's connections wait for a hold of its service too, so moving back to a server that forwards the service holds its requests there as well |
| Forwarding | At the switch each service with domains keeps its old host port on the source as a `server_forwards` row. The source listens there (`node.Proxy.Forward`) from the hold on, and its Caddy keeps routing the service's domains to that port; each connection is piped to the service's active container wherever it is now (`node.Containers.Dial`). The source's held requests go through the forward, and so do the stragglers: DNS caches, records Dock doesn't manage, Cloudflare catching up. Forwards last until the server is removed or the environment moves back to it |
| Copy tool | `dock-sync`, a small static binary dock embeds next to dock-probe and bind-mounts into the two job containers of a pass (`JobSpec.Sync`). `recv` on the target lists its tree, then applies what `send` on the source sends back; the control plane pipes each one's output into the other's input over the existing job streams |
| What differs | Type, size, modification time (ns), mode, owner, link target, device. Hard links stay links. Every file's bytes carry a SHA-256 the receiver checks; a stream cut short fails the pass. Files are written beside their place and renamed in, and the receiver flushes the file system (`syncfs`) before it reports |
| Racy files | In a live pass a file that changed while it was read, or was modified within 2 s of the read (a write in the same clock tick would keep its time), gets time 0 on the target, so the next pass sends it again. Before a live pass reads a file it writes the file's changed pages out: through a memory map only the first write to a page sets the file's time until then, so a later one would keep the time of the copy. The fence makes the final pass exact |
| Deploys | A deploy during a move is accepted and waits ("Waiting for server maintenance") until the move ended, then runs on the server the environment is on, with a host port there. Commands (`dock run`, scheduled jobs) run during prepare and sync, whose copy catches their writes, and are refused only in the hold's few seconds. Backups, snapshots and restores stay refused for the whole move |
| Domains | A service keeps one generated domain per server that serves it: the one under the base domain of the server it is on, and one under the base of each server that still forwards it. The server a service leaves forwards every name it served, and not the ones made since, so its proxy has nothing to reload. A move makes one under the target's base only when the service has none there (moving back reuses its old name), and its clean-up removes any other, so repeated moves don't pile up names. The move's notes list the DNS records to change for domains Dock doesn't manage, which keep working through the forward meanwhile |
| Snapshots | Copied in sync, their rows repointed in the switch transaction, the source's copies removed in the clean-up |
| Drains | `dock server drain <server> [--kind]`, `POST /servers/{s}/drain` (with `dry_run`), the console. A plan first: each environment, its target and its data, with every move's pre-flight. Placement picks a target per project and kind (most free memory among online servers that accept the kind, not draining, counting what the plan already put there), or `--to project=server`. A plan with problems doesn't start. Starting stops the server taking the kind (or any placement). One move at a time; a move a deploy, backup or snapshot keeps from starting is tried again every 15 s; a failed move (its environment stays where it was) pauses the drain for `--resume` or `--resume --skip`; `--cancel` stops after the move that runs. Operators only, audited on the platform; `server_drain` events for operators |
| Removing | A server is removed with its forwards, drains, the moves to and from it and its snapshot rows; the audit log keeps the record. The services it forwarded lose their generated domains under its base domain. Refused while a move to or from it, or its drain, runs |
| Protocol | 21: `run-job`'s `sync`, the routes' `hold`, `forward-listen` and `forward-accept`. A move needs both servers on 21 |

## Why this shape

**A fence, not replication.** Every live migration of files works this way:
copy while running, stop the writer, copy the difference. It is correct for
any program that keeps its data in files, which is all of them, and the
stop is a clean shutdown, not a crash. Postgres streaming replication would
fence in under a second at any size, but it is one engine's answer and
needs a TCP path between servers. The hold budget makes the fence's cost
visible and bounded; replication stays the escape hatch if real databases
don't fit it.

**Our own small copier, not rsync.** rsync would need an image on every
server and a way to drive its protocol over stdio both ways. dock-sync is
about a thousand lines of Go with no dependency beyond x/sys, ships inside
dock like the probe, works
with the job streams the node link has, and adds what rsync's quick check
lacks for live passes: the racy-file rule, a hash per file and a check
pass (of the entries, not the bytes).

**Hold in Caddy, forward from the source.** The source's Caddy is where
requests arrive during the switch and for a while after it, whatever DNS
says. Holding there turns the stop into latency, and forwarding from the
same port means the held requests need no new route: they wait on the
same upstream, which starts answering through the forward. The node link
carries the bytes, so it works from behind NAT and tunnels too.

**One environment at a time.** A drain is maintenance, not a race: one
move's disk, network and failure at a time keeps the blast radius small
and the plan readable.

## Consequences

- A move holds requests for the final copy, a clean stop and a start with
  its health checks: seconds for small databases. WebSockets and SSE
  connections drop once and reconnect.
- A move needs `dock-sync` (`make build`) and protocol 21 on both servers.
- The source keeps forwarding its moved services until it is removed; the
  control plane carries those bytes for remote servers.
- Forwarded connections have a cap of their own, 96 per remote server
  (the ones it accepts and the ones dialed to its containers), apart
  from the 64 dials of the data panel and the stores: neither starves
  the other. Caddy reuses its upstream connections, so that is
  concurrency, not requests, but it also keeps idle ones (up to 32 per
  forwarded port, for two minutes), and each holds a slot while it
  idles. One open connection costs each end about 100 KB.
- Log history of releases before the move stays on the source and goes
  with it when it is removed.
- One migration: `server_drains`, `server_drain_items`, `server_forwards`,
  and the rebuilt `environment_moves` and `environment_move_services`.

## Measured, and follow-ups (2026-11-17)

A real drain on e2e servers (`e2e/drain.sh`: Postgres, Redis, a volume
and stateless apps under GET and POST load) lost no request and no
write. The final copies and the starts in the hold now run side by side
per service. The hold follows the files written during the move,
because a pass sends a changed file whole: a settled 400 MB Postgres
taking writes to a small table held for about 4 s, and a freshly loaded
one held for 13 s (autovacuum rewrote its new table, 1.6 GB copied). A
busy database whose big tables or indexes take writes throughout fails
in sync ("keeps changing faster"). That is safe, but it keeps it from
moving. Two ways out, neither built:

- **Block-level deltas in dock-sync:** the target sends each large
  file's block hashes, and the source sends only the blocks that differ
  (rsync's idea). It works for any engine, at the cost of a dock-sync
  protocol change and reading every changed file on both sides.
- **Postgres WAL catch-up:** a base copy, then WAL replay on the target
  (the archiving of ADR 0093's point-in-time recovery), then a hold just
  long enough to replay the tail. It is the escape hatch "Why this
  shape" names, and the better path for Postgres.

## Amendment (2026-12-26): changed blocks

dock-sync has the block-level deltas named above.

- **Who hashes, and when.** A pass walks as before. Instead of sending a
  changed file of 128 KB or more that the target has too, the source asks
  for its sums. After the walk the target reads those files and answers
  with a 64-bit sum of each 8 KB block, while the source reads its own and
  sends the blocks that differ. Both sides read at once, so the hold pays
  for the slower of the two. Sums aren't kept from the live passes: the
  source has to read its changed files in the hold in any case.
- **In place.** The target writes the blocks into its file and reads the
  rest back for the SHA-256 of the whole file. A copy beside it would
  write the whole file in the hold and need its size in free space. The
  target is no truth until the switch.
- **A pass that ends halfway.** The next pass and the check compare size,
  time, mode, owner and links, never bytes, and a later move finds the
  volume a failed one left. So a file gets the source's time only once its
  bytes are on disk. Until then it has a time no source has: a whole file
  gets that before it is put in place, and the files to patch get it, with a
  flush (`syncfs`), before the first block is written. The flush at the end
  of the pass is followed by the source's times, which the check pass
  flushes before the switch. A pass also flushes and sets times after about
  every 100,000 files, so the list of files that wait stays under 16 MB, and
  when it fails halfway, so the next one skips what arrived. That last flush
  can't be killed: a final copy that `max_hold` ends on a slow disk can hold
  requests for up to about 30 s more. After a power
  cut the files that waited go again: large ones as patches of the blocks
  they have, the others whole. After a flush that
  fails every file on the target gets another odd time and goes whole: the
  page cache may show blocks the disk doesn't have, and a patch would keep
  them. A file system that keeps whole seconds (ext3, ext4 with 128-byte
  inodes) could give a half-patched file the source's time, so the target
  tries it on an unnamed file (`O_TMPFILE`) and takes whole files when the
  time comes back changed or it can't try. Linux reports write errors to
  `syncfs` from 5.8 on.
- **Whole seconds.** Volumes can't move to a file system that keeps those
  from one that keeps nanoseconds, with or without blocks: the check compares
  times, so it would find differences. The target refuses in the first pass,
  before anything stops.
- **A wrong result.** The sums (two CRC-32s) only choose blocks. A patched
  file that misses its SHA-256 goes whole in the same pass.
- **Compression.** From the sums on, the source's stream is deflated at
  the fastest level: a fifth of the bytes for that Postgres. It costs time
  only when a large file changed all over and the link is faster than
  about 1 Gbit/s.
- **Versions.** The target's list says it answers questions about blocks.
  Without that the source sends whole files, so any mix of versions works
  and the node protocol stays as it is.
- **The budget ends the final copy.** Whole files made the live passes
  slower than the final one. Now they can be faster: a Postgres writes its
  dirty buffers when it stops. So the final copy ends at `max_hold`, and
  the move rolls back.
