# A name at a private address is for that network

Status: accepted (decided by the owner, 2026-12-25). Dock gets the
certificate itself since
[the decision after it](2026-12-25-a-certificate-for-a-home-name.md).

## Context

People run Dock at home and point `app.home.example.com` at `192.168.1.20`.
Dock compared that with the server's public IP, asked for a record that
would open the app to everyone, and then waited for a certificate Let's
Encrypt can't issue there. The visit hung or failed on https, and nothing
named what was missing.

## Decision

| Topic | Decision |
|---|---|
| How Dock knows | DNS already tells: the name resolves to private addresses only. No "internal" setting to find or to get wrong |
| Is it this server | The node asks that address over plain HTTP and looks for its own `Dock-Server` header. An https visit that ends at this server counts too, for a proxy on the network that holds the certificate; the server's own addresses get none, as Caddy would ask Let's Encrypt there. Someone who typed another machine's address is told so, with both right ones |
| Split DNS | When the zone's own name servers give any public address, this server's or a proxy's, the name is public, whatever the local resolver says. A name server on a private address can't say what the rest of the world sees |
| Certificate | Only one that is there already counts. Once the zone says the address is private, the check starts no handshake that would ask Let's Encrypt: a failed try counts against the same limit a DNS challenge needs |
| Status | `error` with the reason, so older clients read it too, and `private` beside it. No alert, no uptime check, and `dock domain add` ends at once with exit 0 |
| Proof | Unchanged. The name is routed, and gets a certificate, only once the organization has proved it. A private address proves nothing |

## Consequences

- The node sends a `GET /` on ports 80 and 443 to a private address someone put in
  DNS, once the name is proved. Only whether it is this server is told, and
  link-local, metadata and loopback addresses are never asked.
- A name that had a Let's Encrypt certificate and then lost its public
  address is said to have none while the old one lasts. Dock can't look
  without a handshake that would ask for another.
- The visit goes as an uptime probe, so it wakes no sleeping app and isn't
  counted as traffic.
- An active private domain is checked every five minutes, and only a check
  that finds it open to everyone or without its certificate changes it.
- A domain that was active before the update says it is private after its
  next check (`dock domain check`).
