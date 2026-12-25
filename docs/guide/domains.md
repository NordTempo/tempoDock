# Custom domains

Any hostname, any number per service, added or removed at any time. Nobody
edits proxy config: the daemon renders Caddy's whole config from the
database and loads it atomically.

```
$ dock domain add shop.example.com
Added shop.example.com → web (production)
Prove control:  TXT  _dock-challenge.shop.example.com  →  dock-verify=…
Point DNS:  A  shop.example.com  →  203.0.113.10
Waiting for the TXT record... ok. Waiting for DNS... ok. Issuing certificate... ok.
https://shop.example.com is live.
```

DNS can be set before or after adding. The command waits up to
`--timeout` (default 5 minutes; `--detach` returns at once); still waiting
after that is not an error, the server keeps checking. Status updates live.
A service's first domain redeploys it so its port is published; the
command follows that release first, and when it fails, the command fails
like a deploy (exit 6) and says why.

## Proving control

A custom hostname is routed and gets a certificate only once a TXT record
proves your organization controls it: create
`_dock-challenge.<hostname>` with the value `dock domain add` printed (also in
`verification` in the API, and in the UI). Until it is there the domain is
`waiting_for_dns` and the reason says which record is missing. Hostnames
under the server's base domain, generated ones, domains from a connected zone and
domains an operator adds need no proof (`verified` is `true` at once).

Several organizations may claim a hostname nobody proved yet; the first to
verify holds it, and the others' domains turn `error`. A hostname another
organization proved is refused. `dock domain check shop.example.com` checks
the TXT record, DNS and certificate now instead of at the next retry.

## DNS records

`dns_records` lists the records that route the hostname; any one of them
is enough. The TXT record above comes on top.

| Hostname | Record |
|---|---|
| Apex (`example.com`) | `A` → the server's `public_ip` |
| Subdomain (`shop.example.com`) | `A` → `public_ip`, or `CNAME` → the service's generated domain (offered when it has one) |
| Generated | None; the wildcard covers it |

Only IPv4 is offered. The check flags any other address the hostname
resolves to (an old `A` or an `AAAA`) as "not this server; remove that
record", because a CA may validate against it. Without `public_ip` in the
server config, no `A` record is shown and DNS can't be checked.

Records proxied by Cloudflare (orange cloud) or another CDN resolve to the
proxy, not the server. When the addresses don't match, the check requests
`https://<hostname>/` like a visitor and looks for the server's
`Dock-Server` header; if it comes back, the domain is `active`. Set
Cloudflare's SSL/TLS mode to Full (strict): in Flexible mode Cloudflare
talks plain HTTP to the server, which redirects back to HTTPS in a loop,
and the check reports that as an `error`.

## Status

```
added → waiting_for_dns → issuing_certificate → active
                                 └────────────→ error (with reason)
```

| Status | Means | Do |
|---|---|---|
| `added` | Not checked yet | Wait a few seconds |
| `waiting_for_dns` | DNS doesn't point here yet. `status_reason` says what it resolves to | Create the record; DNS caches may take a while |
| `issuing_certificate` | DNS is right, certificate on its way | Wait |
| `active` | Serving at `url` (`https://`, or `http://` with `disable_tls`) | |
| `error` | DNS is right but the certificate is invalid, or still missing after 10 minutes, or DNS also points somewhere else. `status_reason` says why | Fix and wait for the next check |

Checks back off from 5 s to 5 min per domain, so a fix can take up to five
minutes to show (`dock domain check` checks at once). With `disable_tls`, a domain is `active` as soon as DNS is
right. Until then each domain also carries `checked_at` (the last check)
and `resolved_ips` (what the hostname resolved to then), shown in the UI as
"checked 20s ago, now resolves to ...". They are kept in memory, so they
are empty for a moment after the daemon restarts, and active domains are not
checked again.

```sh
dock domain list            # status, reason, DNS records
dock domain list --wide     # plus URL, last check and what it resolved to
dock domain list --json     # everything, machine-readable
```

## A name on your own network

