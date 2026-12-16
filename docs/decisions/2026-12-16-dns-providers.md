# DNS providers besides Cloudflare

Status: accepted (decided by the agent, asked for by Saile)

## Context

Dock managed DNS through Cloudflare only ([0036](0036-cloudflare-api.md)):
records for domains routed through a tunnel, DNS-01 records for base
domains' wildcard certificates ([0090](0090-wildcard-certificates.md)),
and redirects at Cloudflare's edge ([0068](0068-redirects-on-cloudflare-zones.md)).
Many people who run Dock keep their zones elsewhere, often at Hetzner,
next to the servers. Their generated hostnames got a certificate each
(listed in certificate-transparency logs), and every custom domain was
an A record typed by hand.

Caddy needs no change for any provider: the wildcard certificate comes
from Dock's own ACME client on the control plane (`internal/acmedns`),
which only needs someone to write TXT records, and the certificate
reaches the stock Caddy with the routes. So providers live entirely in
the control plane, with nothing on nodes.

## Decision

| Topic | Decision |
|---|---|
| Providers | Hetzner (its Cloud API's zones and record sets; the old DNS Console API is gone), Amazon Route 53, DigitalOcean, OVH and Porkbun, behind one interface (`internal/dnsprovider`): list zones, read the records at a name, add values, remove values. Each is a small HTTP client written for Dock, no SDK (Route 53 signs with SigV4 itself), so the binary grows by tens of KB and nothing runs while idle |
| Cloudflare stays its own | Tunnels, proxied records and redirects are Cloudflare's alone, and its connections already have their own table, checks and queue. The two meet where they do the same job: the zones a domain may come from (`GET /dns/zones` lists both), `dock domain add --dns`, and wildcard certificates (either kind's zone can hold a base domain) |
| Connection | `dns_connections` (migration 0160): a name, the provider, its credentials (sealed JSON), status (`ok`, or `invalid` once the provider refused them), the platform's or an org's own, and for the platform's whether it is shared, all as for Cloudflare ([0062](0062-org-alerts-and-operators.md)). `dns_zones` holds the zones it may change: saving lists them, then reads one name in each in parallel and leaves out the zones it can't read (a Porkbun domain without API access, a Route 53 private zone is never listed) |
| Credentials | Hetzner and DigitalOcean: an API token. Route 53: an access key ID and secret (IAM: `route53:ListHostedZones`, `ListResourceRecordSets`, `ChangeResourceRecordSets`). OVH: application key, application secret and consumer key, plus its region (`ovh-eu`, `ovh-ca`, `ovh-us`). Porkbun: API key and secret API key. They come over stdin or the request body, never argv, and are never returned |
| Ownership by value | Dock adds and removes single values, never replaces a record set: its own values go, anything else at the name stays. Providers have no common place for a comment, so Dock keeps the values it added in `dns_records` instead of marking them. A domain is refused when its name has A, AAAA or CNAME values Dock didn't add that aren't the server's own addresses; values that already point at the server are used as they are and never removed |
| Domains from a provider's zone | `dock domain add HOST --dns` (the request's `dns`; `--cloudflare` keeps its meaning) takes HOST from the connected zone that holds it, the longest zone name winning and Cloudflare on a tie. On a Cloudflare zone it is 0036's tunnel route. On another provider's, the server must take traffic on its public addresses: Dock adds an A record per IPv4 and an AAAA per IPv6 the server reports, TTL 300 (Porkbun's minimum is 600). Like a domain from Cloudflare, it needs no TXT proof: the org connected the zone |
| Refused | A tunnel server, or one without public addresses (nothing to point at); `*.zone` from a provider (its certificate would need DNS-01 for a custom domain, not now); a hostname that is already a Cloudflare record or redirect |
| Queue | `dns_records`: hostname, domain, connection, zone, `want`, the values Dock added, status, reason, attempts, retry time, generation, worked by one worker as Cloudflare's rows are. It reads the domain's server's addresses when it works a row, adds what is missing, removes what it added that is no longer an address, and saves what it added. A row becomes due when its domain is added, the environment moves to another server, or the server reports other addresses; `absent` when the domain or its service goes, and deleted once its values are |
| Failures | Unreachable, 5xx or slow: retried with backoff, 5 s doubling to 5 min. Rate limited: that connection's rows wait for the provider's reset (5 min without one). Refused: Dock lists the zones with the same credentials; refused again and the connection turns `invalid` (rows wait for `dock dns set`), otherwise the row fails naming the permission, until `dock dns retry`. A connection alert per connection (key `dns:<id>`), the org's for its own connections and the platform's for the platform's, resolved by the next change that works, as for Cloudflare |
| Wildcard certificates | A base domain in a zone of the platform's DNS connections gets 0090's certificate, the TXT records written through that provider. Cloudflare's zone wins when both hold it. The wait for every authoritative name server is the same as for Cloudflare, bounded by the attempt's 10 minutes: OVH applies a change on a zone refresh, Porkbun and Route 53 take a minute or more, all well inside it |
| Removing a connection | Its records' values are left in the provider (as with Cloudflare); the rows move to another connection that holds their zone, or fail naming it |
| Surfaces | `dock dns [list\|add\|set\|refresh\|remove\|zones\|retry]` with `--platform` and `--shared` as for `dock cloudflare`; `/dns` endpoints; MCP's `add_domain` takes `dns` (connections stay out of MCP, as Cloudflare's are). In the UI the console's and an org's Cloudflare page become one DNS page: one connections table with a Provider column, Add connection starting with the provider, the Redirects tab for Cloudflare zones; the old addresses redirect there. The Add domain dialog's zone choice lists every connected zone with its provider. The domain's DNS status names its provider and lists the records |

## Not now

Redirects outside Cloudflare (they would need Caddy routes), wildcard
domains on other providers, more providers (Gandi, Namecheap, deSEC,
PowerDNS, RFC 2136: one file each behind the same interface), Hetzner
record comments as a marker, OVH's OAuth2 credentials, records for
generated hostnames (the base domain's wildcard record covers them).

## Consequences

- A Hetzner user connects a token once: the base domain gets a wildcard
  certificate, and custom domains are one `dock domain add --dns`.
- Credentials for five more APIs live sealed in the control plane's
  database and backups.
- Values Dock added stay in a zone if `dns_records` is lost; a restored
  control plane keeps them.
