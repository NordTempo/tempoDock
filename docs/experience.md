# Experience

How the CLI and the UI should feel. Both are first-class, and parity comes
for free because both are thin clients of the same API
([architecture](architecture.md)).

## CLI

For developers in a terminal, agents in a sandbox, and CI.

- **Noun-verb commands:** `dock service list`, `dock env set KEY=value`,
  `dock release rollback`. Common ones get top-level aliases: `dock
  deploy`, `dock logs`, `dock status`.
- **Linked directories.** `dock link` remembers project, environment and
  service for the current directory, so most commands need no flags.
- **Contexts** for several control planes: `dock context use prod`.
- **`--json` on every command**, stable and documented, so agents and
  scripts never parse human text.
- **No prompts without a TTY.** Missing input is an error that names the
  flag to pass.
- **Errors say what to do next:** "Health check failed on `/healthz` after
  30s. Previous release is still serving. See logs: `dock logs --release
  42`."
- **Exit codes that mean something**, so agents can branch on a failed
  health check, an auth error or not found.
- **Live progress:** build, start, health check and cutover stream as they
  happen.
- **Fast:** one static binary, no runtime start-up cost.

## UI

For anyone who wants an overview or prefers clicking.

- **Overview first.** A project shows every service in every environment
  with status, release, domain and resource use. Problems come first.
- **Information dense.** True black backgrounds, white text, no decorative
  chrome ([design](design/README.md)).
- **Live without polling.** Status, deploys and logs update over
  Server-Sent Events.
- **Everything has a URL** that survives a reload.
- **Keyboard first.** `Cmd+K` for navigation and actions.
- **Changes wait to apply.** Variables, settings, domains and volumes are
  staged and go live together, in both clients.
- **No repainting animations** (spinners, shimmer, pulse). Static state
  indicators instead.

## Domains

The same flow in both clients:

```
$ dock domain add shop.example.com
Added shop.example.com → web (production)
Prove control:  TXT  _dock-challenge.shop.example.com  →  dock-verify=…
Point DNS:  A  shop.example.com  →  203.0.113.10
Waiting for the TXT record... ok. Waiting for DNS... ok. Issuing certificate... ok.
https://shop.example.com is live.
```

- Any number of hostnames per service, added or removed at any time. A
  custom one needs the TXT record once
  ([ADR 0042](decisions/0042-domain-verification.md)).
- `dock domain generate` gives a hostname under the base domain at once,
  with no DNS work.
- The UI shows each domain's state and the exact DNS records to create.

## Servers and promotion

```
$ dock promote staging production
```

Deploys the images serving in staging to production by digest, with
production's own variables. Nothing is rebuilt.

- Every environment shows its server's status; operators see all servers
  in the console (`dock server list`).
- Placement is automatic. An operator can pin a project's environments of
  one kind to a server, and move an environment later without downtime.

## Shared

- **Same words everywhere:** project, environment, service, release,
  variable, domain, volume, in the CLI, UI, API and docs.
- **Same permissions everywhere.** A permission error names the scope
  that's missing.
- **The audit log** is visible from both clients.

## Performance targets

Set in M0. The budgets `make perf` enforces, and what it measures now, are
in [performance](performance.md); the M0 measurements behind these are in
[measurements](measurements.md).

| What | Target |
|---|---|
| Daemon idle RAM | ≤ 30 MB |
| Daemon idle CPU | ~0% (no polling) |
| CLI command start-up | ≤ 50 ms before network |
| API read latency on the server | p95 ≤ 20 ms |
| UI initial JS (gzipped) | ≤ 200 KB |
| Rollback to a cached image | ≤ 10 s to traffic switch, after health check |
