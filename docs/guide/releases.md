# Releases and health checks

## Health checks

Checked every second until it passes or the timeout ends.

| Service has | Check |
|---|---|
| A health check path | HTTP `GET` on the path must return 2xx or 3xx |
| A domain, or a port set explicitly, but no path | TCP connect to the port, on the container itself |
| Neither (a worker, nothing published) | The container must stay running for 5 s |

Set a path for anything that serves HTTP. A TCP check passes as soon as the
port is open, before the app is ready.

### While the service runs

The same check keeps running after the release is live: Docker runs it
inside the container every 30 seconds, with `dock-probe`, a small probe
Dock mounts into the container, so it works in any image. Workers without a port
have nothing to probe and get no ongoing check.

After 3 failed probes in a row the service is unhealthy: `dock status`,
the console and the MCP endpoint say so, an `unhealthy` alert goes to the
alert channels, and Dock restarts the container (same container, port and
volumes). If it keeps failing, restarts wait 1, 5, 15 and then 30 minutes.
When the check passes again the alert resolves, and the channels are told.

| Setting | Default | dock.toml `[deploy]` |
|---|---|---|
| `health_check_interval_seconds` | 30; -1 turns the ongoing check off | `health_check_interval = "30s"` or `"off"` |
| `health_check_probe_timeout_seconds` | 5 | `health_check_probe_timeout = "5s"` |
| `health_check_retries` | 3 | `health_check_retries = 3` |
| `health_check_start_period_seconds` | the deploy's health check timeout (60) | `health_check_start_period = "60s"` |

Failed probes during the start period after a start don't count, so a
slow app isn't restarted while it starts. A TCP check can't tell a hung
app from a working one (the kernel accepts connections for it): set a
health check path to catch hangs.

## How a release goes live

```
queued → building → starting → health_checking → active
   │                     └──────────┴───────────→ failed
   └──────────┴──────────┴──────────┴───────────→ canceled
```

