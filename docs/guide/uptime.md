# Uptime checks

An uptime check fetches a URL on one of the service's domains from outside
the server that serves it, so "production is down" reaches you within a
minute or two, even when the container still runs.

```sh
dock uptime add https://shop.example.com/health          # GET every minute, expects 200
dock uptime add https://shop.example.com/ --status 3xx --interval 5m --timeout 5s
dock uptime update 3 --failures 5 --retry 30s --slow 2s  # when it counts as down
dock uptime list                                         # state, 24h/7d/30d uptime, last probe, blips
dock uptime domains                                      # checks the verified domains without one
dock uptime remove 3
```

Dock adds a check by itself:
`GET https://<domain>/` every minute, expecting 200, marked `auto`, when a
domain that serves the service (not a redirect) is verified, or at the
service's first live release for domains verified before it. A domain
whose DNS names only private or tailnet addresses gets none, also with
**Check N more domains**, since no probe could reach it, and neither does a pull request preview's domain:
add one by hand if you want it, and it goes when the preview closes.
Removing the domain removes its check; you can
remove an auto check like any other (Dock doesn't add it again) or replace
it with your own. Uptime checks aren't part of `dock.toml`, so `dock apply`
and `dock project export` leave them alone. **Check N more domains** in the
service's Settings › Health and uptime (or `dock uptime domains`) adds
checks for the domains without one, as many as there is room for.

- A probe is one `GET`, redirects not followed. Up means the expected
  status (a code, or `2xx`/`3xx` for any of the class) within the timeout.
- Another online server probes, picked by the check so checks spread
  over servers; with no other server, the control plane probes its own
  apps, which sees the app and Caddy failing but not the network or DNS.
  The UI and `dock uptime list` say which server probes.
- Only confirmed downtime counts. After a failed probe Dock probes again
  every 20 seconds (the retry interval, 10 to 60 s) instead of waiting a
  whole interval, and 3 failures in a row (1 to 10) make the check down:
  an `uptime_down` alert (critical) on the alert channels, resolved by the
  next successful probe. Downtime runs from the first of those failures.
- Before a check is down, its last failing probe is repeated from a
  second server: the control plane when another server probed, else
  another online server. If that one passes, the failure was on the
  prober's side (its network, its DNS), not the site's: a **probe
  problem**, with no alert and no downtime. Turn it off per check
  (`--confirm=false`); with a single server, or a domain behind a
  password or Dock login (probed from the control plane only), there is
  no second server and the UI says so.
- Failures that stop before the check is down are a **blip**. Blips and
  probe problems are in the check's history (the Uptime section's
  History, `dock uptime list`), never in its uptime percentages, on
  status pages or in alerts.
- A slow answer counts as up unless you set `--slow` (a duration below
  the timeout, such as `800ms` or `2s`; `0` turns it off): then a slower
  answer is a failure. An answer past the timeout always is.
- Interval 30 seconds to 1 hour (default 1 minute); timeout 1 to 30 seconds
  and below the interval (default 10 s); at most 10 checks per service.
  In the UI, the failures, retry interval, timeout, slow rule and
  second server are under a check's **Advanced…** (and **Advanced** when
  adding one).
- A service that gets a [path](domains.md#paths) of another service's
  domain can check URLs under it (`https://shop.example.com/api/health`).
  None is added for it, since an API rarely answers at its path itself.
  Removing the path removes its checks.
- Checks go on verified domains only (the TXT record in [Proving control](domains.md#proving-control)), and removing
  a domain removes its checks. Probes reach public addresses on ports 80
  and 443 only: a domain that resolves to a private, tailnet, Docker or
  cloud metadata address reads as down ("the domain resolves to an
  address that isn't public"). A site only on your LAN can't be checked.
- An organization has at most 100 checks, its outside checks included.
  Checks of archived services and closed previews don't count. When the
  limit is reached and a domain has no check, Settings › Health and
  uptime says so.
- Dock runs at most 8 probes at once, 2 per organization, and that is
  where the 100 comes from: 100 checks at the shortest interval still
  leave each probe 0.6 seconds, more than a healthy site takes. When
  probes are slower than that (many sites hang until their timeout), a
  due check waits in line, so checks run late but none is left out.
- Project admins add and remove checks; everyone who can read the service
  sees them: the service's Settings › Health and uptime (checks, a
  24-hour strip, uptime over 24 hours, 7 and 30 days, a history of
  incidents, blips and probe problems, and next to them
  Dock's own health check of the container, the view from inside), the
  service's Overview (up or down and the last incident) and `dock status`.

History is kept per minute for a day and per hour for 30 days; blips and
probe problems for 7 days, downs for 90.
