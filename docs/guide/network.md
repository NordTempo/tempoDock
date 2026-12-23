# Network and tunnels

Public firewall: 22, 80/tcp, 443/tcp, 443/udp (HTTP/3). Never expose the API
port to the internet: tokens travel over plain HTTP to it. To reach Dock
from anywhere, give it a [public address](#public-address) instead.

```sh
ufw allow 22/tcp && ufw allow 80/tcp && ufw allow 443 && ufw enable
```

How you reach the API and how the public reaches apps are separate choices:

| Setup | `LISTEN` | `DISABLE_TLS` | Apps reachable via |
|---|---|---|---|
| **Tailscale** (default) | Tailscale IP:7070 (auto) | `false` | Public IP, Caddy issues certificates |
| **LAN only** | LAN IP:7070 | `true` | LAN, plain HTTP. Point local DNS at the server |
| **Cloudflare Tunnel** | Tailscale or loopback | (n/a) | `cloudflared` → Caddy on `127.0.0.1:80`; Cloudflare terminates TLS |

On LAN setups anyone on the network can sniff tokens sent to the API. Prefer
Tailscale.

## Public address

Dock itself can be served at a hostname, over HTTPS, by the control
plane's Caddy, so people open invite links and CI deploys without joining
the tailnet. Set it in
the console (System → Address) or as an operator:

```sh
dock address set dock.example.com    # prints the DNS record to create
dock address                         # status: waiting for DNS, issuing certificate, active
dock login https://dock.example.com  # once it's active, from anywhere
```

Create the record it prints (`A` to the server's public IP, or the CNAME to
the tunnel on a tunnel server), without a CDN proxy in direct mode. The
certificate is issued once it resolves. The private address (`listen`)
keeps working beside it; `dock address remove` stops serving the public
one. The hostname can't also be an app domain or `[hooks] public_host`.
Invite links and GitHub commit status links use it.

## App firewall

Apps and builds reach the public internet, but not your private networks:
`dock-firewall.service` drops their traffic to

- private IPv4 (`10/8`, `172.16/12`, `192.168/16`): the LAN,
- `100.64.0.0/10`: the Tailscale tailnet,
- link-local (`169.254/16`, `fe80::/10`): cloud metadata endpoints,
- IPv6 unique local (`fc00::/7`), which includes Tailscale's `fd7a:115c:a1e0::/48`,
- the server itself on any address, so the API, SSH and anything else
  listening on it.

The same IPv4 ranges are dropped when written inside an IPv6 address, through
NAT64 (`64:ff9b::/96`) or 6to4 (`2002::/16`), and IPv6 ranges that carry an
IPv4 address some other way (`64:ff9b:1::/48`, `2001::/32`, `::/96`,
`::ffff:0:0/96`) are dropped whole.

Exceptions: containers in one environment reach each other (different
environments are isolated by Docker), they reach Caddy's ports 80/443 on the
server so apps can call each other by domain, the port of
`[traces] ingest_listen` (4318 by default) to send Dock their
[traces](tracing.md) on a tunnel server, and port 53 on the server's DNS servers (Docker forwards container
DNS to them). If the server's resolver is
Tailscale's MagicDNS (`100.100.100.100`), apps can resolve tailnet names but
still can't connect to them.

To let apps reach a LAN host, such as a NAS, a database or a registry to
pull images from, add it to the allowlist and re-apply:

```toml
# /etc/dock/config.toml
[network]
allow_private = ["192.168.10.20/32"]
```

```sh
sudo systemctl restart dock-firewall
sudo dock admin firewall apply --dry-run   # show the rules without applying them
```

How it works: iptables rules in the `mangle` table, in chains named
`DOCK-*` (`sudo iptables -t mangle -S`). They run before Docker's,
Tailscale's and ufw's filter rules, so those can't let traffic around them.
The service re-applies them whenever Docker starts. If the server's DNS
servers change, restart it, or apps lose DNS. Containers that Docker
restarts at boot run unfiltered for the moment before the service starts.

