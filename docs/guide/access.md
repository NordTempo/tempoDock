# Redirects, access and headers

## Redirects

```sh
dock domain add www.example.com --redirect-to example.com
```

Permanent `308` redirect to the other hostname, keeping path and query.
Typical: `www` → apex. A redirect domain gets its own certificate. A
redirect that Dock's other redirects would lead back from (a loop) is
refused.

A hostname in a connected Cloudflare zone can also redirect to any URL at
Cloudflare's edge, with no service and no server involved. Dock
makes a Single Redirect rule and a proxied placeholder record, both marked
as its own; the token needs Zone › Dynamic URL Redirects › Edit (called
Single Redirect in older token screens). Keep the hostname one label
below the zone (`go.example.com`, not `go.links.example.com`): Cloudflare's
free edge certificate covers only the zone and `*.zone`, so `https://` on
a deeper name fails at Cloudflare unless the zone has a certificate for
it (Advanced Certificate Manager). `http://` works either way, and Dock
notes it on such a redirect.

```sh
dock cloudflare redirects add instagram.example.com https://instagram.com/acme   # 302 by default
dock cloudflare redirects add docs.example.com https://example.dev/docs --code 301 --keep-path
dock cloudflare redirects set instagram.example.com --code 301
dock cloudflare redirects                       # each one's state
dock cloudflare redirects remove instagram.example.com
```

A redirect belongs to the level its connection is on: an organization's
(its admins) or the platform's (`--platform`, operators).

## Access

By default anyone can open a service's domains. To keep one off the
public internet:

```sh
dock access password --username team   # prompts for the password twice
dock access login                      # members signed in to Dock
dock access public                     # anyone again
dock access                            # which one is set
```

In the UI it is the line above the domain list on Settings, Domains ("Open
to anyone", "Password for team", "Dock login") with Change. It covers
every domain of the service, generated ones included, and the
[paths](domains.md#paths) that go to it, and takes effect at once. Each
environment's service has its own setting, so staging can be private while
production is public.

| Mode | Visitors | The app gets |
|---|---|---|
| `public` | Anyone | |
| `password` | Type the username and password (HTTP basic auth; `curl -u team:...` works) | `X-Dock-User: team` |
| `login` | Are sent to Dock to sign in, then back. Members who can read the service's environment get in; the sign-in lasts 12 hours | `X-Dock-User: <their email>` |

Notes:

- `login` sends visitors to Dock's [public address](network.md#public-address) if one
  is set, else to its private one, so people off the tailnet need the
  public address.
- Requests from scripts to a `login` service get `401`; use `password` for
  machine traffic and webhooks.
- [Uptime checks](uptime.md) of a protected service's domains pass
  the password or the login: Dock's own probe signs itself in for that
  hostname, a minute at a time, and the app sees
  `X-Dock-User: dock-uptime`. Such a check is always probed from the
  control plane. Only the probe gets past a password this way; a
  visitor's Dock login never does. A `password` service on a server whose
  dock is older than this keeps answering the probe `401` until the
  server is updated.
- Turning `login` off and on again signs everyone out. A disabled user can
  keep a sign-in for up to 12 hours.
- `X-Dock-User` is always set by Dock; a value the client sends is
  replaced, and so is `X_Dock_User`, which some app servers read as the
  same header.

## Security headers

Dock's proxy adds these to a service's responses that don't set them,
its own answers included (a password's `401`, the stopped page), but not
to [redirect domains](#redirects):

| Header | Value |
|---|---|
| `Strict-Transport-Security` | `max-age=31536000` (only over HTTPS; no `includeSubDomains`, no `preload`) |
| `X-Content-Type-Options` | `nosniff` |
| `Referrer-Policy` | `strict-origin-when-cross-origin` |
| `X-Frame-Options` | `SAMEORIGIN` |

A header the app sends itself is left as it is, so an app that sets its
own `X-Frame-Options` or HSTS keeps it. There is no
`Content-Security-Policy`: only the app knows what its pages load.

It is on for services created since Dock added it and off for older ones.
It is a setting like the port, staged and put live by the next deploy or
Apply, and each release keeps the value it was deployed with, so a
rollback brings that back:

```sh
dock service update --security-headers=false   # e.g. a widget other sites frame
dock service update --security-headers         # on again
```

In the UI it is the Security headers row under the domain list on
Settings, Domains. `[deploy] security_headers = false` in
[dock.toml](../dock-toml.md) turns it off from the repository. A server
whose dock is older than the control plane's serves the routes without
them until it is updated.
