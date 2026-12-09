# Downloads counted at the proxy

Status: accepted

## Context

Dock Analytics counts what its script sees, so a file fetched outside a
page, such as `curl -fsSL https://dock.nordtempo.com/install.sh | sudo
bash`, isn't counted. The traffic counter has the request, but only as
one of a service's top paths per hour: no visitors, countries or
clients, and gone after 30 days. Asking the installer to report back
would run something on the visitor's machine, which the ePrivacy rules
treat as needing consent and people reading a `curl | sudo bash` script
rightly distrust. The request for the file itself reaches Dock anyway.

## Decision

**A site setting, `downloads`**: up to 20 paths (`*` for any run of
characters, slashes included, as in excluded paths; no placeholders,
query, spaces or control characters) whose requests
count. It goes to the routes with the site's analytics group
(`node.AnalyticsHosts.Downloads`), like `crawlers`.

**Caddy marks the lines; the node makes the events.** On a counted
route, a subroute matching the group's hostnames and download paths
(one `path_regexp`: Caddy's `path` matcher's middle `*` stops at `/`)
adds `dl` (the site and service, `3.40`: `log_append` takes one
placeholder or plain text, and a keyed route's release is a file
placeholder) and `ip` (the client's address) to the access log line the
traffic counter already gets. Other lines still carry no address. The
counter hands marked lines to the analytics ingest
(`traffic.Counter.OnDownload`), which records a served `GET` (2xx or
304) as a custom event named `download`, props `file` and `client`
(the bot catalog's name for an HTTP client, else `browser`), with the
visitor hash and IP prefix of any event. Crawlers, scanners and other
non-client bots are left out; the site's ignored addresses, excluded
paths and rate limits apply. The release is 0: the file, not the
release, is what was counted.

**Older parts.** The field is optional on the wire, so no protocol
bump: an older node counts no downloads.

## Consequences

- Downloads show in the Events view and `dock analytics events SITE
  download` with no new UI, broken down by file and client, and filter
  the dashboard like any event.
- A downloader counts as a visitor: someone who fetched the installer
  reached the site. Their browser and their `curl` are two visitors, as
  the hash includes the user agent.
- Only files Dock's proxy serves count. Release assets on GitHub keep
  their own download counts.

## Amendment: finished installs (2026-12-09)

Saile wanted finished installs counted too, silently. `deploy/install.sh`
fetches `https://dock.nordtempo.com/installed/server` (or `node`) once a
new install of a published release is through (not an upgrade, a
restore, a local binary or a release directory, so e2e runs stay out),
and `install-cli.sh` fetches `/installed/cli`. Nothing is sent but the
request, nothing is printed, a failure is ignored, and `DO_NOT_TRACK=1`
leaves it out. `curl -q` keeps a `~/.curlrc`'s headers out of it. The
site answers only those three paths with 204, and its downloads list
them exactly, so no other path under `/installed/` becomes an event. The install guide says so: counting
without saying would be the part that costs trust.