The rules cover dock's own networks: each environment's, BuildKit's and
the one backup jobs without an environment use (the control plane's
backup, moving backups to other storage). Nothing Dock starts runs on
Docker's default bridge (`docker0`), and a job that needs no network, such
as a volume snapshot, has none. A container you start yourself with plain
`docker run` is not covered. Backup storage on a private address has to be
in `allow_private`, for services' backups and the control plane's alike.
Docker's `nftables` firewall backend isn't
supported; the service fails with an error instead. To switch the firewall
off: `sudo systemctl disable --now dock-firewall && sudo dock admin firewall remove`.

Dock tells you when a server runs without the firewall. Applying the rules
leaves a marker (`/run/dock-firewall/applied`, gone after a reboot like the
rules themselves), and each server's daemon looks for it when it starts.
Without it the platform gets an alert, "The app firewall is not installed
on server NAME": the service failed, was disabled, or never ran. Run
`sudo systemctl restart dock-firewall` on that server, check
`systemctl status dock-firewall`, then restart its daemon
(`sudo systemctl restart dock`, or `dock-node` on a server that isn't the
control plane) to close the alert. A server whose firewall you switched off
keeps the alert open. The marker says the rules were applied, not
that they are still there: rules someone deletes by hand with `iptables`
go unnoticed until the service runs again.

## Cloudflare Tunnel

For servers without a public IP or open ports, like a homelab.
`cloudflared` dials out to Cloudflare and hands every request to Caddy, which
listens in plain HTTP on `127.0.0.1:80` only. Cloudflare's edge terminates
TLS, so apps are still `https://`. Nothing listens publicly and the home IP
never appears in DNS.

With a Cloudflare API token, Dock does the setup for you: see [Tunnels
managed by Dock](#tunnels-managed-by-dock). By hand:

1. **Zone.** Add a dedicated domain for app hostnames to Cloudflare, e.g.
   `example-apps.dev`, separate from your product's domain (cookies and
   reputation stay apart).
2. **Tunnel.** Zero Trust → Networks → Tunnels → Create a tunnel →
   Cloudflared, name it after the server. Copy the token from the install
   command it shows (the long `eyJ...` string). Skip its install steps.
3. **Ingress.** Send everything to Caddy: a public hostname `*.example-apps.dev`
   with service `HTTP` `127.0.0.1:80`. Use `127.0.0.1`, not `localhost`,
   which can resolve to `::1` where Caddy doesn't listen. For custom domains
   on other zones too, make it a true catch-all through the API instead:

   ```sh
   curl -X PUT "https://api.cloudflare.com/client/v4/accounts/$ACCOUNT_ID/cfd_tunnel/$TUNNEL_ID/configurations" \
     -H "Authorization: Bearer $CF_API_TOKEN" -H "Content-Type: application/json" \
     --data '{"config":{"ingress":[{"service":"http://127.0.0.1:80"}]}}'
   ```

4. **DNS.** In the zone: `*` CNAME `<tunnel-id>.cfargotunnel.com`, proxied.
   One level only (`web-shop-staging.example-apps.dev`): Cloudflare's free
   certificate covers `*.example-apps.dev`, not deeper names.
5. **Install** with the token, and the zone as the base domain:

   ```sh
   read -rs CLOUDFLARE_TUNNEL_TOKEN && export CLOUDFLARE_TUNNEL_TOKEN   # paste the token, Enter
   sudo --preserve-env=CLOUDFLARE_TUNNEL_TOKEN DOCK_BINARY=./dock BASE_DOMAIN=example-apps.dev \
     ./deploy/install.sh            # add --node and NODE_JOIN_TOKEN for a node
   ```

   `read` takes the token from the terminal without showing it, so it is
   in neither the shell's history nor the process list, where a variable
   written after `sudo` would be for as long as the install runs.

The script installs `cloudflared` (checked against a pinned SHA-256), runs
it as `dock-cloudflared.service`, and sets `[ingress] mode =
"cloudflare_tunnel"` and `tunnel_hostname` in `config.toml`. Re-runs without
the token keep the tunnel; a new token replaces the old one. Already running
your own `cloudflared` for this server? Disable it first.

