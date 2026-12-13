# Statistics, checks and features

## Statistics

The daemon samples CPU, memory, disk and load of every server, and CPU,
memory and IO of every running service, once a minute from `/proc` and the
containers' cgroup files (no Docker API calls). Points are kept in SQLite:
one per minute for 24 hours, one per 10 minutes for 7 days, pruned
automatically. While someone watches a server or service live in the UI (or
the `/stats/live` streams), it samples every 3 seconds, and stops when they
leave. Service memory is the working set, the same number `docker stats`
shows.

A server's page in the console also shows where its disk goes: services'
volumes, images (running, kept for rollbacks, shared layers, not Dock's),
images a prune would remove, BuildKit's cache, Dock's own data and the
rest. Docker sizes every image and volume for it, which takes a few
seconds, so it is only read when someone asks: the page shows the last
reading at once and, when it is over a minute old, reads it again in the
background and updates in place.
Under it, **Prune** lists what each prune frees. **Prune all** runs the
safe ones now instead of waiting for `[retention] prune_disk_percent`:
images nothing needs (archived services', out of rollback windows, older
versions of Dock's own), the vulnerability database's leftovers and build
cache above `build_cache_keep_mb`. Each row prunes on its own, and the
rows below them each cost something later: older rollbacks (with the
registry, rolling back past the release before pulls them again), all of
the build cache (the next builds start cold) and the whole vulnerability
database (downloaded again before the next scan; with `[scan] offline`,
import one again with `dock scanning import`). Running apps and volumes
are never touched.

```sh
dock server disk ubuntu-4gb-nbg1-1                     # the same breakdown, and what each prune frees
dock server prune ubuntu-4gb-nbg1-1                    # everything nothing needs
dock server prune ubuntu-4gb-nbg1-1 --only scanner     # one part
```

## Host security checks

About once a day every server reads its own host for security problems
and the console's **Servers > Security** tab lists what it found, worst
first, across every server:
SSH that takes passwords or lets root in with one, ports open to the
internet that Dock didn't open, Docker's API on TCP, containers holding
the Docker socket, security updates and reboots waiting, automatic
updates off, no host firewall, and Dock's app firewall missing. Each
finding says what to run. The checks only read, as the `dock` user:
config files, `/proc`, the running containers and a simulated `apt-get
dist-upgrade` over the package lists apt already keeps. A file only root
can read (some `sshd_config.d` files) makes a check say it can't tell,
with the command to see for yourself. A provider's firewall in front of
the server doesn't show from the host: dismiss what it covers, with the
reason. New warnings open one platform alert per server. Only operators
and platform viewers see any of it.

```sh
dock server checks ubuntu-4gb-nbg1-1 --now                  # check again and list the findings
dock server checks dismiss ubuntu-4gb-nbg1-1 host_firewall --reason "Hetzner's firewall allows 22, 80, 443"
dock server checks restore ubuntu-4gb-nbg1-1 host_firewall
```

## Optional features

Vulnerability scanning, Dock Analytics and tracing take memory and disk a
small server may want back. Console › **Features** lists each with the
servers it runs on, its memory now (or at most) and its data on disk, and
switches it on and off.
Off stops its containers and jobs at once and asks whether to keep its
data: scanning's vulnerability database (3.4 GB on each builder,
downloaded again when turned on; with `[scan] offline`, import one again
with `dock scanning import FILE`) or analytics' events, replays and
errors. Tracing's spans always go with it. While analytics is off the
servers keep no events, and adding a site doesn't turn it back on.

```sh
dock features                                  # what each takes, and its switch
dock scanning off --remove-database            # stop scanning, free its database
dock analytics off                             # stop the store, keep its data
dock analytics on
```
