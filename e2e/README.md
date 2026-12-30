# e2e

Scenarios against a live Tempo Dock, the way a user drives it: the API,
the CLI and real traffic through the proxy.

| Script | What it covers |
| --- | --- |
| `run.sh` | apps from source, Postgres, zero-downtime deploys, failures, scoped tokens, daemon crashes |
| `features.sh` | pre-deploy, stop/start, `dock run`, locks, logs and drains, snapshots, moves, apply, health, nodes going down, backups, Slack alerts against a mock |
| `release.sh` | the release walk: traces, the analytics script and crawler rules in Dock's proxy, status pages, vulnerability scans, MySQL/Redis data, diagnose, sleeping environments |
| `templates.sh` | every app template deploys and serves; its own images are removed after it, so the run fits on the disk |
| `traces.sh`, `metrics.sh` | OTLP traces and metrics, on their own servers |
| `analytics-*.sh` | Dock Analytics with a headless browser, on their own containers |
| `drain.sh` | `dock server drain` of a node under load: Postgres, Redis, a volume and stateless apps move with no failed request and every acknowledged write kept |
| `restore.sh` | a volume backup of a service that isn't a template database: restored in place (the file is back, the safety snapshot is named and undoes it) and into a copy (`--as`) |
| `pitr.sh` | point-in-time restore with the slot's S3 store: restores to a time between writes, across a replaced container, of a stopped database, to latest, across off and on (the window as two ranges), in place, with the storage stopped under load (segments wait and catch up, a restore meanwhile is refused); the archiver under write load and idle |
| `checked.sh` | backups in the slot's S3 store: a volume added since the backup, a copy that can't start archived with an alert, the repository check failing and passing, a restore drill |
| `upgrade/run.sh` | one published release updated to another, with data checks |
| `sso.sh` | single sign-on through a real Keycloak over HTTPS (its own CA, in the slot): the oidc kind and the keycloak preset, invites, refusals, step-ups, logout |
| `recover.sh` | a lost server: backups in a MinIO bucket, the control plane removed with everything on it, `install.sh --restore-from-bucket` on a fresh one, `dock admin recover --yes`, then the database's rows, the app and the old token are checked. `RECOVER_FROM=sftp` runs it from an SFTP server instead. Removes the slot's control plane: run it last or in a slot of its own (`e2e/vm/up.sh 0`) |
| `move-control-plane.sh` | the control plane moves onto a node with `install.sh --restore`: a cut-short archive is refused, the node's database and app keep their containers and answer throughout, the old token works, the other node follows, and the old server comes back as a node. Leaves the slot's control plane on node1: run it last or in a slot of its own (`e2e/vm/up.sh 2`) |
| `fresh-install.sh` | the README's install on bare Debian 12/13 and Ubuntu 22.04/24.04: piped install with Docker, CLI login, a template, re-run, uninstall, a failed download changing nothing, the site's `install.sh` refusing another key and installing the latest release |
| `nightly.sh` | all of the above that fits one cycle, every night (below) |
| `repeat.sh` | one scenario N times, a line per run, for failures too rare for one run |

Each scenario prints `ok:` and `FAIL:` lines and exits non-zero when one
failed. They never run against production: `lib.sh` refuses its address,
and the CLI always runs with `DOCK_URL`, never a context from your config.

## Before a merge: e2e/affected.sh

`e2e/affected.sh` maps the files a change touches to the scenarios that
exercise them (`e2e/affected.txt`), runs those on a slot of its own built
from this checkout, and prints a table for the pull request. `--list`
only names them, and so does `make check`. Started under a heavy lock, it
gives the lock back once its servers are up. When a new part of Dock can
only be proven on real servers, add its line to `e2e/affected.txt`.

## Servers: e2e/vm

```sh
make web build caddy-binary # what the servers run
e2e/slot up            # a free slot: a control plane, a node, MinIO
source /tmp/<slot>/env # the line it printed: DOCK_URL is the slot's
e2e/run.sh perms       # scenarios, and dock, talk to the slot only
e2e/slot down
```

`e2e/slot up [NAME] [--nodes N]` picks the first free slot marked "any"
below (or NAME), runs `e2e/vm/up.sh` for it and prints `source <env
file>` with the slot's `DOCK_URL`; `e2e/slot env` prints them again,
`e2e/slot list` shows which slots are up and whose, `e2e/slot down`
removes the servers. A slot belongs to the checkout that brought it up:
another checkout's `up` or `down` refuses it, as it does a slot up
without a claim and those whose Used by names a script, which takes no
lock (`--force` takes them), and two of your commands never work on one
slot at once. Slots need Linux and Docker.

Underneath, `e2e/vm/up.sh [NODES]` starts a control plane and NODES
nodes as privileged systemd containers with their own Docker, installed
with `deploy/install.sh` from `bin/dock` and `bin/dock-caddy`, and
writes `/tmp/$SLOT/env`; `e2e/vm/down.sh` removes them. A server that
doesn't end up running the Caddy it was given fails the run
(`e2e/vm/runs-caddy.sh`). Their Docker pulls Docker Hub's images from
Google's mirror of it (`e2e/vm/daemon.json`), which doesn't count
against Docker Hub's pull limit, and from Docker Hub what the mirror
lacks. Both take the slot from `E2E_SLOT` (default `e2e2`) and
`E2E_SUBNET`: containers `$SLOT-cp` and `$SLOT-node<N>`, network
`$SLOT-net`, state `/tmp/$SLOT`. Two slots never touch each other's
servers, so each has its own subnet. This table is the list of slots
`e2e/slot` reads:

