# Performance

"Lightweight" and "Fast" are product pillars: the daemon shares a small
server with the apps it hosts, so every megabyte and every wake-up it costs
is taken from them. These rules apply to every change, by people and agents
alike. `make perf` checks the budgets. CI runs the same checks on every
pull request as two jobs (`make perf-artifacts` and `make perf-bench`,
with `-soft-timing`) and posts the results as a comment on it (the
`perf-comment` job), updated on each push. A change to the UI alone
(`scripts/ci/changes.sh`) runs only the binary and UI checks, and no
benchmarks, and the analytics and trace stores are measured only when
what they are built from changes. On shared runners timing
budgets only warn, while sizes, memory and allocations still fail, so a
**warn** row in that comment is a regression to fix, or to explain in the
PR, before merging: a benchmark's time warns there only when it is
slower than the base revision's on the same runner (below). Timing is
enforced by running `make perf` locally.
A pull request that raises a budget (a limit here or in scripts/perf,
or a baseline re-recorded higher, which the comment shows as a warning
against main's) names it in its description with the reason.

## Budgets

Checked by `make perf` ([scripts/perf](../scripts/perf)). Product
targets are in [experience](experience.md#performance-targets); the
budgets keep headroom below them. Dock is measured with `GOMAXPROCS=4`,
a small server, so a runner's core count doesn't move its memory. The
daemon is measured with analytics turned on.

"Measured" is CI's `perf-artifacts` job on `main` at 226b1597
(2026-11-10), a shared 2-CPU runner: timings there are slower and noisier
than on a quiet machine.

| What | Budget | Measured |
|---|---|---|
| Daemon idle memory | ≤ 27 MB anonymous RSS, the median of seven starts | 24.4 MB (2026-12-24, dev VM: 23.6 to 25.1) |
| Daemon idle CPU | ≤ 2 clock ticks in 30 s | 0 |
| Daemon idle wake-ups | ≤ 0.2/s, plus 0.2/s per open SSE stream | 0.00/s; 0.60/s with 20 streams |
| Daemon memory with SSE clients | ≤ 27 MB plus 0.15 MB per stream (29.9 MB with 20) | 25.9 MB with 20 streams (same run) |
| CLI start-up (`dock context list`, `dock --help`) | ≤ 20 ms median (target 50) | 10.5 ms, 11.4 ms |
| API read p95, 8 concurrent clients, seeded (60-service project) | ≤ 20 ms | 0.35-8.2 ms (the project overview is the slowest); with a staged change, overview 8.2 ms and changes 4.5 ms |
| UI initial JS (entry + modulepreloads, gzip) | ≤ 200 KB | 168.9 KB (24 files) |
| UI initial JS as the daemon serves it | ≤ 200 KB on the wire, cacheable | 164 KB, then 0 (immutable) |
| UI initial CSS (gzip) | ≤ 30 KB | 13.9 KB |
| UI initial fonts (preloaded or declared by the initial CSS, woff2 as shipped) | ≤ 100 KB | 63.6 KB (Inter and JetBrains Mono, Latin subsets) |
| UI fonts (all font files) | ≤ 150 KB | 63.6 KB |
| Binary size (`bin/dock`, UI and dock-probe embedded) | ≤ baseline + 3.4% (74.0 MB; it was 3%, 73.7 MB, until 2026-12-25: main was at the limit, and saying what a domain is missing, with home names and their certificates, adds 0.2 MB) | 71.6 MB (2026-12-23, the baseline re-recorded with an organization's environments, which add 0.1 MB; main had drifted to +2.9% before them, without a new dependency): measure before adding a dependency; CI's perf comment on every pull request has the current size |
| Go benchmarks | ns/op ≤ baseline + 30%, allocs/op ≤ baseline + 3% (+2); a rise past 1% (+2) warns | see `scripts/perf/baseline.json` |

`make perf` also prints, without a budget, the daemon's memory after
seeding and load (63.7 MB) and the gzipped JS of every route (727 KB in
172 files).

Memory is anonymous RSS (`RssAnon`): what the process really costs, without
the mapped binary. The daemon runs with `GOMEMLIMIT=64MiB` as in
`deploy/systemd/dock.service`.

**Transparent huge pages.** On a kernel with THP set to `always` (as on
this project's dev VM and CI runners, Debian 13), the daemon's memory used
to sit partly on 2 MB pages it fills sparsely: 16 to 20 MB of a ~30 MB
RSS was huge pages, more or less depending on how fragmented the
kernel's free memory was at that moment. That is why idle RSS swung
between about 25 and 32 MB for the same binary, in no order of code or
load (a side-by-side or one-after-another median read the same). `dock
serve` and `dock node` turn THP off for their own process
(`PR_SET_THP_DISABLE`) and execute themselves again, so every page is
small from package init on (cmd/dock, `withoutTHP`): 25.3-26.5 MB with
no huge pages where main read 30.5-30.9 MB, at about 15 ms of
start-up. The flag is inherited, but what the daemon starts on the host
is short-lived (the build plan child, dock-probe's check, iptables);
Caddy, cloudflared and the stores run under systemd or Docker. A reading
past the budget with `AnonHugePages` above 0 in `/proc/<pid>/smaps_rollup`
means that start-over didn't happen.

The idle reading is the median of seven daemons started side by side
(`idleStarts`). Without huge pages one daemon's RssAnon is flat through
its window and through a forced GC; what is left between starts (up to 2
MB, which the median of seven brings down to about 0.25 MB) is what
start-up left in SQLite's C heap (each pool connection's schema copy,
page cache and prepared statements), which modernc never gives back. The
budget keeps about 2 MB above main's typical median, so a reading past
it is growth, not noise: find what grew before raising it (and say why).

The API's schemas are the part of the Go heap that grows with every
operation. The daemon keeps those of requests, which validation needs,
and of its few streams. What the other operations respond with (another
7 MB of RSS) is read by the OpenAPI document alone, so the daemon builds
that the first time somebody asks for it. It keeps the document from then
on, at about 60 MB in all.

### Dock Analytics' store

`dock-analytics` runs in its own
container on the analytics server, so it has budgets of its own. The
`analytics` check builds it (`make build-analytics`, CGO), seeds 1M
events (a busy site's year, plus most page loads' Web Vitals and 1% with
an error) and runs it with the container's settings.

Measured as above (CI, 2026-11-10); a timed row shows its slowest range.

| What | Budget | Measured |
|---|---|---|
| Browser script `/_dock/a/s.js`, gzipped | core ≤ 2 KB; errors and Web Vitals ≤ 2 KB more | 1.2 KB; 0.8 KB more (whole-line comments are stripped when it is built) |
| Session recorder `/_dock/a/r.js` (sampled page loads of sites that record), gzipped | ≤ 50 KB | 22.9 KB |
| Idle memory, after start | ≤ 60 MB anonymous RSS | 46.2 MB |
| Idle CPU, wake-ups | ≤ 1 tick in 30 s, ≤ 0.1/s | 0, 0.03/s |
| Dashboard p95, 1M events, every range | ≤ 100 ms | 42 ms (a year) |
| Filtered dashboard p95, 1M events, up to 30 days | ≤ 200 ms | 42 ms |
| Filtered dashboard p95, 1M events, a year | ≤ 400 ms | 166 ms |
| Ingest over HTTP, batches of 1,000 | ≥ 5,000 events/s | 37k events/s (a batch writes up to three tables) |
| Errors and Web Vitals views p95, 1M events, every range (error groups with their series; vitals overall, by page and device, and LCP over time) | ≤ 200 ms | 119 ms (a year) |
| Goals and funnels p95, 1M events, every range (five goals and a three-step funnel) | ≤ 200 ms | 74 ms (a year) |
| Sessions and journeys p95, 1M events, every range (a page of 50 sessions with their replays and the newest one's events; four-step paths) | ≤ 200 ms | 130 ms (a year) |
| Pages or Events view p95, 1M events, every range (100 pages with their visitors per day and LCP; events with theirs, the range before and one event's properties) | ≤ 200 ms | 153 ms (a year, Pages) |
| Users or Retention view p95, 1M events, every range (100 people with their first seen and one person's days; cohorts by day, or by week past 16 days) | ≤ 200 ms | 141 ms (a year, Users) |
| Peak anonymous memory through all of it and 10 s past the ingest burst | ≤ 512 MB (the container's limit) | 220.8 MB (VmHWM 263.8 MB; #285) |

The peak is anonymous RSS, polled every 100 ms (`scripts/perf/peak.go`),
because the containers have no swap: anonymous memory is what the limit
kills for, while the mapped binary and file pages are reclaimed first.
VmHWM, which counts those too, prints beside it. VmHWM moved with the
runner, not the code: 407 to 480 MB on 2026-11-11's busy runners (and
363 vs 449 MB for the same code on two runs), about 250 MB on the dev
VM and 264 MB on #285's run; why is not pinned down. The
sampling runs 10 s past the ingest burst, since DuckDB keeps growing
after it (195 to 244 MB anonymous in one local run).

DuckDB holds memory outside its `memory_limit` (freed operator memory,
exact distinct counts), so the store runs one query at a time with a
192 MB limit, counts filtered visitors with HyperLogLog, and gives memory
back after a query that leaves it above 192 MB and a minute after its
last request (`Store.Trim`). It returns freed memory in 4 MB steps
(`allocator_bulk_deallocation_flush_threshold`), so one long query stays
near the limit too. Sessions and Users pick a page by counts, which can
spill to disk, before they read the rest about it, and Journeys reads
its range in slices; `TestYearInLittleMemory` keeps a year of them
within a small limit. Pages adds up daily rollups, so a year of a busy
site (17M events) takes 0.3 s instead of 3 s; with filters it still reads
every page view.

### The trace store

`dock-analytics traces` keeps spans for tracing over OTLP in a DuckDB
database of its own (`traces.duckdb`), in its own process and container
beside the analytics store, so the two never share a container's
headroom: bursts of writes grow DuckDB's memory past its
`memory_limit`, and in one process a trace backlog on top of analytics
went past the 512 MB limit on CI. It runs with `memory_limit` 128 MB, one
query at a time and `GOMEMLIMIT=48MiB`, in a 512 MB container. The
`traces` check seeds 2M spans (a week of a service at about 3 spans a
second) and a service's 2,000 series of app metrics for the week (the
cap, a point a minute each: 20M points), and runs it with those
settings.

Measured on CI's run of the pull request that added it (#212,
2026-11-11), until `main` has run it.

| What | Budget | Measured |
|---|---|---|
| Idle memory, after start | ≤ 40 MB anonymous RSS | 27.1 MB (8.0 MB on an 8-core VM) |
| Idle CPU, wake-ups | ≤ 1 tick in 30 s, ≤ 0.1/s | 0, 0.00/s |
| A service's list p95, newest, slowest and filtered, up to 7 days | ≤ 60 ms | 29 ms (7 days) |
| A service's calls to one host, refused or all, p95, up to 7 days | ≤ 120 ms | 60 ms (on a busy machine) |
| The org's errors over 18 services p95, up to 7 days | ≤ 120 ms | 48 ms |
| Opening a trace p95, with its time or without | ≤ 30 ms | 9 ms |
| Span ingest over HTTP, batches of 1,000, the slower of two loads of 100k | ≥ 15,000 spans/s | 24.4k spans/s |
| Metric point writes over HTTP, batches of 1,000, 100 minutes of 2,000 series | ≥ 50,000 points/s | 113k points/s (locally) |
| App metrics dashboard p95: the list and a chart of each of 12 metrics of a service at the 2,000-series cap, 1h, 24h and 7d | ≤ 600 ms | 428 ms (24h, locally) |
| One app metric split by an attribute p95 (a histogram's p95 by route), 1h, 24h and 7d | ≤ 100 ms | 86 ms (24h, locally) |
| Peak anonymous memory through all of it and 10 s past the ingest bursts | ≤ 512 MB (the container's limit) | 314.3 MB (VmHWM 355.0 MB; #285) |

Spans go in one table per UTC day (dropping a day is the retention, with
no delete scan). With 10M seeded spans over a week (32 bytes a span on
disk, seeded at 247k spans/s): a service's list takes 2 to 18 ms up to a
day and 7 to 70 ms over the week (slowest first is the slow one), the
org's errors 3 to 93 ms, opening a trace 3 ms with its time and 8 ms
without. A list is two queries: the page by start and duration alone,
then its columns within the box those span. Selecting more columns in
the first, or looking the page up by trace IDs over the whole range,
cost two to ten times as much. Writes at full speed take the store to
250 to 300 MB over 600k spans whatever its `memory_limit` (64 to 128 MB
tried), and CI's runs of the check peaked at 304 to 387 MB, hence the
container's 512: 384 MB was set from the first runs and failed on the
fourth.

App metrics go in tables of their own in the same database: a day's
points in one table per UTC day, rolled up into hours on the next day's
first write (kept 90 days), and a table of series. Charts in steps of
an hour or more read the hours: before day-end rollups, a week's
dashboard re-aggregated every minute point and took 10 s. A point
takes about 19 bytes on disk (2,000 series for a week: 380 MB): its
series is a dense number, not its 8-byte hash, and a histogram's 20
counts are one list, NULL for gauges and sums. As a hash and 20
columns every row paid for, a point took 32 bytes. Seeding writes
530k points a second.

### Traffic switches

A switch to a new release rewrites the service's upstream file and loads
an unchanged config, which Caddy answers without a reload. Caddy reads that
file on every request. That cost is Caddy's, fixed by its version and
the one file read per request, so it has no budget: measure it again
when Caddy is upgraded, or when anything else would read a file per
request. Dock's own part is benchmarked: `BenchmarkRender` with
`keyed` (one more allocation per route than a static upstream) and
`BenchmarkApplyRoutesSwitch` (a cutover on a server with 450 services:
one synced file write and an unchanged load, about 4,200 allocations;
its time is the disk's fsync).

| What | Measured |
|---|---|
| Requests dropped by switches | 0 of 154,527 over 50 swaps under 32 clients, where reloads dropped 22 of 188,591 (`TestIntegrationSwapUnderTraffic`, keyed and reload) |
| Caddy CPU per proxied request | 18.3 µs with the file, 16.3 µs with the address in the config: a trivial backend, 16 clients, 200k requests, Caddy 2.11.7 on the dev VM (2026-11-17) |
| Request latency | p50 0.4 ms either way; saturated throughput 7-13% lower with the file |

## Running it

```sh
make perf                        # builds the UI, dock and dock-analytics, checks everything
make perf-bench                  # only the Go benchmarks; builds nothing
make perf-artifacts              # everything but the benchmarks (CI's perf-artifacts job)
make perf PERF_FLAGS='-checks daemon,ui'      # only some checks: binary,cli,daemon,served-ui,ui,bench,analytics,traces
make perf PERF_FLAGS='-skip bench'            # all but some
make perf PERF_FLAGS='-idle 5s'               # shorter idle windows while iterating
make perf PERF_FLAGS='-soft-timing'           # timing budgets warn instead of failing (CI)
make perf-baseline               # re-record binary sizes and benchmarks
go run ./scripts/perf -update-baseline -rerecord 'BenchmarkFoo$|BenchmarkBar'  # re-record only these rows
go test -run '^$' -bench . -benchmem ./internal/core   # one package's benchmarks
```

Dock's daemon and the analytics and trace stores are checked side by
side: start-up, seeding and anything timed run one at a time, while idle
windows and waits overlap (an idle window counts only its own process's
CPU, wake-ups and memory). The CLI's start-up and the benchmarks run
alone.

- **Benchmarks** live in `*_bench_test.go` files; `make perf` runs every
  benchmark of each package that has one. They cover the hot paths: project overview, service and release
  lists, audit log, variable resolution, event bus fan-out, SSE writes,
  Caddy config rendering, source packing, `dock.toml` parsing, prepared
  SQLite queries, the retention pass, the alert engine's event handling,
  the access check for login-protected services, traffic counting, a
  site dashboard's deploy markers (`BenchmarkListSiteDeploys`), a status
  page served from its cache, rendered and read (`BenchmarkStatusServe`,
  `BenchmarkRenderStatusPage`, `BenchmarkStatusPage100`), and
error issues (`BenchmarkAssembler` and `BenchmarkErrorFollowerLine`, a
log line without an error: 130 and 80 ns, no allocation;
`BenchmarkErrorsWrite50`, a tick's write of 100 issues; `BenchmarkListErrors`,
the errors page of 50 services and 200 issues),
the analytics ingest and spool (`BenchmarkIngestEvent`,
`BenchmarkAppend`: 4 µs and 6 allocations an event, budget 20 µs;
`BenchmarkIngestError` and `BenchmarkIngestVitals`, 5 µs;
`BenchmarkIngestReplay`, 27 µs and 1 KB allocated for a 20 KB replay
chunk, `BenchmarkIngestReplayMax` 3-10 KB for a full 384 KB one: bodies
and lines come from a pool of their own) and the
forwarder's error counting for alerts (`BenchmarkWritten` in `internal/core/sitewatch`), and
masking secret values in logs (`BenchmarkRedactLine`, `BenchmarkRedactBuildLog`), a deploy diagnosis's rules (`BenchmarkDiagnoseRules`, ~20 µs), and image scanning's hook on every build, deploy, wake and move (`BenchmarkScanBusy`, 47 ns, no allocation), a match's write (`BenchmarkScanFindingsWrite`) and the Images page (`BenchmarkListImages`, 0.18 ms for 180 live releases; `BenchmarkListImagesIgnored`, 0.45 ms with 20 ignores in force), and the trace ingest (`BenchmarkIngestProto512`, an SDK's batch of 512 spans with their attributes: about 3 µs and 28 allocations a span, token, decoding, caps and masking included; `BenchmarkIngestMetrics`, an export of 256 metric points: about 0.7 µs and 6 allocations a point). Put
  a package's benchmarks in a `*_bench_test.go` file, which is how `make
  perf` finds them, loop with `b.Loop()` (`TestEveryBenchmarkRunsInPerf`),
  seed realistic data (the core
  benchmarks use a 60-service project), and add one for every new hot
  path.
- **Comparing across machines.** A fixed pure-Go workload is timed next to
  the benchmarks; ns/op is compared relative to it, so a slower CI runner
  doesn't read as a regression. The fastest run counts (noise only
  adds time). A check runs every benchmark once (200 ms), and one
  over budget 5 times more (alone, not its whole package) before it
  fails.
  One number can't stand for every kind of code, though: GitHub's
  runners time the workload about as fast as the baseline's machine but
  tight, allocation-free loops 1.5-2.8x slower (`BenchmarkDrainEnqueue`
  14 ns there, 5 ns on the dev VM), so after CI moved to them (#344)
  the same nine rows warned on every pull request. So a benchmark over
  its timing budget is also timed at the base revision (`-base-rev`) in a
  temporary worktree on the same machine, and its time is judged against
  that: it is over only when the code got slower. The base is `HEAD^1` in
  CI and `origin/main` for a local `make perf`. The nightly run on the
  dev VM (`e2e/nightly.sh`, which reports a failure like a scenario's)
  takes `-base-rev recorded`: each benchmark against the commit its
  baseline time is from, so a slowdown spread over several changes shows
  within a day. The speed row names the machine's CPU.
  Benchmarks named `parallel=` depend on core count, and those named
  `io=` (a `b.Run("io=files", ...)` around the loop) on the disk and
  other jobs' I/O; both are gated on allocations only. A benchmark whose
  time is mostly SQLite writing to disk is `io=` too:
  `BenchmarkUptimeRecord/io=sqlite` reads 13 µs with its database on
  tmpfs and 38-54 µs on a shared disk (WAL writes, checkpoint fsyncs),
  and the same code read anywhere from 16 to 60 µs on CI. API latency budgets scale with the same factor on
  machines slower than the baseline's.
- **Allocations gate, timings warn.** Allocations barely vary (a
  run moves under 2%, most under 0.5%), so they fail CI past
  3% (+2) of the baseline, on shared runners too, and any rise past 1%
  (+2) warns. Fix such a rise or re-record it in the pull request that
  made it, with the reason: a looser gate let small rises add up unseen
  (BenchmarkCoreReads/Changes went 6884 → 7772 under a 15% gate, 855 of
  them from error text #366 built for every variable reference), and
  then the next change that adds a little fails on the sum (#307 and
  #306 took `BenchmarkNewAPI` 38 allocations over after each passed).
- **Updating the baseline.** When a change makes something slower on
  purpose, or a new benchmark is added, run `make perf-baseline` on a quiet
  machine and commit `scripts/perf/baseline.json` with the change, saying why
  in the commit message. Never update it to silence a regression you didn't
  mean. For a few rows, `-rerecord PATTERN` re-measures only the
  benchmarks it matches and keeps everything else; it scales their times
  to the baseline's calibration and keeps a time that got slower by less
  than half the ns tolerance, or faster by less than all of it. Don't edit rows by hand: an unscaled time drifts from the
  calibration (BenchmarkCheckEnvShadowed was recorded 47% fast that way),
  and the warn rows it leaves on every pull request hide real ones.
- **Waivers.** `baseline.json` lists checks known to be over budget, with
  the reason and the fix. They are reported as `waived` instead of failing.
  Add one only for a pre-existing problem that has an owner, and remove it
  with the fix (`make perf` says when a waived check passes).

There are no waivers at the moment.

## Idle means idle

An idle daemon does nothing: 0 CPU and almost no wake-ups. Live data is
event driven: Docker's event stream, the in-process event bus and SSE.

- The statistics tick (below) is the one always-on periodic job; alerts,
  retention and the other per-minute work ride on it. The only
  other always-armed timer is the backup scheduler's, which fires once a
  day. `make perf` measures idle windows
  between two ticks and budgets the tick with `BenchmarkStatsTick50`.
- No polling, tickers or timers without an entry in the table below with
  its interval, when it runs and what it costs (`TestEveryTimerIsListed`).
- Periodic work runs only while it has a reason to (a deploy in progress, a
  domain waiting for DNS, a client connected), and stops by itself.
- Prefer a timer to the next deadline over a fixed ticker; prefer backoff
  over a fixed retry interval.
- Resource stats and logs are read only while someone is viewing them.
- Log followers have no timer: each running service container has one Logs stream,
  which blocks until the container writes. Every line is read for
  errors as it arrives (`BenchmarkErrorFollowerLine`: a lock and a byte
  scan, no allocation); found errors wait in a bounded sink for the
  statistics tick, which writes them. A remote server's lines cross its
  node link, one HTTP/2 stream per container, at most 150 per server
  outside environments with drains.
- Status pages have
  no timer: an uptime, alert or sleep event, or an incident's change,
  adds one to a generation counter, and a page (its incident pages,
  history and feed alike) is rendered only when someone views it after
  a change (at most once every 5 s) or a minute after its last render.
  A view is served from gzipped bytes in memory, without a query. An
  uptime_down or crash loop alert opening costs one indexed query for
  the components it would draft an incident on.
- Maintenance windows start and end on the statistics tick:
  with none scheduled or in progress, the step is one zero-time check.
- Traffic counting has no timer: the counter blocks on its UDP socket until Caddy sends a
  line, and the stats tick drains it. Caddy never waits for it.
  `BenchmarkCounterAdd` is the cost per request, `BenchmarkTrafficTick50`
  the tick's traffic step. Each line carries the user agent for the bot
  counts; the counter matches it through a bounded cache (4,096 user
  agents, about 25 ns a hit, 6.5 µs a miss: `bots.BenchmarkMatchBrowser`)
  and counts at most the catalogue's bots per hostname.
- Outgoing requests are counted from spans the trace ingest decodes
  anyway: a few map lookups per client span and, between two drains, at
  most 600 hosts and 2,000 paths a server. The tick's step
  (`BenchmarkOutgoingTick50`) runs only for servers whose apps sent
  spans, and a service has at most 200 hosts and 1,000 paths an hour.
- Crawler rules run in Caddy (`dock_crawl`), only on routes whose site
  slows or blocks something: one lower-casing of the user agent and a
  substring check per catalogue line up to the last ruled bot, about
  1 µs and one allocation a request (`crawl.BenchmarkCrawlBrowser`). A
  slowed bot's count is a map entry for the current minute; the map
  starts over each minute, with no timer.
- Release checks run when an operator opens the console or runs `dock update`, and are
  reused for 15 minutes. Nothing checks in the background.

Everything periodic or retried on a timer: in the daemon (control plane
and node), the CLI, the analytics store and the browser. A Go file that
calls `time.NewTicker`, `Tick`, `NewTimer`, `AfterFunc` or core's
`afterCaught` is named in a row's Where column (`TestEveryTimerIsListed`
in `scripts/ci/checks` fails otherwise); a bare file name there is in the
directory of the path before it. A `context.WithTimeout` or a
`time.After` in a select bounding one call is not listed.

| What | Where | Interval | Runs only while | Cost |
|---|---|---|---|---|
| Statistics tick | `internal/core/stats.go` | 1 min, on the minute | always | a few file reads per server and container, plus one `memory.stat` per systemd unit and container for the memory breakdown (`BenchmarkHostStats`), one transaction, one `usage` event per server and per environment (`BenchmarkStatsTick50`) |
| Traffic on the tick | `internal/core/traffic.go` | with the statistics tick | always | one drain per server; with requests, one transaction and one `traffic` event per environment (`BenchmarkTrafficTick50`, ~14 ms on CI for 50 busy services and their 2,500 paths, each with its errors and ten latency buckets since #278); at each new hour a trim and prune |
| Shared databases that are behind | `internal/core/shareddb/shareddb.go` | 1 s after a failure, doubling to 1 min; two timers in all, whatever the number of servers | one can't be brought up to date, or a database in it that nothing uses any more (a closed preview's, a failed move's copy) can't be deleted; ends when that works, or the shared database is archived | an indexed read or two and a connection per server; one that doesn't run costs the reads |
| Alerts on the tick | `internal/core/alerts.go` | with the statistics tick | always | in memory: disk, memory and CPU use (from the samples just taken) and offline time per server, quiet crash loops, and a pass over the open alerts for those that stayed clear for `[alerts] settle_minutes` (one indexed write and its notifications per alert that resolves); one reminder query only while alerts are open (part of `BenchmarkStatsTick50`). Connection alerts (Cloudflare, GitHub App, storage, registry) have no timer: they open and resolve on calls Dock makes anyway |
| Outgoing requests on the tick | `internal/core/outgoing/outgoing.go` | with the statistics tick | always; without spans since the last tick, one empty drain per server | one drain per server; with counts, two indexed reads and one transaction per server (`BenchmarkOutgoingTick50`, ~10 ms for 50 services that each called 5 hosts and 25 paths); every five minutes one indexed read of the last hour's points for the alerts (~4 ms for 50 services with 5 hosts each, ~0.2 s with 200 each), and for a service that made 1,000 requests in it two reads of its week, at most twice an hour; at each new hour two reads and a prune |
| Error issues on the tick | `internal/core/errors_logs.go` | with the statistics tick | always | in memory: ends errors that waited 2 s for their next line (a lock per follower) and expires day-old error alerts; with errors since the last tick, one transaction of a few indexed statements per issue (`BenchmarkErrorsWrite50`, ~2.6 ms for 100 issues in 50 services) an alert per new or regressed issue (at most 3 open per service), and for the ongoing issues counted one query for those with 20 errors in the last two hours and one summing their week, so only an issue at 10 times its usual rate has its hourly counts read; open spike alerts are checked once an hour. A minute without errors writes nothing |
| Sleep pass on the tick | `internal/core/sleep.go` | with the statistics tick | an environment may sleep or is asleep; with none, one map length check | in memory: the environments of services with requests this minute start their idle time over, then one map walk (`BenchmarkSleepPass50`, ~1.2 µs, no allocation for 50). For an environment idle past its setting, in the background: two indexed reads, one `OpenRequests` (Caddy's admin API) and, if nothing is open, the sleep: a transaction, a route load and a `docker stop` per service |
| Wake hold | `internal/node/caddy/wake.go` (`WakeHandler`), on the control plane and on nodes | once per held request: 3 s for a page load, 30 s otherwise | a request reached an asleep environment's wake check | one timer and a channel wait per request, at most 256 per environment; on a node, one wake event over the link per environment at most every 2 s. The wake itself is one per environment however many wait: a `docker start` and the deploy's health check per service, a transaction and a route load |
| Maintenance windows on the tick | `internal/core/status_maintenance.go` | with the statistics tick | a status page's maintenance window is scheduled or in progress; with none, one zero-time check | one time comparison with the next boundary; at a boundary a transaction per window, a reload of the windows (one query) and the alerts it held sent |
| Host checks on the tick | `internal/core/hostchecks.go` | with the statistics tick; a check per server about once a day, and on Check now | always; with none due, a mutex and one time comparison per online server, no query | in the background: one `check-host` call to the server, which reads a few config files and `/proc/net/tcp`, lists running containers once and runs `apt-get --simulate dist-upgrade` (about a second of CPU, in the daemon's cgroup); then one read and one write of the server's row, a dismissals read and its alert |
| Health restarts on the tick | `internal/core/health.go` | with the statistics tick | always | in memory: one map walk; for an unhealthy service whose backoff ran out, an inspect, two queries and a restart |
| Outside heartbeat on the tick | `internal/core/heartbeat.go` | with the statistics tick; a ping every 1 to 60 min (default 5) | an operator set a heartbeat; with none, or none due, one mutex and a time comparison, no query | one GET in its own goroutine (15 s at most, no retries, no idle connection kept), its outcome kept in memory; the setting is read once on start. A node's "control plane unreachable for 5 minutes" log line has no timer either: the reconnect loop checks when it wakes for its backoff |
| Ongoing health probe | Docker, inside each app container (`cmd/dock-probe`) | 30 s per container (`health_check_interval_seconds`); 2 s during a start period | a service with something to probe runs | one exec of dock-probe by Docker: a connect and at most one HTTP request, ~4 MB for a few ms in the app's cgroup. Nothing in the daemon: it reads the result from Docker's event stream |
| WAL archiving (point-in-time restore) | Postgres's `archive_command` (`dock-probe wal-push`) and the archiver sidecar (the dock binary, `dock __wal serve`), next to each database with it on | per finished WAL segment, at most one a minute while the database writes (`archive_timeout` 60 s); the archiver's health check every 30 s | a Postgres database with point-in-time restore on | one upload of the segment (gzip, sealed, one S3 PUT) by the archiver, ~20 MB of memory in its own container; a health check reads `pg_wal/archive_status`. Measured on e2e servers (`e2e/pitr.sh`): an idle database uploads nothing, and its archiver takes about 0.13% of a core (the health check) and 10 MB. Nothing in the daemon: health arrives as Docker events, the window is read from the archiver when the Backups page asks (turned off, or stopped with no archiver left, from one listing of the generation in the bucket) |
| Retention pass | `internal/core/retention.go` | at most hourly, on the statistics tick | always | three indexed reads when nothing is due, and three indexed statements on error issues (quiet ones resolve, old resolved ones and counts go), one indexed delete of deploy diagnoses past `build_log_days` (`BenchmarkRetentionPass`, ~50 µs); otherwise batches of 200 deletes, 10 per kind. In the background, one service ID list and one `prune-logs` call per online server: a directory listing per service with log history |
| Purge of deleted services' traffic counts | `internal/store/service_counts.go`, from `internal/core/retention.go` | after a project or environment is deleted, and with the retention pass; between batches a pause as long as the batch took | always; ends when nothing is left or Dock stops | per table (seven) one seek per service that has counts, about 3 ms in all with 600 services; for deleted services, transactions of 2,000 rows, tens of ms each, in the background |
| Disk prune | `internal/core/images/prune.go`, `internal/core/retention.go` | at most hourly per server, on the statistics tick, and after an archive (images only) | a server's Docker disk is past `prune_disk_percent` | one query of the server's releases, an image and container list and removals, a job sizing and removing the scanner's leftovers and a BuildKit prune on builders, in the background |
| Alert grouping window | `internal/core/alerts/channels/deliver.go` (`Deps.GroupWindow`) | once, 10 s after a channel's sender starts | a webhook or Slack alert channel got a notification while nothing was queued for it; the sender exits when its queue is empty | one one-shot timer per channel with something queued; then everything queued goes out as one group (Slack: one POST for all of it; a webhook: one POST per notification) |
| Alert delivery retry | `internal/egress/retry.go` (`Retry`, with `deliveryBackoff`) | 0, 10 s, 1 min, 5 min, 15 min | a channel, or a status page's update hook, has something queued | one HTTP POST per attempt; a Slack channel's group is one delivery, retried as one. Email channels queue in Dock's email outbox instead |
| Log drain batch | `internal/core/logdrains/drain.go` | once, 1 s after a sender starts on a batch (sooner when 1,000 lines are queued) | a log drain has lines queued; the sender exits when its queue is empty | one HTTP POST, or one syslog write, per batch of up to 1,000 lines; per line a follower pays one non-blocking enqueue per drain (`BenchmarkDrainEnqueue`) and the sender one encode (`BenchmarkDrainEncodeHTTP`, `BenchmarkDrainEncodeLoki`, `BenchmarkDrainEncodeSyslog`, per 1,000 lines). The HTTP client keeps one idle connection per drain host, closed 90 s after the last batch |
| Log drain retry | `internal/core/logdrains/drain.go` | 1 s, doubling to 1 min | a log drain's endpoint fails; new lines past its queue (10,000 lines, 4 MB) are dropped and counted meanwhile | one delivery attempt of the same batch |
| Live statistics | `internal/core/stats.go` | 3 s | someone watches a server or service live | the same reads for what is watched |
| Live container list | `internal/core/servers.go` (`ServerContainersLive`) | 10 s | someone has a server's Containers section open in a visible tab | one container list on the server and one cgroup read per running container; a container with no earlier sample is read again 500 ms later for its CPU |
| SSE heartbeat | `internal/api/streams.go` | 25 s | an SSE stream is open | one small write per stream |
| MCP keep-alive | `internal/mcpkit/server.go` | 25 s | an MCP call runs whose client takes an event stream | one small write per waiting call |
| Domain DNS/TLS checks | `internal/core/domains.go` | 5 s, backing off to 5 min; every 2 s for the first minute after a domain's Cloudflare record becomes ready (`routeReady`) | a domain is pending | a DNS lookup and TLS dial per domain; for one not yet verified, a TXT lookup from the control plane instead. A domain whose Cloudflare record isn't ready gets two indexed reads and no lookup; once it is, an NS lookup of its zone and one question to the zone's name server, then one HTTPS visit |
| Cloudflare queue | `internal/core/cloudflare_queue.go` | once, at the earliest retry (5 s, backing off to 5 min per row); after a 429, at its `Retry-After` (5 min without one) | a tunnel or a domain through one is pending a retry; otherwise it sleeps until kicked | one to five Cloudflare API calls per row, one at a time |
| DNS record queue | `internal/core/dnsconn/worker.go` | once, at the earliest retry (5 s, backing off to 5 min per row); after a 429, at its `Retry-After` (5 min without one) | a domain from a DNS provider's zone is pending a retry; otherwise it sleeps until kicked | one read of the records at the name, then one call per record type to add and one to remove, per row, one at a time |
| Certificates (wildcards and uploads) | `internal/core/wildcards.go`, `certificates.go` | once, at the earliest wildcard renewal (a third of a certificate's lifetime before it ends: 30 days for a 90-day one), retry (5 min doubling to 6 h) or expiry, or an uploaded certificate's next expiry stage (30 and 7 days before it ends, and the end) | a direct server's base domain is in a platform DNS zone (Cloudflare or another provider), or an org uploaded a certificate; without either there is no timer, and it fires weeks apart (years, for a long origin certificate) | for a wildcard, one ACME order: two TXT records, a 2 s check of the zone's name servers for at most 2 min (`acmedns.WaitTXT`, only during an order), the CA's validation, a route load on the base's servers; for uploads, two queries (the uploads, their orgs' verified domains), an alert write per certificate that changes stage, and a route load on every server when one expired (again 5 min later while a reload or a server's load fails) |
| Registry restart wait | `internal/registry/platform.go` | every 100 ms, up to 1 min | the registry restarted for a storage change or migration | one `GET /v2/` per step until it answers, about a second |
| Registry upload retry | `internal/registry/gateway/upload.go` | once per object, 5 s doubling to 2 min (all at once when a call to the bucket succeeds) | an object in the registry's spool failed to upload to its bucket; an empty spool has no timer and no uploader goroutine | one upload attempt of that object (a PUT, or its remaining 32 MB parts) |
| Registry bucket probe | `internal/registry/gateway/health.go` | once, 1 min doubling to 5 min | the bucket is degraded or failing and nothing else calls it (no upload runs, queues or waits a retry); a healthy bucket is never probed | one `ListObjectsV2` of one key |
| Registry gateway deadlines | `internal/registry/gateway/objects.go`, `read.go`, `upload.go` (`newWatchdog`, `sleep`) | per bucket request: 20 s to the first byte, then 1 min without progress | a request to the bucket runs | one timer per request, reset on reads |
| Fake health pass | `internal/node/fake/fake.go` (PassHealthAfter) | once, 1 s after a container starts or restarts | `make dev` only (DOCK_FAKE_RUNTIME=1), for a container with a health check | one timer per start; then one health_status event |
| Health check | `internal/node/docker/health.go` | at once, then 50, 100, 200, 400 ms, then 1 s | a release is health checking | one inspect + HTTP/TCP probe (a Postgres template: one startup message and its answer on that connection) |
| Cutover drain | `internal/core/deploy.go` | once, 12 s after a cutover | a release was replaced | one timer |
| Deploy step deadlines | `internal/core/deploy_phases.go` | once per step: the registry wait 10 min, a build slot 30 min, a pull 30 min, starting the container 5 min | a deploy is on that step | one context timer, stopped when the step ends; firing fails the release (`phase_timeout`) |
| Template database setup retry | `internal/core/templates.go` | 1 s, doubling, 5 attempts (about 15 s) | setting up a new template database's data access failed | one setup attempt |
| Failed release write retry | `internal/core/deploy.go` | 100 ms, doubling, 6 attempts (about 3 s) | writing a failed deploy's outcome to SQLite failed | one `UPDATE` per attempt |
| Docker event stream reconnect | `internal/node/docker/events.go` | 0.5 s doubling to 30 s | the stream failed | one reconnect |
| Docker disk usage retry | `internal/node/docker/disk.go` | 500 ms, at most 3 tries | a disk breakdown or prune met a container removed meanwhile | one `system df` |
| Caddy admin retry | `internal/node/caddy/caddy.go` | 100, 200, 400, 800 ms | Caddy's admin socket can't be reached (Caddy restarting) | one request |
| Registry migration upload retry | `internal/registry/migrate.go` | 1 s, then 2 s | one object of a migration to or from a bucket failed | one upload |
| BuildKit idle stop | `internal/node/build/idle.go` | once, 5 min after BuildKit's last use (a build, the warm-up, a prune) | a builder used BuildKit since it last stopped; while one uses it, or once it stopped, there is no timer | one inspect and a `docker stop` of the BuildKit container: buildkitd keeps the memory builds grew it to (314 MB on prod with 13 projects, 15 MB fresh), and the next build starts it again in about 0.25 s |
| BuildKit readiness | `internal/node/build/buildkitd.go` | 250 ms | BuildKit is starting for a build | one gRPC call |
| Registry relay start | `internal/node/build/relay.go` | once, at most 10 s | a build that pushes starts its export | one timer, stopped once dock-probe relay listens in the BuildKit container |
| Node event stream retry | `internal/node/remote/client.go` | 1 s | a node's event stream failed | one reconnect |
| Node reconnect | `internal/node/remote/node.go` | jittered backoff, 1 s doubling to 30 s | a node lost its control plane | one dial (it rereads the control plane's address, so `dock node set-control-plane` needs no restart) |
| Node link keepalive | `internal/node/remote` (`DefaultKeepAlive`) | after 15 s of silence on the link | a node is connected | one HTTP/2 ping each way, and TCP keepalives; an unanswered ping closes the link after 15 s more |
| Registry tunnel wait | `internal/node/remote/registry.go` | every 10 s, up to 1 min while other tunnels are open; once, 10 s, while none is (the control plane is offline) | a registry connection on a node waits for a free tunnel | one timer per waiting connection |
| Uptime scheduler | `internal/core/uptime/sched.go` | once, at the next due check: each check's interval, 30 s at the least; after a failed probe, until the check is down or answers, also its retry interval (10 to 60 s, default 20) on the same timer | uptime checks exist; with none the goroutine waits on its kick channel and no timer is armed. Retries exist only after a failure: a healthy install wakes no more than before. While every probe slot is taken, due checks wait in line, and a probe that ends wakes the scheduler for them. A reload that failed (the store couldn't be read) is tried again a minute later, checks or not, until one succeeds | one goroutine and one timer; per probe one HTTP GET (on another server over the node link, or in process) and one upsert (`BenchmarkUptimeRecord`, ~18 µs); a probe of a domain behind a password or a Dock login also signs its one-minute session (one AES-GCM open and one HMAC, microseconds). A failure that would make the check down is probed once more from a second server; a blip, probe problem or down adds an indexed write to `uptime_events`. A reload is three queries however many checks |
| Uptime rollups on the tick | `internal/core/uptime/sched.go` | with the statistics tick; works at most once an hour | uptime checks exist | an hour's minute rows into hour rows, two trims and the old uptime events' trim in one transaction (`BenchmarkUptimeRollup`, ~4 ms for 50 checks at 30 s); once a day also the day's hour rows into day rows for status pages and a trim, one statement each |
| Snapshot claim wait | `internal/core/snapshots.go` | once, up to 5 min | an automatic snapshot (before a pre-deploy command or a `dock run` writing volumes) waits for a backup, snapshot or restore of the service to end | one timer; the claim's release wakes it, nothing polls |
| Backup scheduler | `internal/core/backupsched/backupsched.go` | once, at the next due backup (daily per stateful service, and daily for the control plane itself); 10 min after its own query failed | always: the control plane's own daily backup keeps it armed | one goroutine and one timer; a pass is four queries, then two job containers per due backup: a short one that looks for the repository, and the backup. Each pass also deletes volume snapshots past their age: one indexed query, and a job per server only when one is due. The control plane's backup is a `VACUUM INTO` of the database streamed with the keys and build logs into one restic job, after the same look. The weekly repository checks and restore drills ride on the same pass, after its backups: three indexed queries a pass when none is due; once a week one `restic check` job per repository reading at most 1 GB of data, and one throwaway database per template database (snapshots up to 2 GB), one at a time |
| Job scheduler | `internal/core/jobs_schedule.go` | once, at the next due job of any service; 1 min after its own query failed | an enabled job exists: with none there is no goroutine or timer (one pass at start, then it exits until a job is set) | one goroutine and one timer for every job; a pass is one query and a cron step per job (`BenchmarkJobPass`), then one job container per due job |
| Email sender | `internal/core/email/send.go` | once, at the earliest queued retry (30 s to 2 h) or the next free slot of the 60-a-minute limit; 1 min after its own query failed | mail is queued: with none there is no goroutine or timer; an insert or a settings change kicks it, and start kicks it once | one goroutine and one timer; a pass is one indexed query, one SMTP connection for up to 20 mails and one update per mail |
| Environment move retry | `internal/core/env_move.go` (startMove) | 5 s doubling to 5 min | only while a move's rollback or clean-up keeps failing | one goroutine per such move, ended by success, a server it waits for, or shutdown |
| Move hold drain | `internal/core/forwards.go` (moveStop) | once, 1 s | a move's hold pointed its services' routes at fresh ports | one timer per move; requests sent to the source's containers before that finish |
| Move hold waits for commands | `internal/core/forwards.go` (awaitCommands) | 1 s, up to 5 min; then 1 s, up to 30 s | a move's hold starts while a command runs in the environment; then while a canceled one's container is still there | one map read under a lock; then one container listing |
| Held connection wait | `internal/core/forwards.go` (waitHold) | once, up to 60 s per connection | a connection reaches a port a move's hold listens on, or a forward of a held service | one timer and a channel wait per connection; the hold's end wakes them all |
| Shell open window | `internal/core/exec.go` (`shellWindow`) | once, when the environment's open window ends; moved when a lock change opens, extends or shortens it | a `dock exec` session while its locked environment is open for a while; any other session has no timer but its 24 h bound | one timer per such session; firing reads the environment and checks the session's actor (two queries) |
| Drain busy wait | `internal/core/server_drains.go` | once, 15 s | a drain's next move is kept from starting by a deploy, backup or snapshot | one move pre-flight |
| Forward claim timeout | `internal/node/remote/forward.go` | once, 10 s per accepted connection | a node forwards a moved service's port | one timer per connection until the control plane claims it, normally at once |
| Update pickup | `internal/core/updates/run.go` | once, 30 s after asking | the control plane asked its updater for an update | one timer and one stat; the updater normally stops the daemon first |
| Updater health check | `internal/updater/system.go` | 1 s, up to 90 s | the root updater applies an update or rolls one back (its own process, not the daemon) | one HTTP GET to the local API, or one small file read on a node |
| CLI update wait | `internal/cli/update.go` | 2 s | `dock update apply` waits for an update | one GET |
| CLI backup and snapshot wait | `internal/cli/backup.go`, `snapshots.go` | 2 s | `dock backup run`/`restore`/`check` (or `run --control-plane`) or `dock volume snapshot` / `snapshot restore` waits for a run | one GET |
| CLI long polls | `internal/cli/login_browser.go`, `request.go` | one request held up to 30 s by the server, then the next; 2 s after a lost connection (login) | `dock login` waits for the browser, or `dock request wait` for a decision | one request per 30 s; the server answers at once on the event, nothing polls inside it |
| Long-poll ends | `internal/core/cli_login.go`, `requests.go`, `runs.go` (`WaitCLILogin`, `WaitRequest`, `WaitRun`) | once per held request: the caller's wait (30 s for a login), or a request's expiry if sooner | a client (the CLI, an agent over MCP) waits for a login, an access request's decision or a run's end | one timer per held request; the event, the decision or the run's end wakes it, nothing polls |
| Trace read slot wait | `internal/core/traces_read.go` (`traceReadSlot`) | once, up to 10 s | a trace read waits for one of the few read slots | one timer per waiting read, then a busy error |
| Base backup stop deadline | `internal/walarchive/base.go` | once, 15 min (`StopTimeout`) | the WAL archiver takes a base backup and waits for `pg_backup_stop` to see its WAL archived | one timer in the archiver's container; nothing in the daemon |
| Data connection idle close | `internal/data/conncache/conncache.go` (every engine) | once, 60 s after last use | a database connection is open | one timer per connection |
| Session keep-alive | `internal/cli/apiclient/upgrade.go` (keepOpen) | 30 s | in the CLI, while a `dock exec`, `run`, `connect` or `server shell` session is open | nothing in the daemon but reading one empty message per session, so a proxy in front does not close a quiet one |
| Git push retry | `internal/core/git.go` | once, 10 s | a queued push waits for a busy upload slot | one timer, then one worker step |
| Routes retry | `internal/core/routes.go` | once per server, 5 s doubling to about 5 min | a connected server's routes couldn't be written; the next write that works ends it | one read of the server's routes and one write to its Caddy |
| Loop restart after a panic | `internal/core/caught.go` (`goLoop`) | once, 1 s doubling to 1 min | a background loop (domain checks, uptime scheduling) ended in a panic and waits to be started again | one timer; none while the loop runs |
| Health follow (browser) | `web/src/features/data/HealthView.tsx` | 5 s | a person turned on Follow in the Data panel's Health tab, Sessions view, and the page is visible; it stops after 10 minutes or on leaving the view | one insights request: a few catalog queries on the database as `dock_monitor`, 2 to 16 ms each; nothing in the daemon between requests |
| Log stream reconnect (browser) | `web/src/api/events.ts` | once per lost connection, backing off 1 s to 30 s, at most 6 tries in a row | a followed log or build log lost its connection | one timer, then one EventSource that replays the backlog |
| Event refetch spacing (browser) | `web/src/data/soon.ts` | once per query key, 1 s, or until its read ends, at most 10 s | a live event made the page read that key again | two timers, the second (10 s) giving up on a read that hangs; one more read when another event came for the key meanwhile, so a deploy of 200 services reads each key about once a second instead of once per event |
| Log view render (browser) | `web/src/data/live.ts` (`useLineStream`), `web/src/data/lineBuffer.ts` | once per batch of lines: at once after a pause, 250 ms after the last one while the log keeps writing | lines a log or build log view received wait to be shown; a quiet log has no timer | one render: the new rows and layout of the blocks of 50 on screen, about 13 ms of main thread |
| Shared stream join (browser, plain HTTP) | `web/src/api/events.ts` (`SharedSource`) | once per tab, 30 s | the shared worker that holds the live stream has not answered; its first answer clears the timer | one timer, then the tab opens a stream of its own |
| Shared stream silence (browser, plain HTTP) | `web/src/api/events.ts` (`SharedSource`) | once, 60 s after the last event or ping | a tab follows the shared stream and the server pings it (every 25 s) | one timer per tab, started again by each event; when it runs out, the tab joins again and refetches what it shows |
| Not live delay (browser) | `web/src/shell/NotLive.tsx` | once per lost live connection, 2 s after it drops | the event stream is down; back before then, the timer is cleared | one timer, then one render of the strip |
| Running step clock (browser) | `web/src/ui/clock.ts` (`useNow`) | 1 s, one timer for the whole page | a release in flight is on screen (its steps, the overview's progress header) and the tab is visible | one state update; the step table and header re-render their text |
| Replay player clock (browser) | `web/src/features/analytics/ReplayPlayer.tsx` | 250 ms | a session replay is playing | one state update |
| Session recorder flush (visitor's browser) | `web/src/recorder/recorder.ts` (`/_dock/a/r.js`) | 5 s | a sampled page load of a site that records is open | one POST of the recorded chunk, when there is one |
| CLI deploy follow refetch | `internal/cli/follow.go`, `release_wait.go` | 15 s | `dock deploy` is following releases, or `dock release wait` waits for a queued one | one GET per open or queued release |
| CLI domain wait | `internal/cli/domains.go` | 10 s | `dock domain add` waits for DNS | one GET |
| Analytics spool tail | `internal/node/collect/collect.go` | once, a second after the first event that arrives while the tail is caught up | events, replay chunks or spans wait to go to the control plane; each spool has its own tail | one timer; then one spool read of up to 1,000 events |
| Analytics forwarder retry | `internal/core/analytics.go` | 1 s, doubling to 30 s | the store doesn't answer or a write fails | one cursor request to the store |
| Trace spools' forwarder retry | `internal/core/traces_forward.go` | 1 s, doubling to 30 s | tracing is on and the trace store doesn't answer or a write fails (one forwarder a server's spans spool, one its metrics spool) | one cursor request to the trace store; per batch one indexed query (the server's environments) and one write |
| Analytics alerts | `internal/core/sitewatch/alerts.go` | with the statistics tick; the traffic check once an hour | analytics is on | in memory: spikes that calmed down, new-error alerts a day old; once an hour one store query for every site's page views in an hour and the 7 days before. Errors are counted per forwarded batch (`BenchmarkWritten`, 52 µs for 1,000 events with 10 errors; a batch without errors is one `bytes.Contains`) |
| Analytics salts | `internal/core/analytics.go` | with the statistics tick | always; does nothing on the same UTC day | at midnight: two inserts, a delete, one call per server; then the store's daily retention (one delete per site) and location database check (a download on a month's first day) |
| Analytics store start | `internal/core/analytics_store.go` | 250 ms, doubling to 5 s, for at most 2 minutes | a start or move of the store waits for it to answer | one health request to the store |
| Analytics live view | `internal/core/sitewatch/live.go` | 30 s, or 2 s while the site's events arrive | someone watches a site live | one live query to the analytics store, one SSE write per viewer when the view changed |
| Analytics store trim | `cmd/dock-analytics/serve.go` | once, a minute after the last request | the store was asked something | a checkpoint and two `SET memory_limit`, then `debug.FreeOSMemory` |
| Scan quiet wait | `internal/core/scans/scans.go` (`run`) | once, `[scan] quiet_seconds` (60) after the last build, deploy, wake or move ends; reset by the next | live images wait for a scan or scans are queued; with none the scanner goroutine exits and no timer is armed | one goroutine and one timer; then one query for live releases without a scan, one for the next scan, and one job container on a builder |
| Scan database refresh | `internal/core/scans/scans.go` (`KickIfDue`, from the retention pass) | daily per scanning builder, at the first quiet minute | a builder has a vulnerability database it last refreshed a day ago | no timer and no query: each scanner pass notes when the next builder is due, and the hourly retention pass starts the scanner once that time has passed; then a `grype db update` job (about 200 MB when there is a newer database) and a match from the stored SBOM for each live image matched against an older one; then one manifest request per live base image, through the builder's Docker, to see whether its tag moved |
| Scan retry | `internal/core/scans/scans.go` | 10 min doubling to 24 h, at most 5 attempts | a scan failed (a preempted one isn't failed) | one timer to the earliest retry |
| Scan jobs | Docker on a builder (`internal/node/docker/scan.go`) | per queued image, one at a time platform-wide | nothing has been busy for the quiet period | one container at CPU shares 2, at most 1 CPU and `[scan] memory_mb`, no network: an SBOM (alpine 2 s, a node app 3.3 s) then a match (about 10 s, under 256 MB); killed by any build, deploy, wake or move. The daemon streams the SBOM to disk and writes the findings in one transaction (`BenchmarkScanFindingsWrite`, about 9 ms for 2,000). The first scan on a builder downloads Grype's database (about 200 MB, 3.4 GB on disk), or with `[scan] offline` imports the one an operator uploaded (`dock scanning import`) as a step of its own |
| Trace sampler release | `internal/traces/sample.go` | once, two minutes after the last span, re-armed for what is left while spans still arrive | the server's ingest took spans | one timer; frees the ring of dropped spans (up to 4 MB), the trace decisions (up to about 3 MB: dropped and kept apart, so a flood can't push out a rescued trace) and the per-service state |
| Caddy's span batch | `dock-caddy.service` (`OTEL_BSP_SCHEDULE_DELAY`) | once a day, or when 512 spans fill a batch | always, in Caddy, while a route is traced | one export to the `none` exporter: nothing |
| Trace store trim | `cmd/dock-analytics/serve.go` (`api.serve`), in `dock-analytics traces` | once, a minute after the last request | the trace store was asked something | a checkpoint and two `SET memory_limit`, then `debug.FreeOSMemory`, as for the analytics store |
| Analytics rollups | `cmd/dock-analytics/store/rollup.go` | no timer: woken by a write that brings events for a finished day, or the first write of a new day | there are days to roll up | per site and day, one transaction of about 25 grouped inserts (0.27 s for a day of a 100M-event-a-year site) |
| Demo reset | `cmd/dock-demo/main.go` (`demo.loop`), in the public demo's container only | 1 h (`-reset`) | always, in the demo image; never in `dock` | stops the demo daemon, empties its data dir and seeds a new one through the API: about 2 s of downtime and 1.3 s of seeding an hour |
| Demo disk check | `cmd/dock-demo/main.go` (`demo.run`), in the public demo's container only | 1 min | always, in the demo image; never in `dock` | walks the demo's data dir (a database, logs, a few uploads) and resets early past `-max-disk-mb` (1 GB): the data dir is on the disk the server's apps use |

## SQLite

- **No N+1.** A request runs a fixed number of queries however many rows it
  shows: load per project or environment, assemble in Go
  (`internal/core/overview.go` is the pattern). A query inside a loop over
  services, releases or events is a bug. A test proves it by counting
  the reads of one call (`countingDB` and `countCalls` in
  `internal/core/vuln_alerts_test.go`) for one row and for several:
  count by the call's context, never every read of the store, which the
  daemon's background loops share.
- **An index for every filter and order.** Run `EXPLAIN QUERY PLAN` on every
  new or changed query against a seeded database. No `SCAN` of a table that
  grows (releases, events, audit, variables, domains) and no `USE TEMP
  B-TREE FOR ORDER BY` on one (`TestNoQueryScansAGrowingTable` fails on a
  full scan). Paginate with `id < ?`, never `OFFSET`.
- **Prepared statements.** sqlc queries are prepared on first use and
  reused (`internal/store/stmts.go`), once per connection they run on, and
  the pool keeps all connections open. Not up front: preparing every query
  at start (about 460 then, about 700 now) cost an idle daemon about 4 MB
  of SQLite memory for queries it never runs. A transaction that meets a query for the first
  time runs it unprepared and has it prepared in the background, since
  preparing needs a second connection. Don't build SQL strings at runtime.
- **The re-prepare pitfall.** SQLite's planner looks at a bound value
  for `LIMIT ?`, `LIKE ?`, a parameter it compares with a partial
  index's `WHERE` (any `col = ?` on a table with a partial index), and,
  with `SQLITE_ENABLE_STAT4` statistics, `column = ?` on an indexed
  column. It then re-prepares (re-parses and re-plans) the statement on
  every execution. That costs about as much as not preparing at all, and the
  parser's allocations go through modernc's libc `malloc`, which has one
  global lock: concurrent requests serialize on it
  (`BenchmarkPreparedQuery`: 31 µs/op with 8 clients for `= ?`, 8 µs/op for
  `= +?`). Write `column = +?` (the index is still used) and `LIMIT +?`, or
  `CAST(? AS INTEGER)` if sqlc can't infer a type through the unary plus;
  match a prefix with a range (`action >= ? AND action < ?`) instead of
  `LIKE ?`. Range comparisons on the rowid (`id < ?`) are fine.
  `TestNoQueryIsReprepared` runs every generated query on the migrated
  schema and fails on one SQLite re-prepares.
- **Short transactions.** Writes take the lock up front (`_txlock=immediate`);
  never hold a transaction across a runtime call, a build or network I/O.

## Live events and SSE

- **Encode once.** An event is JSON-encoded once however many clients get
  it (`core.LiveEvent.JSON`). Never marshal per subscriber.
- **Batch.** Send what is queued behind an event in one write with one
  flush (`subscription.drain`, `sseWriter.write`).
- **Send what is shown.** Build log lines outnumber every other event, so
  the web and phone apps follow `/events?build_log=false`, and a build's
  page follows that build's own stream (`core.EventFilter.NoBuildLog`).
- **Bounded and non-blocking.** Publishing never blocks: a slow subscriber
  misses events and gets `lagged`, then refetches. Every SSE write has a
  deadline, so a client that stops reading can't hold a stream.
- **Dropped at a stop.** Live streams end the moment the daemon stops, so
  open tabs don't hold up a restart; the rest gets 10 s to finish.
- **One stream per browser over plain HTTP.** Every tab keeps the event
  stream open and a browser opens six connections to a plain-HTTP address,
  so tabs share one through a shared worker (`web/src/api/stream.worker.ts`);
  the `many-tabs` flow opens nine. HTTPS has no such limit: a stream per tab.
- **Patch, don't refetch.** Clients apply events to what they have; only
  `lagged` or an event they can't apply triggers a refetch, and then of one
  query, not everything.

## Memory

- **Stream, never buffer** uploads, build contexts, images, build logs and
  app logs: `io.Copy` to disk or the client. Cap what must be read
  (`io.LimitReader`), like `dock.toml`.
- **No unbounded caches or maps.** Anything kept in memory has a size bound
  or is keyed by something finite and removed when it goes away (a
  subscription, a deploy). App logs are read from Docker while their
  container exists. A removed container's log is streamed once into a
  gzip archive on its server, bounded per service by `[logs]`,
  and read back line by line; a tail opens only the archive's last
  members (`TestReadsOnlyWhatItNeeds`) and keeps only its N lines in
  memory (`BenchmarkArchivedLogsTail`). No timer of its own: archiving happens
  when a container is removed, pruning on the hourly retention pass.
- A container log line is cut at 64 KB on a rune boundary and the rest up
  to the next newline dropped, as the node link does for remote lines, so a
  container writing without newlines can't grow the daemon's buffer
  (`BenchmarkLineWriter`).
- The analytics ingest takes requests from anyone on the internet, so it
  is capped (`internal/analytics/ingest`): a replay chunk is checked
  (site records, not a bot, the day's salt, rules, rate limits) before
  its body is read, and at most 4 are read at once (503 past that), under
  900 KB each, so 3.5 MB in all. Per address (IPv6: per /64) and second,
  50 events and 5 replay chunks are kept; per site and second, 2 MB of
  events and 4 MB of chunks. Past them an event gets the usual 202 and a
  chunk 429. The same table counts an address's page loads a minute
  (past 120 they are a crawler's). The counts are a 48 KB table and an
  entry per site, reset by the first request of a new second or minute,
  without a timer
  (`BenchmarkIngestEventParallel/parallel=8`).
- Those are rates, and a rate kept up all day is a disk: one address
  at its limits is about 14 GB of events and 157 GB of replay chunks a
  day. So the analytics store bounds totals
  (`cmd/dock-analytics/store/budget.go`): a site keeps 1,000,000 events and 1 GB of replay chunks per
  UTC day (`[analytics] site_day_events`, `site_day_replay_mb`), which
  the per-site rate reaches in about two and a half minutes of events and
  four of chunks, and the store's database and replay files stay within
  `[analytics] max_gb` (the smaller of 10 GB and a tenth of its disk),
  oldest replay days going first. What one site can add in a day is
  bounded by its budgets (events of the largest size: about 2 GB), and
  what the store holds by its size plus today's budgets. A site's use
  today is two small maps in the store; a write past a budget costs a
  map lookup per event, and the size check is a checkpoint and two
  queries every 100 writes.
- A held connection is memory for as long as its client likes, so each
  kind has a bound: a person or a token follows 32 live event streams
  and the server 4,096 (429 past either); 3 requests wait on one CLI
  login; a source upload that sends nothing for a minute is cut, the
  server takes 4 at once and one organization 2 of them; a webhook's
  deliveries are read one at a time, 4 in all, and cut after 3 s
  without a byte. The read deadlines are the connections' own: no timer
  of Dock's.
- Error issues:
  a follower keeps at most one error being assembled (50 lines, 8 KB)
  and a reference to its last line; the sink between two ticks holds at
  most 50 fingerprints per service and 2,000 in all, dropping and
  counting past them; a tick opens at most 10 issues per service, and a
  service has at most 1,000.
- Edge spans cost Caddy nothing measurable (its tracing
  handler exports nothing, and `OTEL_BSP_SCHEDULE_DELAY` in
  `dock-caddy.service` keeps its batch span processor from waking every
  5 s: once a day, or when a batch of 512 fills) and the daemon one span
  per traced request, made from the access log line the traffic counter
  already parses, sampled like an app's span and rate-limited in a
  bucket of its own, so a flood of internet requests can't starve the
  app's own spans.
- The trace ingest takes OTLP/HTTP from apps on every server, so it is
  capped (`internal/traces`): a body is at most 2 MB as sent and 4 MB
  unpacked (413 past it), at most two are read and decoded at once (503
  with `Retry-After` past that, so at most about 12 MB in all), and each
  service may send 5,000 spans a second with a burst of twice that.
  Past the rate, spans are rejected with OTLP's partial success, which
  SDKs don't send again, so an app never waits and nothing queues. Each
  span is cut on the way in: a name of 256 bytes, 64 attributes in 4 KB,
  values of 1 KB (2 KB for URLs and statements, 8 KB for an exception's
  stack), 16 events in 12 KB. The sampler holds a ring of dropped spans of
  at most 4 MB, two generations of at most 32k trace decisions and a few
  counters per service, all freed two minutes after the last span. Kept
  spans go to the spans spool, capped
  on its own (`[traces] spool_max_mb`, 128), so spans never push out
  page views.
- App metrics take the same ingest, under the same
  body and decoder caps, and keep no state per series: Dock asks SDKs
  for delta temporality. A service may send 100 points a second past a
  burst of 4,000 (two exports of 2,000 series); a metric's export is cut
  at 2,000 points and a point at 16 attributes of 128 bytes. Each point
  costs about 0.7 µs and 6 allocations, all decoding its attributes
  (`BenchmarkIngestMetrics`), and goes to a metrics spool capped on its
  own (`[traces] metrics_spool_max_mb`, 64), so a cardinality bomb never
  pushes out spans. The series caps (2,000 series and 200 names a
  service a day) are the trace store's, which sees every server's
  points: today's series in memory, a number and a name each.
- Deploy diagnoses are captured only when a release fails, or once per crash loop or
  unhealthy alert (in a goroutine of its own, never the alert engine's):
  two node calls within 5 s, a 60-line container tail and a 40-line
  build tail (lines cut at 400 bytes), stored as at most 48 KB, 20 per
  service. In memory only an open alert's cause, a few strings per open
  crash loop or unhealthy alert.
- Project rename canonicalization keeps one current name per renamed project ID
  for the daemon's lifetime. It is bounded by projects, not rename count, and
  avoids DB reads for in-flight events. There are no historical aliases or timers
  (`BenchmarkBusRenamedProject`).
- **Mind allocations on hot paths.** Reuse buffers per stream, preallocate
  slices with known length, avoid `fmt.Sprintf` in loops. Benchmarks report
  allocs/op; the baseline gates them.
- **GOMEMLIMIT** is set by the systemd unit; don't fight it with manual
  `runtime.GC()` calls.

## Binary size

- Generic functions are compiled once per shape of their type
  arguments, and every struct type is a shape of its own. Upstream
  Huma's `Register` copied about 25 KB per API operation, 9.6 MB for
  Dock's ~330, so Dock builds Huma from `third_party/huma`
  (`PATCHED.md`), whose `Register` is a small wrapper around a
  non-generic body: an operation now costs about 1 KB. Check a generic
  helper the same way before calling it from every handler:
  `go tool nm -size -sort size` on a build without `-s -w`.
- Measure a new dependency with `go run ./scripts/perf -checks binary`
  before adding it: a MySQL driver was ruled out on its 1.9 MB.

## CLI

- No work in `init()`: the CLI and daemon are one binary, so start-up cost
  is paid by every command. Package-level variables are initialized on
  every start too; keep them cheap (a small regexp is fine, reading files or
  building large tables is not).
- Don't load config, open the database or dial the network for commands
  that don't need it (`--help`, `context list`, `version`).
- Commands print as they go; follow streams instead of polling.
- The client-only build (`make build-cli`, tag `dockcli`, 10 MB against
  66 MB) must not pull in the daemon: code that needs `core`, `api`,
  `store` or `node/*` goes in `internal/cli` files tagged `//go:build
  !dockcli` (see `server_cmds.go`).

## UI

- **Route splitting.** Every route is its own chunk (TanStack Router
  `autoCodeSplitting`); the entry holds only the shell. Check the "UI
  initial JS" row after adding a dependency or a shared import.
- **No heavy dependencies.** No date, chart or icon libraries for
  something a few lines or the platform can do. A new runtime dependency
  needs a reason in the PR. The few heavy ones load only on the routes
  that use them: CodeMirror and Glide Data Grid in the Data panel, rrweb's
  player on a replay.
- **No continuously repainting animations** (spinners, shimmer, pulse,
  blur): they keep the GPU busy on high-refresh displays. Static state
  indicators instead.
- **Cap or virtualize long lists** (releases, audit, logs, build output):
  render a window or a page, not thousands of rows.
- **SSE patches, not refetch storms.** Live events patch the query cache
  (`web/src/data/live.ts`); never invalidate broad query keys per event, and
  never poll.
- **Fonts** are woff2 and subset, self-hosted, `font-display: swap`, and
  loaded by the shell CSS, not by route chunks
  ([design](design/README.md#fonts-and-performance)). The "UI initial
  fonts" row counts every font the initial CSS declares or `index.html`
  preloads.
- **Serve assets compressed and cached** (`internal/httpkit/ui.go`). The
  build gzips text files (`web/gzipDist.ts`) and the binary embeds only
  the `.gz`, which goes out as it is (decompressed on the fly for the rare
  client without gzip): nothing is compressed or kept at run time, and
  `bin/dock` is about 1 MB smaller. Hashed files under `/assets/` with `Cache-Control:
  public, max-age=31536000, immutable`, and `index.html` with `no-cache`
  and an ETag. The "UI initial JS as served" row of `make perf` checks it.
