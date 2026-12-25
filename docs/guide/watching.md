# Logs and errors

What Dock shows about running services, and where it sends word when
something breaks. Traces and app metrics have their own page,
[Tracing](tracing.md); status pages theirs, [Status pages](status-pages.md).

## Monitor

A service's **Monitor** tab has its signals on one time axis: requests,
the share that failed (5xx), response time and CPU, or CPU and memory for
a service with no domain. A line through them marks where each release
went live, so a change in the numbers lines up with its cause.

Drag over the charts to pick a time, or click a release's name for the
time around it. With the keyboard, the arrows read a moment, and Shift
with the arrows, then Enter, picks a stretch. The views under the charts,
**Logs**, **Requests**, **Outgoing**, **Traces**, **Errors** and
**Resources**, then show only that time (app metrics keep the whole
range), and the address keeps it, so a link opens the same view. A
service with no domain has no Requests and Errors.

**Outgoing** has the requests the service makes to other sites, and
charts of its own: requests out, how many were refused (429 or 403) and
their response time. It needs traces from the app
([Tracing](tracing.md#what-a-service-calls)); without them the usual
charts stay.

The Overview has requests, the share that failed, CPU and memory (CPU
and memory with no domain), each compared with before the newest
release. When over 1% of requests fail since a release went live, and at
least three times the share before it, the Overview says so, with the
path that fails most and a rollback to the release before.

## Logs

**Monitor** opens on **Logs**, which follows the service's output live:
stdout and stderr, with error lines marked. Pick a release to read an
older one: when Dock replaces or removes a container it keeps its log, up
to 64 MB per service (compressed) and 30 days.

```sh
dock logs -s web --follow                  # live, on to each new release
dock logs -s web --grep timeout --since 1h # search
dock logs -s web -n 0 --since 2026-11-17T14:00:00Z --until 2026-11-17T14:10:00Z  # one stretch of time
dock logs -s web --release 41              # a release that no longer runs
dock logs -s web --build                   # the newest build's log
```

A **log drain** sends every service's output in an environment somewhere
else as it is written: `http` (JSON lines), `syslog` or `loki`. Admins
add them in the project's Settings, or with `dock logs drain add` (see
[log drains](#log-drains)). A slow drain never holds an app
up: its lines are dropped and counted instead.

## Log drains

A log drain sends the output of every service in an environment somewhere
else as the services write it.
Admins add them with `dock logs drain add` or under **Log drains** in the
project's **Settings**, **Variables**, under the environment's shared
variables:

```sh
dock logs drain add http https://logs.example.com/ingest --header X-Api-Key=...
dock logs drain add syslog tls://logs.example.com:6514
dock logs drain add loki https://loki.example.com --token - < token
dock logs drain list            # sent, dropped, last error, last sent
dock logs drain test http       # one test line, now
dock logs drain remove http
```

| Kind | What it sends |
|---|---|
| `http` | `POST` of `application/x-ndjson`, one JSON object per line: `time`, `stream`, `text`, `project`, `environment`, `service`, `release` |
| `syslog` | RFC 5424 over `tcp://`, `tls://` (octet counting) or `udp://` (a datagram per line); `APP-NAME` is the service, `MSGID` the stream, `HOSTNAME` `project.environment`, severity 6 for stdout and 3 for stderr. Ports default to 514, and 6514 for `tls` |
| `loki` | Loki's push API (`/loki/api/v1/push` is added to the URL), a stream per service and output stream, labelled `project`, `environment`, `service` and `stream` |

- **Secrets stay hidden.** URLs, headers and tokens are stored encrypted and
  never shown again; a user and password in an http(s) URL go as basic
  auth, `--token` as a bearer token. Lines are masked of the release's
  secret values, as `dock logs` shows them to someone who can't reveal
  variables.
- **Public addresses.** A drain can't send to the server's own addresses,
  link-local or cloud metadata addresses, or private ones (LAN, tailnet,
  container networks), checked again on every connection. A private
  address the operator lets apps reach (`[network] allow_private` in
  `config.toml`, see [App firewall](network.md#app-firewall)) is allowed
  too.
- **From now on.** A drain gets what services write after it is added, and
  after a restart of the daemon; a container that restarts resumes after
  the last line sent.
- **Never in the way.** Each drain queues at most 10,000 lines (4 MB) and
  sends them in batches of up to 1,000 lines, or what came within a
  second. When it can't keep up or its endpoint fails, new lines are
  dropped and counted, and it retries with backoff up to a minute. The
  counters start at zero when the daemon starts.

## Errors

**Errors** (the organization's view, and a page of each service) groups
errors from three places into issues:

| Source | Counted |
|---|---|
| Logs | A line with an error level, a panic or a stack trace; one error each, however many lines |
| Browsers | The site's JavaScript errors, from [Analytics](analytics.md) on the service's domain |
| Traffic | A minute in which at least 5 requests, and 5% of them, answered 5xx |

Errors that differ only in numbers, IDs or line numbers are one issue,
so an issue survives a deploy. Another missing column or table is
another issue. An HTML page an app wrote to its log, like the error page
of a site it called, is one error if any of its lines reads as one, named
by the page's title. An issue is **new** for its first day,
**spiking** while its last hour has at least 20 errors and 10 times its
usual rate, **regressed** when it comes back after being resolved, and
**resolved** by a person or by itself after 7 days without an error.
New, regressed and spiking issues alert, on the alert channels that
opt in to error alerts ([Alerts](alerts.md)), at most 3 open at a time
per service; a spike's alert resolves when the spike ends.
An error you don't want to hear about you **ignore**: it keeps counting,
but it leaves the open issues and doesn't regress or alert until the
ignore ends. Ignore it until it spikes for an error you expect (it comes
back with the spike's alert), until a time or for a number of errors
for one you will fix later (seen after that, it regresses and alerts),
or for good.

The organization's page has two halves. **Happening now** is what was
seen in the last hour: spiking issues first, then ones that came back and
new ones, with everyday errors folded into one line. **Stopped** is what
wasn't, with the older ones folded. "Seen in" tells who notices: visitors
in their browser, requests that failed, or only the logs. Issues that are
new, came back or began to spike since you last looked are bold, and the
menu counts them. They count as seen once you open the page with no
project picked, or none of them elsewhere. Titles leave out what isn't the
error, like a database's process number; `dock errors` prints them as
logged.

**Done** on an issue takes it off the page: **Fixed** resolves it (it
comes back if it happens again), **Expected** hides it until it spikes,
and the rest hide it until a time, for 100 more errors or for good. The
notice's **Undo**, or **Reopen** on the issue's page, brings it back.
Fixed and hidden issues fold at the foot of the page.

Some log lines read as errors and are none. Dock knows a short, built-in
list of them, and the lines themselves stay in the service's **Logs**
(`dock logs -n 0 --grep "Server Action"`, or `"Server Reference"`):

| Line | What Dock does |
|---|---|
| Next.js: `The Server Reference ID did not match the expected format`, with an ID no build makes, like `"x"` | Left out. A bot probed the site, and Next.js refused the request |
| Next.js: `Failed to find Server Action`, or that line with an old Next.js version's ID | Ignored until it spikes, by Dock. It is a tab that was open before a deploy, or a bot. Many in an hour bring it back with the spike's alert. It is under **Fixed and hidden**, and **Reopen** shows it like any other |
| Postgres: starting up, shutting down, not yet accepting connections, closing connections on command | Left out |

A deploy that fails opens issues for the errors its app logged, like a
live release. Two more things are left out: lines about Dock's own health
check getting a 404, and what the app wrote while Dock stopped it.
`dock diagnose` shows the failed deploy's output with the likely cause;
in the UI the service's Overview says it under its status, with the
environment where the same image runs, the settings that differ, and the
fix that fits (for a port, "Use staging's port 8080" saves it and deploys
the image again).

```sh
dock errors                     # the organization's open issues
dock errors -p shop -s web      # one service's
dock errors show 12             # where, how often, since which release, a sample
dock errors resolve 12          # seen again, it regresses and alerts
dock errors reopen 12           # undo a resolve or an ignore
dock errors ignore 12 --until spike   # expected: back only when it spikes
dock errors ignore 12 --until 7d      # or 24h, a time, or --more 100
dock errors ignore 12           # for good; unignore undoes it
```