A hostname whose DNS names only private addresses (`192.168.x.x`,
`10.x.x.x`, a tailnet's `100.64.x.x`) works for the people on that network
and nobody else. There is no setting for it: the check sees it and asks the
address itself whether this server answers there.

```
$ dock domain add app.home.example.com
Added app.home.example.com → web (production)
Point DNS:  A  app.home.example.com  →  203.0.113.10
! No certificate, so https fails: Let's Encrypt can't reach a private address. A platform operator can connect the DNS provider that holds home.example.com (`dock dns add --platform`) and make home.example.com the server's base domain (`dock server update <server> --base-domain home.example.com`), and Dock gets one for every name under it. Or upload one that names it (`dock certificate add`)
It points at 192.168.1.20, this server on your network. Only people there can open it.
For everyone, point it at 203.0.113.10 instead.
```

- **It needs a certificate from elsewhere.** A certificate authority can't
  visit a private address, so Dock doesn't ask for one there. Two ways:
  upload one that names it (`dock certificate add`), or have a platform
  operator make its parent the server's base domain, which gets
  `*.home.example.com` a certificate through a connected DNS zone (see
  [Generated domains](generated-domains.md)). Until then it is an `error`
  with that reason, but raises no alert. A proxy on your network that holds
  the certificate and passes visits on to this server counts too.
- **Another machine's private address** keeps the domain in
  `waiting_for_dns`. The reason names this server's address on the network
  and its public one.
- **It gets no uptime check**, as no probe could reach it.
- **When the zone's own name servers give a public address** (this server's,
  or that of a proxy like Cloudflare), and only your network's DNS says the
  private one, the domain is public, and gets its certificate as any other.
- **Dock looks again every few minutes**, also once it works, so a record
  that opens it to everyone, or a certificate that ended, is noticed.

The API says `private`, and `local_ip` for a name at another machine.

## Paths

`shop.example.com/api` can go to another service than the rest of
`shop.example.com`. The hostname is added to one service, which gets
everything; then a path is added to the service that should have it:

```sh
dock domain add shop.example.com -s web
dock domain add shop.example.com/api -s api
dock domain add shop.example.com/api/admin -s admin
```

In the UI, **Add path** is on the domain in its service's Settings. The
service a path goes to lists it under Domains too, and **Add domain or
path** there takes `shop.example.com/api`.

| Request | Goes to |
|---|---|
| `/`, `/cart`, `/apix` | `web` |
| `/api`, `/api/`, `/api/users` | `api` |
| `/api/admin/login` | `admin` |

- A path takes everything under it, so `/api/*` is saved as `/api`. The
  longest path that fits wins, and upper and lower case are the same.
- The service gets the URL as the visitor sent it, `/api/users`.
  `--strip-prefix` gives it `/users`, with `X-Forwarded-Prefix: /api`.
- A path has the [protection](access.md#access) of its service. When that
  is open to anyone, the path asks for what the domain asks for, so
  adding a path never opens part of a protected domain.
- While its service is stopped or has no release, a path answers `503`. It
  never falls back to the domain's service.
- The domain goes with its service. Archive `web` and
  `shop.example.com/api` stops too, though `api` still runs.
- Requests and errors count for the service that answers. Visitors in
  [Analytics](analytics.md) stay with the domain.
- The domain is in the same environment, or in
  [another project](#a-path-to-another-project). A path that goes to another
  service already is refused; `--move` takes it from that one.
- Redirects and [wildcards](generated-domains.md#wildcard-domains) have no
  paths. `/_dock` is Dock's own. A domain has at most 100.
- [Previews](previews.md) get the paths on their own address, and a
  [project file](../project-file.md) keeps them.
- `dock domain remove shop.example.com/api -s api` gives the path back to
  `web`; `/api/admin` would go to `api`. Removing the domain removes its
  paths.

### A path to another project

`shop.example.com/blog` can go to a service of project `blog`:

```sh
dock domain add shop.example.com/blog -s site -p blog -e production
```

- Both environments are on the same server, and you can deploy in both.
  Where the domain's environment asks for approval, someone who approves
  there adds the path: an access request covers one environment.
  An environment with such a path can't move to another server until the
  path is removed.
- Someone who can't see the other project sees that the path goes to
  another project, not to which.
- Either side ends it: `dock domain remove shop.example.com/blog` with the
  service that gets it, or with the domain's own. Removing the domain
  removes the path from `blog` too.
- Previews and project files leave it out.

In the UI, **Add path** also lists the services of other projects where you
can deploy, under their project's name.

## Rules

- A hostname belongs to at most one service. Adding a taken one fails with
  `hostname_taken` (exit code 5).
- Adding and removing domains needs the `deploy` scope.
- Adding the first domain to a running service whose port isn't published
  yet starts a `config` release that publishes it (returned as `release`).
- `dock domain remove shop.example.com` stops routing it immediately.
  Hostnames of the service that redirect to it stay, and the command
  warns about each: remove them too, or they send visitors to a
  hostname that no longer serves.
- The service receives `DOCK_PUBLIC_DOMAIN` on its next release. Until then
  Dock says which variables have [the old address](variables.md#when-the-domain-changes),
  and `dock redeploy` gives them the new one without a build.