**Pre-deploy command** first, if the service has one (in `starting`; see
[below](#pre-deploy-command)).

**Stateless services** (no volume) run side by side:

1. The new container starts next to the old one, on the environment's
   private network, with its own loopback port.
2. Health check.
3. Caddy's route switches to the new container in one atomic config load.
4. The old container keeps running for 12 s to drain connections still on it,
   then gets 30 s to stop gracefully.

A service's process runs under Docker's init, so the stop's SIGTERM reaches
it even when it would be PID 1 (a Node app, a start command run by a
shell), unless the image brings its own init (s6-overlay's `/init`, tini,
dumb-init, systemd). A container started before Dock did this gets it on
its next release.

**Stateful services** (any volume) are recreated, because two processes must
never share a volume: stop the old container, start the new one, health
check. Expect a short pause. If the new one fails, the old release is started
again.

**On failure** the new container is removed. For stateless services the old
one never stopped serving. The release is `failed` with `error` and
`error_code`: `build_failed`, `health_check_failed` or `deploy_failed`. The
CLI exits with code 6.

**Every step ends.** A deploy never waits forever: each step that waits
on something else has a deadline, and one that runs out fails the
release with the step in its error and diagnosis ("pulling ... didn't
finish in 30 minutes; deploy again").

| Step | Deadline |
|---|---|
| Downloading the source from GitHub (a push) | 10 minutes, before the release exists |
| Waiting for the platform registry (its images moving, a storage change) | 10 minutes |
| Waiting for another build on the same builder | as long as a build may run |
| The build and its push | the builder's build timeout (30 minutes; `dock builder update NAME --timeout 60`) |
| Pulling the image | 30 minutes |
| Starting the container | 5 minutes |
| The pre-deploy command, the health check | the service's own timeouts |

The registry's cleanup (a prune, which stops the registry while it
collects unused layers) never holds a build: a build that needs the
registry stops the collection, and the next prune finishes it. While a
release waits for the registry or a build slot, its progress says so.

**Why it failed.** Dock keeps a diagnosis of every failed release, captured as it
fails: the likely cause from a small set of rules (the app listening on
another port than the one checked, an out-of-memory kill, a start command
the image lacks, a variable the app needs and the release doesn't set, a
health check path that answers 404, a failing pre-deploy command, ...),
what was ruled out, and the evidence: the health check's answer, the exit
code, what changed since the last release that served, and the last lines
of the container and the build. The release's page shows it with the fix
as its first button; `dock diagnose` prints it (`-r N` for an older one,
`--json` for all of it), and agents call MCP `diagnose`. When no rule
matches it says so and shows the evidence. A service keeps its last 20
for 30 days.

**What's in the image.** Once a release is live and no build or deploy
has run for a minute, Dock scans its image for known vulnerabilities on a
builder:
Syft lists every package, Grype matches them against its database. A scan
never slows a deploy: one that arrives stops it, and it runs again later.
The service's overview says so only while the live image has critical or
high findings, with what fixes the worst: rebuilding on a newer base
image (operating system packages) or upgrading the app's dependencies.
Images in the sidebar lists every image the organization runs. `dock
vulns` prints a service's, `dock vulns --all --production` everything
in production, `dock scan` matches again, `dock sbom` prints the package
list (`--format cyclonedx-json` or `spdx-json` for other tools). An image built from a Dockerfile names the image it was
built on, and once a day Dock checks whether that tag has a newer image:
then a redeploy rebuilds on it and picks up its fixes. Production images are scanned only on builders that scan
production (`dock server update NAME --scans production`, apart from what it
builds); CI images by the digest they were pulled by.

Each builder gets a newer vulnerability database once a day, and every
live image is matched again from its package list. A live release that
gets a critical vulnerability it didn't have alerts (`dock alerts vulns
high` for high ones too, `off` for none). When one doesn't matter where
it runs, ignore it from the image's page, or with `dock vulns ignore
CVE-2026-22451 --package sharp --reason "..."`: for the service, `--in
project` or `--in org` (admins), for 90 days (`--days`), or `--always`
(admins). It stops counting and alerting there and stays listed as
ignored; `dock vulns ignores` and Images, Ignored list every one.

The same happens when a live release crash loops, or stays unhealthy
after Dock restarted it: the alert waits a few seconds for the diagnosis
and says the likely cause, the service's page names it, and the
release's page shows the evidence (`dock diagnose` without `-r` shows the
newest).

**If the daemon restarts mid-deploy**, the in-flight release is marked
`failed` ("daemon restarted during deploy") and the active one keeps
serving.

One deploy per service at a time: a second one gets `deploy_in_progress`
(exit code 5). Wait and retry, or cancel the one that runs.

### Cancel a deploy

```sh
dock release cancel          # the release deploying now
dock release cancel 42       # that one, if it still deploys
```

Any step before traffic moves can be canceled: queued, building (pushing
and pulling too), the pre-deploy command, starting, the health check. The service's page
has a Cancel action while a release deploys, and agents call MCP
`cancel_deploy`. It needs the deploy permission, like deploying.

What the release started is removed, as on a failure: a build stops, its
container goes, its port is freed. The release that served keeps serving
(a stateful service's, stopped first, starts again), and the changes the
release carried are staged again (`dock changes`). The release reads as
`canceled`, not `failed`: no alert, no diagnosis, nothing in Needs
attention. Following it (`dock deploy`, `dock release wait`) exits 10,
`deploy_canceled`.

Once the switch-over began it is too late: the cancel is refused, the
release goes live, and `dock rollback` takes you back. A pre-deploy
command that already finished (a migration) isn't undone; one that is
running is stopped where it is.

## Pre-deploy command

A command each new release runs before it gets traffic, typically database
migrations:

```sh
dock service update --pre-deploy-command "npx prisma migrate deploy" --pre-deploy-timeout 15m
dock apply
```

or in `dock.toml` (`deploy.pre_deploy_command`, `deploy.pre_deploy_timeout`,
`deploy.pre_deploy_snapshot`), or in the UI in the service's **Settings**.

Once the image is built or pulled, Dock runs the command with `sh -c` in a
one-off container of the **new** image, on the release's server: same
variables as the release (`DATABASE_URL` and the rest), same memory and CPU
limits, on the environment's private network, so `db:5432` resolves. It
mounts no volumes. Nothing has been started or stopped yet, stateful
services included, so the old release keeps serving while it runs. The
output goes to the release's build log (`dock logs --build`, the release
page in the UI).

With `--pre-deploy-snapshot` (off by default), every deployed stateful
service in the environment is [snapshotted](databases.md#snapshots) first,
the release's own included: a quick copy on the server to put back if the
migration goes wrong. Each snapshot is a line in the release's events
("Snapshot 12 of db taken before the pre-deploy command"). A failed
snapshot fails the release before the command runs, so nothing has
changed; fix the cause (usually disk) or turn the setting off with
`--pre-deploy-snapshot=false`.

- Exit 0: the deploy continues (start, health check, cutover).
- Any other exit code, or the timeout (default 10 minutes, at most 1
  hour): the release is `failed` with `deploy_failed`, the last lines of
  output are in its events, and the old release keeps serving. Nothing is
  rolled back in the database: write migrations that the release still
  serving can live with (expand first, contract in a later release).

Releases that build or pull a new image or change config run it: source
and image deploys, `dock apply`, git pushes and clones. Rollbacks and
restarts don't, since they run an image that already served traffic (an
older migration tool may refuse a schema a newer one migrated); run the
command by hand if a rollback needs it. To skip it once, remove it, deploy,
and set it again.
