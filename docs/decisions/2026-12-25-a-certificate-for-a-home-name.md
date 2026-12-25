# A home name gets its own certificate through DNS

Status: accepted (decided by the owner, 2026-12-25)

## Context

A domain at a private address
([names on your own network](2026-12-25-names-on-your-own-network.md)) needs
a certificate no authority can check by visiting it. Dock could only point
at two ways around: the server's base domain, which only a platform operator
sets and which holds one parent, or an upload that doesn't renew. Yet Dock
often holds the DNS zone already, and proves base domains through it (ADR
0090).

## Decision

| Topic | Decision |
|---|---|
| Which domains | Verified ones at a private address, on a direct server with TLS, that no uploaded certificate, base domain wildcard or proxy on the network already serves |
| Proof | The organization proved the name first, as for any route. A zone that holds the name proves nothing about who asks |
| Which zone | The longest name among the organization's and the platform's; its own on a tie. The platform's counts without being shared: only `_acme-challenge.<name>` is written, for a name the organization proved. Never another organization's |
| What is asked for | Exactly that name. A wildcard would cover names the organization hasn't proved |
| Where it is kept | A row that goes with the domain (`domain_certificates`, key sealed), so whoever claims the name later starts over. It is saved only if the domain is still there when it arrives |
| The worker | The certificate worker, one domain at a time. Organizations take turns, and within one those with the fewest failures go first, so a broken zone doesn't hold up the wildcards or the others |
| Failures | The reason is on the domain; about a platform connection it says only that an operator has to fix it. No alert for a first certificate; one to the organization when a renewal fails |

## Consequences

- The name shows up in certificate-transparency logs. The guide says so, and
  that a base domain's wildcard keeps names out.
- A domain that becomes public keeps its certificate until it ends, then
  gets one as any other.
- Dock's own address at a private name isn't an organization's domain and
  still needs the base domain's wildcard.