Apps see the visitor's address in `CF-Connecting-IP` (and
`X-Forwarded-For`); Caddy only trusts those headers from loopback. Custom
domains need their DNS on the same Cloudflare account: CNAME them to the
tunnel hostname. Domain status is checked with an HTTPS request through
Cloudflare that looks for this server's `Dock-Server` header, since a
tunnelled hostname resolves to Cloudflare, not to the server.

## Tunnels managed by Dock

With a Cloudflare connection, Dock creates (or takes over) a tunnel
server's tunnel and routes domains you add from Cloudflare through it. It is optional:
without one, everything above still applies. Dock only uses tunnels: it
never points DNS at an IP and makes no wildcard record.

1. **Zone.** As above: a zone for app hostnames, on Cloudflare.
2. **Token.** In the Cloudflare dashboard, create an API token (an
   account-owned one survives you leaving the account) with:
   - Account › Cloudflare Tunnel › Edit
   - Zone › DNS › Edit, on the zones domains may come from
   - Zone › Zone › Read, on the same zones

   Dock only edits records it made (comment `dock:<install id>`) and
   never overwrites one it didn't.
3. **Connect** it on the control plane (or Console › DNS):

   ```sh
   printf %s "$CLOUDFLARE_API_TOKEN" | dock cloudflare add home --token-stdin --platform --shared
   ```

   Dock checks the token and lists the zones domains can come from
   (`dock cloudflare zones`).
4. **A new server:** `dock server add homelab --non-production --tunnel`,
   then run the command it prints on the server (it has
   `INGRESS=cloudflare_tunnel` and no tunnel token). Once the server
   joins, Dock creates the tunnel `dock-<install id>-homelab`, routes it
   to the server's Caddy and runs `cloudflared` there in its
   `dock-cloudflared` container.
5. **Domains:** `dock domain add shop.example-apps.dev -s web --cloudflare`
   (in the UI, Add domain → from Cloudflare). Dock routes the hostname
   through the server's tunnel and creates its proxied CNAME; both go
   when the domain is removed or the service archived. A name that
   already has a record Dock didn't make is refused. Generated domains
   under a base domain in a connected zone, on a tunnel server, get the
   same.

**A direct server can have both.** On a server with a public IP (like a
VPS), adding a domain from Cloudflare has Dock create a tunnel there too:
`cloudflared` runs next to Caddy and reaches it on `127.0.0.1:7075`
(`[caddy] tunnel_port`). Domains you type keep their A records and
certificates on the public IP; domains from Cloudflare are served only
through the tunnel, never on the IP. Nothing changes for existing
domains, and no port opens.

**Switching a direct server to its tunnel.** A server installed direct
whose ports don't reach it (a homelab behind a router), or that should
go through Cloudflare only, switches without a new install once Dock runs
its tunnel: `dock server update homelab --tunnel` (Console › Servers ›
the server › Tunnel). It then counts as a tunnel server. Its generated
hostnames each get their own proxied CNAME to its tunnel, so several
servers can share one base domain without a wildcard record, and new
domains are told to point at the tunnel. Its base domain must be in a
zone of a platform connection, in the tunnel's account. Domains whose DNS
Dock doesn't manage keep working on its public IP until you point them at
the tunnel. `--no-tunnel` goes back; domains with records stay on the
tunnel.

A server that already runs a tunnel set up by hand (above) needs no step
of its own: the first domain from Cloudflare (or `dock server tunnel
adopt homelab`) has Dock take it over. The tunnel must be in the token's
account and configured in the dashboard (a locally configured one needs
its Migrate step first). Its routes stay; Dock adds a hostname route for
each of its domains when the tunnel's catch-all doesn't go to Caddy.
Dock's container joins the old `cloudflared` as a second connector, so
nothing drops; then run install.sh on the server again to remove the old
service. CNAMEs you made that already point at the tunnel stay yours,
untouched, and so does the wildcard.

If Cloudflare is down, tunnels and domains wait and are retried. If the
token is revoked or expires, the connection shows `invalid` and its work
waits for `dock cloudflare set home --platform --token-stdin`. Dock asks Cloudflare
nothing while idle. Removing a server deletes the tunnel Dock created,
never one it adopted.
