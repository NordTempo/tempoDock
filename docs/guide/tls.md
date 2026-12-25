# TLS certificates

- Caddy gets a certificate (ACME, Let's Encrypt) on the first HTTPS request
  for a hostname, after asking the daemon whether the hostname belongs to a
  service. Unknown hostnames are refused, so pointing a random domain at the
  server can't trigger issuance.
- On a direct server, every plain-HTTP request redirects to HTTPS, known
  hostname or not, so port 80 doesn't tell which hostnames exist.
  Through a tunnel, unknown hosts get a small 404 page.
- Set `[caddy] acme_email` to get CA notices.
- If the daemon is down, existing certificates keep working; new domains
  wait until it's back.
- `[caddy] disable_tls = true` serves everything over plain HTTP (LAN,
  Tailscale, or behind a Cloudflare Tunnel; see [install](network.md)).

## Wildcard certificates for generated hostnames

A certificate for each generated hostname would publish every one of them
in [certificate-transparency logs](https://crt.sh), where anyone can list
them. So when a direct server's base domain is in a zone of one of the
platform's DNS connections, Cloudflare or another provider (Console ›
DNS), Dock gets one certificate for `*.<base domain>` and `<base domain>`
instead:

- It asks Let's Encrypt over ACME DNS-01: Dock adds two TXT records at
  `_acme-challenge.<base domain>` and deletes them once the CA has checked
  them. The connection needs to edit DNS records in the zone (on
  Cloudflare, Zone › DNS › Edit). Caddy needs no plugin for this: Dock
  hands it the finished certificate.
- Every server with that base domain serves it for every name one label
  under the base, deployed or not: an address that isn't deployed gets the
  same 404 page as any other, so the TLS handshake doesn't tell you
  whether a service exists. Custom domains keep a certificate each, as
  above.
- Dock renews it a third of its lifetime before it expires (30 days for
  Let's Encrypt's 90-day certificates). A failed attempt is tried again
  after 5 minutes, doubling to 6 hours; after three failures, or at once
  when the credentials lack the permission, the platform gets a
  `certificate_failed` alert. `dock cloudflare retry` or `dock dns retry`
  tries again now.
- Without such a zone, or until the first certificate is issued, generated
  hostnames get a certificate each, as before. A certificate that expires
  without a renewal stops being served, and its names go back to that.
- Console › Address and `dock address` show each base domain's
  certificate: active (until when, and when it renews), issuing, failing
  with the reason, or unavailable and why.
- `[caddy] acme_directory` points it at another ACME CA (Let's Encrypt's
  staging, for instance); empty is Let's Encrypt.

Remote servers get the certificate with their routes; one older than
protocol 31 keeps a certificate per hostname until it is upgraded.

## Names on your own network

A certificate authority can't visit a name at a private address
(`192.168.1.20`), so Dock gets such a domain its own certificate over DNS-01
too:

- Once the organization has proved the name, Dock adds a TXT record at
  `_acme-challenge.<hostname>` in the connected zone that holds it, and
  deletes it after. The organization's own zones and the platform's count,
  also a platform zone that isn't shared; never another organization's. The
  longest zone name wins.
- There is nothing to turn on: it starts when the domain is proved, or when
  a zone that holds it is connected.
- It is renewed as a wildcard is. When renewing fails three times, or the
  credentials lack the permission, the organization gets a
  `certificate_failed` alert.
- It goes with the domain: remove the domain and the certificate is deleted.
- A certificate you uploaded, or the base domain's wildcard, comes first:
  Dock gets none for a name one of them covers.
- The name is published in certificate-transparency logs, as every public
  certificate's is. The private address isn't. A wildcard keeps the names
  out: make their parent the server's base domain.

## Your own certificates

For names Let's Encrypt can't cover, upload a certificate: a Cloudflare
origin certificate (SSL mode Full (strict)), one from an internal or
corporate CA for LAN or Tailscale names, or one your company requires.

```sh
dock certificate add --cert origin.pem --key origin.key --domain shop.example.com
dock certificate list          # expiry, status and the domains each serves
dock certificate remove 3
```

- It serves every verified domain of the organization one of its names
  covers, wildcards included (`*.corp.example.com` covers
  `wiki.corp.example.com`, not `a.b.corp.example.com`), on every server,
  at once. Domains added later are covered too.
- Dock checks that the key matches, puts the chain in order (leaf first),
  and refuses a certificate without DNS names or that isn't valid now.
  The key is stored encrypted and never shown again.
- It doesn't renew. Dock alerts the organization's channels 30 days
  before it expires and again, critical, 7 days before. Upload the
  renewal: of several that cover a domain, the one that expires last
  serves it, so it takes over at once.
- Once it has expired Dock stops serving it, and its domains get
  certificates from Let's Encrypt again where it can issue them (public
  names only).
- Settings › Certificates lists them with their expiry and the domains
  each serves, and uploads and removes them. A domain's row on the
  service's Settings says "own certificate until ..." with a link there.
  `dock domain check` accepts it even when the server doesn't trust its
  CA.
- An organization keeps at most 100.
- Managing them needs domains edit on the whole organization (not just a
  project): `certificates.manage`. Servers older than protocol 40 keep Let's Encrypt for
  those domains until they are updated.
