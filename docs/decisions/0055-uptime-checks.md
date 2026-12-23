# 0055: Uptime checks from another server

Status: accepted (decided by the agent); amended by [0059](0059-analytics-area-and-slimmer-service-page.md) (checks that set themselves up), [0070](0070-sleeping-environments.md) (checks pause while the environment sleeps), [0073](0073-public-status-pages.md) (day rows for 90 days), [outside checks](#outside-checks) (2026-11-28), [confirmed downtime](#confirmed-downtime) (2026-11-28) and [the organization's limit](#the-organizations-limit) (2026-12-23)

## Context

Dock notices a crashed container, a failed deploy and an offline server
(ADR 0020), but not a site that answers 502 while its container runs,
or a domain whose DNS or tunnel broke. The closest alerts are Analytics'
`traffic_drop`, an hour late, and `server_offline`. An operator wants to
know "production is down" within a minute or two, judged from outside
the server that serves it.

| Force | Means here |
|---|---|
| Idle means idle | Checks are a timer. One scheduler with one timer to the next due check, armed only while checks exist ([performance](../performance.md)) |
| From outside | A server can't tell its own public reachability. The probe runs on another server when there is one |
| Bounded history | Downsampled like statistics: a fixed number of rows per check |
| One way to say it | Down and recovered are alerts, through the existing channels |

## Decision summary

| Topic | Decision |
|---|---|
| What is checked | An HTTP(S) URL on one of the service's domains (any path), `GET`, redirects not followed. Up means the expected status (default 200; `2xx` and `3xx` classes allowed) within the timeout |
| Settings | Interval 30 s to 1 h (default 60 s), timeout 1 to 30 s and below the interval (default 10 s), expected status. At most 10 checks per service |
| Who | Project admins add and remove checks; readers see results. An organization has at most 50 checks (100 since [the organization's limit](#the-organizations-limit)); non-operators see "another server" or "the control plane", not server names (ADR 0027) |
| Where it runs | On an online server other than the environment's, chosen by the check's ID among the online candidates so checks spread out; the control plane when there is no other server, and always for a domain behind a password or a Dock login ([0030](0030-access-protection.md), "uptime probes"). The control plane's own probes run in process |
| Runtime interface | `Probe(ProbeRequest) ProbeResult` over the node link as `probe` (protocol 19, `remote.ProbeProtocol`). Nodes below it aren't chosen to probe. The prober is `internal/node/uptime` |
| Address check | Probes go to public sites only. The dialer, after DNS, refuses loopback, link-local, multicast, metadata, private (RFC 1918, ULA), CGNAT and tailnet addresses, which cover Docker's bridges, other apps' containers and LANs, and dials only ports 80 and 443. The server's own public address stays allowed: there it is Caddy, what a visitor reaches. The domain must be verified (its TXT record, ADR 0042), so its DNS is the owner's; removing it removes its checks. Errors are fixed phrases ("TLS: the certificate is invalid", "connection refused", from httpkit.NetErrorText), never raw dial or TLS errors, and a node's error is capped at 200 bytes without control characters |
| Down | Two failed probes in a row open an `uptime_down` alert (critical) keyed `uptime:<check id>`; the next success resolves it (the channel's `resolved` notification is the recovery). Since [confirmed downtime](#confirmed-downtime): the check's failures in a row (default 3), retried, confirmed from a second server |
| History | `uptime_stats`: per check, minute rows for 24 hours and hour rows for 30 days (probes up and total, latency sum). Percentages for 24 h, 7 d and 30 d come from them, the strip is the last day in 48 half-hour buckets; incidents are the check's alerts (by key, `alerts_key`) |
| Where shown | The service's Uptime tab in the UI (checks, 24 h strip, percentages, last incidents), `dock status` (24 h percentage and current state per service), `dock uptime list` |

## Scheduling

The scheduler is one goroutine with a min-heap of checks by next due
time and one `time.Timer` to the earliest. Adding, changing or removing
a check kicks it to rebuild its heap from the database. With no checks
the goroutine waits on its kick channel, the timer is stopped and it
holds no bus subscription (it follows server events only while checks
exist to place): an
install without checks has no new wake-ups. A due check is probed in its
own goroutine (at most 8 at once and 2 per organization; a check
without a free slot is skipped that round, never queued, so one
organization probing a site that hangs can't hold up the others; since
[the organization's limit](#the-organizations-limit) it waits in line), and its next due time is
its last due time plus the interval, so a slow probe doesn't drift the
schedule. A check whose probe is still running when it is due again is
skipped once.

The first probe of a check is spread over its first interval by its ID,
so many checks added at once don't fire together after a restart.

## In the API

A check's expected status is a code such as `"200"`, or `"2xx"`/`"3xx"`, in the
API and CLI; the database and the node link store it as the code, or 2 or
3 for a class. Checks live under their service:
`/projects/{p}/environments/{e}/services/{s}/uptime-checks` (GET, POST)
and `.../uptime-checks/{id}` (DELETE). A check whose state changes (up or
down) is an `uptime` event, which open pages patch in. The project
overview carries a per-service summary (checks, state, 24 h uptime) from
one query, which `dock status` shows.

## Results

Each probe updates the check's in-memory state (consecutive failures,
last result) and adds to the current minute's row in one upsert. The
statistics tick (ADR 0015) rolls every hour that ended at least a minute
ago into hour rows and trims minute rows older than 24 hours and hour
rows older than 30 days, once an hour. A check at the floor interval
writes two small upserts a minute. `uptime_stats` is keyed by check
first, like `traffic_stats`, since every read is per check; rollups and
trims use an index on time.

A check's state, consecutive failures and last probe are in memory only:
after a restart a check is unknown (down while its alert is open) until
it is probed again. Alerts go through the alert engine (`signalAlert`,
key `uptime:<check id>`) like every other, so their channels, reminders
and resolutions are the same.

## Consequences

- "Production is down" reaches the alert channels within two intervals,
  judged from another server.
- One more always-armed timer while checks exist, documented in
  performance.md.
- A single-server install probes itself from the control plane: it sees
  the app and Caddy failing, not the network or DNS. The UI says which
  server probes.

## Outside checks

Amendment, 2026-11-28 (asked by Saile; mocks A and C picked, Postplan
`rxe3tn0phyfi`). A status page component (ADR 0073) could only show
Dock's own services, so a vendor's API or a site served elsewhere had
to be a manual component. An organization now checks sites outside
Dock too.

| Topic | Decision |
|---|---|
| What | An uptime check with no service: `uptime_checks.service_id` is null and `org_id` names the organization (one of the two, a CHECK). It uses the same scheduler, history, percentages and `uptime_down` alerts |
| Guards | No domain to verify, so the rest hold: the prober's address check (public addresses only, ports 80 and 443), an IP literal must be public and a hostname must have a dot when added, an interval of at least 60 s, no URL twice, and the organization's cap of 50 checks (100 since [the organization's limit](#the-organizations-limit); service checks and outside ones together) |
| Who | Organization admins with an unlimited token or session add, change and remove them (`status_pages.manage`); everyone who reads status pages sees them |
| Where it runs | Any server, spread by the check's ID like a service's check; there is no environment's server to avoid. No session is ever sent: a URL on a protected domain of a Dock service is probed as a stranger |
| Alerts | `uptime_down` to the organization's channels, with no project or service, whether or not a component shows the check. A published page that takes drafts drafts an incident for the components that show it |
| Status pages | A component's sources may name an outside check; removing the check removes it from them, and the remove asks first, naming each page and component (`used_by`) |
| API, CLI, MCP, UI | `GET`/`POST /outside-uptime-checks`, `PATCH`/`DELETE /outside-uptime-checks/{id}`; `dock uptime list\|add\|update\|remove --outside`; the `outside_uptime_checks` tool; the **Outside checks** table on Status and an **Outside Dock** group in the component dialog, whose "+ Check a URL" stages a URL that is added when the dialog saves. Audited as `uptime.add`, `.update` and `.remove` with the target `outside checks` |
| Org deleted | Its outside checks go with it |
| Migration | 0143: `uptime_checks` rebuilt with `org_id` and a nullable `service_id`, and with `AUTOINCREMENT`, started past every check ID an alert names: a check's alerts (keyed `uptime:<id>`) outlive it, so its ID is never another check's, another organization's included |


## Confirmed downtime

Amendment, 2026-11-28 (asked by Saile, design approved in the thread).
On prod (v0.77.0) status page days went amber after a single slow or
failed probe, and red after two in a row, caused by a slow cache or the
prober's own connection: three sites went red on one day, which pointed
at the probing side. Only confirmed downtime counts now.

| Topic | Decision |
|---|---|
| Down | A check is down after `failures` failed probes in a row (1 to 10, default 3). After a failure it is probed again `retry_s` later (10 to 60 s, default 20) instead of an interval later, until it is down or answers |
| Second server | With `confirm` (default on), the failure that would make the check down is first repeated from a second server: the control plane when another server probed, else another server that may probe (by the check's ID, the environment's own server only when there is no other, since from there a network outage may not show). If that probe passes, the run is a **probe problem**: no down and no alert, and the check is up. If the second server can't probe at all (it went offline since it was picked), the failure stands, as with one server: an outage of the link alone never hides the site's With one server, or a protected domain (probed from the control plane only, ADR 0030), there is no second server: `confirm_unavailable` says why and the UI shows the option disabled |
| Slow | `slow_ms` 0 (default): a slow answer is up. Above 0 (below the timeout): a slower answer is a failure. An answer past the timeout always is |
| What counts | Downtime runs from the first failure of a run that got confirmed until the next success: a `down` row in `uptime_events`, opened when confirmed (at most one open per check, so a restart while down doesn't add one) and ended at the first success, which also covers a down left open before a restart. A check that stops being probed (its service archived or asleep) ends its open down then. A start or end that fails to write waits in the check's state, in order, and is written at its next probe with its own time, so a failed write loses neither nor misorders them, as long as the daemon runs: like the rest of a check's state, the queue is in memory, and a restart before the next probe drops it (a failed write and a restart together lose that down's start or end). A sleep queues its end of a down left open behind what is already queued (that down's start too, if it isn't written yet), writes the queue, and ignores a probe that started before it. One writer at a time per check writes the queue, and an end never closes a down that started after it. Asleep checks aren't probed, so a sleep's end whose write failed waits for the first probe after waking (written then with the sleep's time); until then status pages count that down up to now. A check the scheduler hasn't loaded has no queue: its sleep end is written once, and if that fails the down ends at the next success instead. Archiving a service drops its checks' queues with their state: an unwritten start is lost, and an open down ends at the scheduler's reload (status pages stop it at the archive time anyway). Status pages stop a down at its service's or project's archive time, however late the down was ended. Statistics count only probes on the interval (retries never): a failed one is held in memory until its run ends, then added to the current minute's row (an hour's rollup can't have taken it yet) as down if confirmed, as up if not. Percentages, status pages, the component status and alerts see only confirmed downtime |
| Blips and probe problems | Failures that stop before down are a **blip**; both are `uptime_events` rows shown in the check's history beside its downs (`history` in the API, each down from its first failure until it answered, not the alert's settled resolution; the History list on the service's Uptime section and on Status's Outside checks, `dock uptime list`), never on a public page or in an alert. Ones of the same kind within 10 minutes of the last are one row counted up (`count`), so a flapping site adds a few rows an hour. A probe problem names the server that failed and the one that passed, by name for operators, "the control plane" or "another server" otherwise (ADR 0027). Kept 7 days; downs 90 (status pages' days) |
| Settings | Per check, service and outside alike: `failures_before_down`, `retry_seconds`, `slow_ms`, `confirm_elsewhere` and (now changeable in place) `timeout_seconds` on add and update in the API; `dock uptime add/update --failures --retry --slow --confirm` (and `--timeout` on update); the `outside_uptime_checks` tool; a check's **Advanced…** in the UI (and **Advanced** in the add forms) |
| Idle | No new timer: a retry is the scheduler's one timer armed earlier, and exists only after a failure (performance.md) |
| Migration | 0144: the four columns with their defaults (existing checks go from two failures to three), `uptime_events`, and a down per existing `uptime_down` alert of a check that still exists, from opening until `cleared_at` (alerts settle before resolving, ADR 0097) or `resolved_at`, so status pages recolour their history at once |
| Not done | The 24-hour strip doesn't mark blips (they show in the history); a probe problem doesn't move the check to another prober |

## The organization's limit

Amendment, 2026-12-23 (asked by Saile). An organization with ten checks
was told it had 50, the most it may have. The limit counted the checks of
archived services and closed previews, which never run, and every
preview's domain got a check of its own that stayed behind when the
preview closed. At the limit a new domain got no check and nobody was
told.

| Topic | Decision |
|---|---|
| What counts | The checks the scheduler probes: the limit counts the rows of the scheduler's own query (`ListUptimeSchedule`), so the two can't disagree. A check whose environment sleeps counts, since it runs again on waking |
| Archived services and projects | Their checks stay for the history status pages show, and don't count. Nothing brings an archived service, project or closed preview back, so there is no way to return over the limit |
| Previews | No automatic checks. One added by hand works; closing the preview deletes its checks and their history, which nothing shows (status pages refuse previews). Migration 0171 deletes those closed previews left |
| At the limit | "Check N more domains" adds as many as fit. While a limit is reached and a domain has no check, the service's Uptime checks say how many, which limit and where to remove one (`GET .../uptime-checks/domains`, also what `dock uptime domains` prints after adding). It is worked out when read, not stored |
| The number | 100. The scarce thing is the organization's 2 probe slots, 120 probe-seconds a minute: 100 checks at the 30-second floor leave each probe 0.6 s, at the default minute 1.2 s, and a healthy site answers in a few hundred ms. The rest is small: 18 µs and one upsert per probe, about 2,250 rows per check, and the hourly rollup grows linearly (~4 ms per 50 checks). 200 at the floor would leave 0.3 s, too close to what a healthy probe takes |
| Slots taken | A due check waits in line for a slot instead of missing its round, first come, first served, and a probe that ends wakes the scheduler when one waits: no polling, and no wake-ups while none does. Checks keep their phase, so the one that missed a round tended to miss the next: in a simulated hour of 100 healthy checks every minute at about 300 ms, the unluckiest was probed 30 times of 60, now 60. With 30 of the 100 hanging until their 10-second timeout it was never probed, now 22 times, at most 3 minutes apart. The slots stay 8 and 2 per organization, so one that probes sites that hang still can't take the others' |
| Not done | More slots: 2 are enough for 100 checks, and 4 would let two organizations with hanging sites take all 8 |