| Slot | Subnet | Used by |
| --- | --- | --- |
| `e2e2` | `10.250.250.0/24` | `up.sh` and `lib.sh` by default |
| `e2e-a` | `10.250.244.0/24` | any |
| `e2e-b` | `10.250.245.0/24` | any |
| `e2e-c` | `10.250.246.0/24` | any |
| `e2e-nightly` | `10.250.251.0/24` | `nightly.sh` only |
| `e2e-nightly-fresh` | `10.250.252.0/24` | `nightly.sh`'s `fresh-install.sh` |
| `e2e-nightly-recover` | `10.250.253.0/24` | `nightly.sh`'s `recover.sh` |
| `e2e-fresh` | `10.250.255.0/24` | `fresh-install.sh` by hand (`E2E_FRESH_SLOT`, `E2E_FRESH_SUBNET`) |
| `e2e-rw` | `10.250.241.0/24` | real-world tests by hand (drains, alert channels, Cloudflare, GitHub Apps) |
| `e2e-rw-sso` | `10.250.242.0/24` | real-world tests of single sign-on |
| `e2e-rw-slack` | `10.250.243.0/24` | real-world tests of Slack alerts |
| `e2e-rw-recover` | `10.250.247.0/24` | real-world tests of recovering a server |

A new scenario names containers through `$SLOT` and addresses through
`$SUBNET_PREFIX` (both from `lib.sh`), never `e2e2-*` or `10.250.250.*`,
so it runs in any slot. Apps are reached with `http_get`/`http_code`,
which go through `E2E_PROXY`; after creating a project, `use_proxy_of`
points it at the server the project was placed on.

Several slots at once need more inotify instances than the default 128
(each server runs systemd and Docker as root): the dev VM has
`fs.inotify.max_user_instances = 1024` in `/etc/sysctl.d/90-dock-e2e.conf`.

Each slot gets an S3 store, MinIO as `$SLOT-minio` on `.30` with a bucket
`dock`; its address and keys are `E2E_S3_*` in the env file (`E2E_S3=0`
leaves it out). Nothing uses it until a scenario adds it as a storage
connection (`pitr.sh` does, and moves the backups there).

`E2E_RELEASE=v0.54.2 e2e/vm/up.sh` installs a published release instead
of the local builds; `E2E_VM_MEMORY=5g` caps each server's memory.

## The nightly run

`e2e/nightly.sh` runs every night at 03:00 Europe/Oslo from a systemd
user timer on the dev VM (the servers live there, out of reach of
GitHub's runners):

1. checks out main's newest commit whose `ci` run passed, in
   `~/.cache/dock-nightly/src`, runs `make perf-bench` with timing
   budgets enforced against the baseline (CI judges a pull request's
   timings only against its base, docs/performance.md) and
   `make test-property` long (thousands of core's random sequences where
   CI runs a hundred, some under the race detector), and builds it into
   a directory release (`v<next patch>-nightly.<date>.g<sha>`);
2. starts the `e2e-nightly` slot (a control plane and two nodes) with the
   latest published release;
3. points the control plane's `[updates] source` at the build and runs
   `dock update apply`, while a hammer sends requests to an app on each
   server: one failed request fails the night, except what a
   changed `dock-caddy` does to connections while the update restarts it, for
   at most 250 ms: any number refused, and at most 4 cut on each server (`e2e/proxy-gap.sh`; `results.tsv` lists each
   as `allowed`). A node is offline for the
   first update, so it keeps the release until a second one, and a Postgres
   database moves to it and back in between, and to it again after;
4. runs each scenario of `SUITE` in `nightly.sh` in its own process and
   log, with a 45 minute cap each, no retries (of the app templates: the
   databases, those changed in the last two days, those whose last run
   failed, and the seventh that passed longest ago;
   `--now templates/all` runs them all), then `fresh-install.sh`
   on bare servers of its own (slot `e2e-nightly-fresh`) and `recover.sh`
   on a control plane of its own (slot `e2e-nightly-recover`);
5. removes the servers.

Only the benchmarks and the property tests hold `/tmp/dock-heavy.lock`;
the build and the scenarios run beside other work. It skips the night when
less than 8 GB of RAM is free, skips a benchmark or property step that
waited 30 minutes for the lock, and caps the whole cycle at 4 hours. When less than 15 GB of
disk is free it stops with one failure, `host/disk`, instead of failing
every scenario after it. A commit that passed the last scheduled run, over
the same release, isn't run again.

**Results.** Everything goes to `~/.cache/dock-nightly/<date>/`:
`nightly.log`, one log per step (`perf-bench`, `build`, `up`, `update`, ...) and per
scenario (`run-apps.log`, `features-lock.log`, ...), `results.tsv`, and
`soak-<server>.out` from the update's hammers. A failed scenario also
leaves `<scenario>.<server>.journal`, what dock logged on each server
while it ran (the servers are gone by morning). Each night adds one line to
`~/.cache/dock-nightly/history.log`. A failure opens one issue labelled
`nightly` (or comments on the open one) with the failed scenarios and
their last log lines, redacted (when the repository has issues turned on), and POSTs a summary to the webhook in
`~/.config/dock-nightly/webhook-url`, which tells the coordinator thread.
The first night that passes closes the issue.

```sh
e2e/nightly.sh install       # clone, write and start the timer (once)
e2e/nightly.sh status        # next run, last results
e2e/nightly.sh pause         # stop the timer; resume starts it again
e2e/nightly.sh --now         # a full cycle now, as the timer runs it
e2e/nightly.sh --now --here --keep --no-report run/apps features/lock
                             # this checkout, two scenarios, servers kept,
                             # nothing reported
```

**Flaky scenarios** are fixed, or quarantined: a line in
`e2e/nightly.quarantine` (`suite/scenario reason`) skips it, and the log
and the issue list it. Nothing is retried: a scenario that passes only on
a second try is a bug in the scenario or in Dock.
