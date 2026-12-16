# Generated and Cloudflare domains

## Generated domains

```sh
dock domain generate
```

Gives the service `<service>-<project>[-<environment>]-<random>.<base_domain>`
instantly, with no DNS work. The environment part is left out for
`production`. The random part (7 characters) keeps others from finding
your services by guessing names;
it is made once, so redeploys, renames and moves between servers with the
same base domain keep the hostname. Hostnames generated before it keep
working unchanged; to swap one for an unguessable one, generate a new
domain and remove the old. Examples with `base_domain = "apps.example.com"`:

| Service | Generated |
|---|---|
| `web` in `shop/production` | `web-shop-k7m2q9x.apps.example.com` |
| `web` in `shop/staging` | `web-shop-staging-p4fz2ma.apps.example.com` |

Needs a base domain for the server (`base_domain` in its `config.toml`, or
`dock server update NAME --base-domain apps.example.com`) and one wildcard record,
`*.apps.example.com A <public_ip>`. A server behind a Cloudflare tunnel
Dock runs needs no wildcard when the base domain is in a connected zone:
Dock gives each generated hostname its own record to the tunnel, and the
domain turns active within seconds. Without a base domain
the command fails with a hint to add your own domain.

## Domains from Cloudflare

With a Cloudflare connection (`dock cloudflare add`, Settings › DNS
or the console), a
hostname in one of its zones needs no DNS work:

```sh
dock cloudflare zones                              # the zones domains can come from
dock domain add shop.example-apps.dev -s web --cloudflare
```

Dock routes the hostname through the server's Cloudflare tunnel (creating
or adopting one, also on a server with a public IP) and creates its
proxied CNAME; both go when the domain is removed. A record Dock didn't
make at that name is refused. Setup and tokens: [Tunnels managed by
Dock](network.md#tunnels-managed-by-dock).

## Domains from another DNS provider

With a connection to Hetzner, Route 53, DigitalOcean, OVH or Porkbun
(`dock dns add`, Settings › DNS or the console), a hostname in one of its
zones needs no DNS work either, on a server with a public address:

```sh
dock dns zones                                     # every zone domains can come from
dock domain add shop.example.org -s web --dns
```

Dock adds an `A` record per IPv4 and an `AAAA` per IPv6 address of the
server, needs no TXT proof, and follows the server when its addresses
change or the environment moves. It adds and removes only the values it
made: a TXT record at the name stays, and a record pointing somewhere else
is refused. Removing the domain removes Dock's values. `--dns` works for
Cloudflare zones too (the longest matching zone wins, Cloudflare on a
tie). Servers behind a tunnel, wildcard domains and redirects need a
Cloudflare zone.

### Wildcard domains

`*.<zone>` sends every subdomain of a connected zone to one service:

```sh
dock domain add '*.example-apps.dev' -s web   # quoted, so the shell leaves the * alone
```

In the UI, add it from Cloudflare with `*` as the name. The domains table
shows it as "every subdomain". It is always added from Cloudflare: Dock
creates one proxied `*.<zone>` CNAME to the server's tunnel and, on an
adopted tunnel, a wildcard route after its exact hostnames. Cloudflare's
edge holds the certificate, so none is issued on the server. Hostnames
other services have under the zone keep going to them; only names no
domain has reach the wildcard. Your app reads the visited name from the
`Host` header.

Only one level under the zone itself: Cloudflare's free certificate
covers `*.example-apps.dev`, not `*.shop.example-apps.dev`. A wildcard on
DNS Dock doesn't manage, one over a server's base domain, and one that
redirects are refused. Its check visits a random name under it; it gets
no automatic uptime check (add one for a page with `dock uptime add`).
