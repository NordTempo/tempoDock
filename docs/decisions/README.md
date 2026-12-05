# Decisions

Architecture decision records: context, decision, consequences. They are
records for agents and contributors, not docs for people using Dock: the
docs and the code describe what Dock does today, and never cite a record.
Records are history and are not rewritten, so two of them can disagree;
on the same topic, the later record wins. A detail settled later in the same area is a
dated "Amendment" section at the end of the record. A decision made
differently later gets a new record, and the old record's status line points
at it. So a record says what was decided then and why; what Dock does today
is in the [guide](../guide/README.md) and the [architecture](../architecture.md).

Status is **proposed**, **accepted** or **superseded**. A record whose
decision changed in part stays accepted and reads **superseded in part by
NNNN**; its own status line says which part. "Amended by NNNN" in a status
line means a later record added to it without changing what it decided.

| # | Decision | Status |
|---|---|---|
| [0001](0001-go-for-daemon-and-cli.md) | Go for the daemon and CLI | accepted |
| [0002](0002-single-binary-embedded-ui.md) | Single binary with embedded UI | accepted |
| [0003](0003-sqlite-for-platform-state.md) | SQLite for platform state | accepted |
| [0004](0004-caddy-as-separate-proxy.md) | Caddy as a separate proxy process | accepted; amended by [0091](0091-switches-without-reloads.md) (upstreams in files) |
| [0005](0005-openapi-api-with-generated-clients.md) | OpenAPI API with generated clients | accepted |
| [0006](0006-every-way-to-build.md) | Every way to build and deploy | accepted; amended by [0089](0089-faster-builds.md) |
| [0007](0007-config-db-plus-repo-file.md) | Config in the platform DB plus an optional repo file | accepted |
| [0008](0008-keep-doors-open.md) | Keep open source and hosting possible, cheaply | superseded in part by [0027](0027-organizations.md), [0082](0082-open-source-license.md) |
| [0009](0009-dynamic-domains-and-tls.md) | Dynamic domains and automatic TLS | superseded in part by [0042](0042-domain-verification.md); amended by [0087](0087-unguessable-generated-hostnames.md) (random part in generated hostnames), [0090](0090-wildcard-certificates.md) (one wildcard per base domain) and [0112](0112-uploaded-certificates.md) (an org's own certificates) |
| [0010](0010-environments-on-servers.md) | Environments are placed on servers | superseded in part by [0015](0015-server-pools-and-placement.md) |
| [0011](0011-stateful-services-and-databases.md) | Stateful services and databases | superseded in part by [0047](0047-volume-snapshots.md) |
| [0012](0012-name-tempo-dock.md) | Name: Tempo Dock, CLI `dock` | accepted |
| [0013](0013-homelab-ingress-cloudflare-tunnel.md) | Homelab ingress through Cloudflare Tunnel | superseded in part by [0036](0036-cloudflare-api.md) |
| [0014](0014-node-protocol.md) | Node protocol | accepted; amended by [0113](0113-builders-set-from-dock.md) (builder settings from Dock) |
| [0015](0015-server-pools-and-placement.md) | Server pools, placement and the admin dashboard | superseded in part by [0025](0025-platform-console.md), [0053](0053-moving-environments.md) |
| [0016](0016-database-panel.md) | Database panel | superseded in part by [0023](0023-connect-tunnels.md), [0024](0024-tempobase-standalone.md), [0115](0115-data-access-in-grants.md) |
| [0017](0017-mcp-endpoint.md) | MCP endpoint | accepted |
| [0018](0018-git-push-deploy.md) | GitHub push-to-deploy | superseded in part by [0031](0031-github-app.md); amended by [0086](0086-cancel-a-deploy.md) |
| [0019](0019-templates-and-backups.md) | Database templates and backups | superseded in part by [0039](0039-backups-on-storage-connections.md), [0061](0061-one-restore-model.md); amended by [0069](0069-database-insights.md), [0093](0093-point-in-time-restore.md) (base backups and WAL for Postgres) |
| [0020](0020-retention-and-alerts.md) | Retention, disk pruning and alerts | superseded in part by [0062](0062-org-alerts-and-operators.md), [0078](0078-deleting-archived-projects.md), [0079](0079-dock-sends-its-own-email.md) |
| [0021](0021-control-plane-backup-and-move.md) | Control plane backup, restore and move | accepted |
| [0022](0022-clone-and-export.md) | Clone an environment, export a project's config | superseded in part by [0049](0049-apply-and-compose-import.md) |
| [0023](0023-connect-tunnels.md) | `dock connect` tunnels | accepted |
| [0024](0024-tempobase-standalone.md) | tempoBase, a standalone build of the Data panel | superseded by [0114](0114-remove-standalone-tempobase.md) |
| [0025](0025-platform-console.md) | The platform console is Dock's admin panel | superseded in part by [0027](0027-organizations.md), [0038](0038-own-tokens.md), [0062](0062-org-alerts-and-operators.md) |
| [0026](0026-ui-cli-parity.md) | Everything the CLI does, the UI does | accepted |
| [0027](0027-organizations.md) | Organizations and the platform operator | superseded in part by [0062](0062-org-alerts-and-operators.md), [0064](0064-changing-an-org-slug.md), [0065](0065-sign-in-is-the-platforms.md), [0080](0080-permissions-roles-groups-and-agents.md) |
| [0028](0028-updates-from-the-console.md) | Updating Dock from the console | accepted; amended by [0088](0088-signed-releases.md) |
| [0029](0029-public-address.md) | Dock's public address | accepted |
| [0030](0030-access-protection.md) | Access protection for a service's domains | accepted |
| [0031](0031-github-app.md) | Dock's GitHub App | superseded in part by [0062](0062-org-alerts-and-operators.md), [0066](0066-github-apps-for-many-orgs.md), [0105](0105-github-apps-per-org.md) |
| [0032](0032-server-memory-breakdown.md) | Where a server's memory goes | accepted |
| [0033](0033-traffic-statistics.md) | Traffic statistics for a service's domains | superseded in part by [0040](0040-traffic-counts-requests.md) |
| [0034](0034-registry-object-storage.md) | The registry's images in S3-compatible object storage | accepted |
| [0035](0035-server-disk-breakdown.md) | Where a server's disk goes | accepted |
| [0036](0036-cloudflare-api.md) | Cloudflare tunnels, and domains through them, from Dock | superseded in part by [0062](0062-org-alerts-and-operators.md), [0068](0068-redirects-on-cloudflare-zones.md); amended by [0090](0090-wildcard-certificates.md) |
| [0037](0037-analytics.md) | Dock Analytics | superseded in part by [0059](0059-analytics-area-and-slimmer-service-page.md); amended by [0085](0085-analytics-consent.md) and [0087](0087-unguessable-generated-hostnames.md) (dashboard addresses) |
| [0038](0038-own-tokens.md) | Tokens in organization settings, your own on your account | superseded in part by [0080](0080-permissions-roles-groups-and-agents.md) |
| [0039](0039-backups-on-storage-connections.md) | Backups on storage connections, and moving them | accepted |
| [0040](0040-traffic-counts-requests.md) | Traffic counts requests; visitors are Analytics' | accepted |
| [0041](0041-sealed-values-bound-to-their-place.md) | Sealed values are bound to where they are stored | accepted |
| [0042](0042-domain-verification.md) | Custom domains are verified with a TXT record | accepted |
| [0043](0043-ongoing-health-checks.md) | Ongoing health checks | accepted |
| [0044](0044-environment-lock.md) | Locked environments, and agents asking for access | superseded in part by [0080](0080-permissions-roles-groups-and-agents.md) |
| [0045](0045-pre-deploy-command.md) | Pre-deploy command | accepted |
| [0046](0046-log-history-and-drains.md) | Log history past the container, and log drains | superseded in part by [0062](0062-org-alerts-and-operators.md) |
| [0047](0047-volume-snapshots.md) | Volume snapshots | superseded in part by [0061](0061-one-restore-model.md), [0063](0063-moves-without-downtime-and-server-drains.md) |
| [0048](0048-one-off-commands.md) | One-off commands (`dock run`) | accepted |
| [0049](0049-apply-and-compose-import.md) | Config as code with `dock apply FILE`, and importing Compose files | accepted |
| [0050](0050-stop-start-service.md) | Stopping and starting a service | accepted |
| [0051](0051-registry-credentials.md) | Pull credentials for private registries | accepted |
| [0052](0052-anonymous-volumes-of-served-containers.md) | Keeping the anonymous volumes of containers that served | accepted |
| [0053](0053-moving-environments.md) | Moving an environment to another server | superseded in part by [0063](0063-moves-without-downtime-and-server-drains.md) |
| [0054](0054-scheduled-jobs.md) | Scheduled jobs (cron) | accepted |
| [0055](0055-uptime-checks.md) | Uptime checks from another server | accepted; amended by [0070](0070-sleeping-environments.md) (paused while asleep) and [0073](0073-public-status-pages.md) (day rows for 90 days) |
| [0056](0056-preview-environments.md) | Preview environments per pull request | superseded in part by [0077](0077-previews-belong-to-services.md); amended by [0070](0070-sleeping-environments.md) (previews sleep); amended by [0092](0092-preview-database-copies.md) (database copies) |
| [0057](0057-two-factor-sign-in.md) | Two-factor sign-in, step-ups and break-glass | accepted; amended by [0065](0065-sign-in-is-the-platforms.md) |
| [0058](0058-sso-oidc.md) | Single sign-on with OpenID Connect | superseded in part by [0065](0065-sign-in-is-the-platforms.md) |
| [0059](0059-analytics-area-and-slimmer-service-page.md) | An Analytics area, a slimmer service page, project settings and uptime checks that set themselves up | superseded in part by [0076](0076-service-page-in-nine-tabs.md) |
| [0060](0060-invite-links-signed-out.md) | Invite links work signed out, with a sign-up step | accepted; amended by [0065](0065-sign-in-is-the-platforms.md), [0079](0079-dock-sends-its-own-email.md) |
| [0061](0061-one-restore-model.md) | One restore model: restore points, a restored service, and switching to it | accepted; amended by [0093](0093-point-in-time-restore.md) (restore to a time) |
| [0062](0062-org-alerts-and-operators.md) | Alerts belong to the org, operators run the platform | superseded in part by [0065](0065-sign-in-is-the-platforms.md), [0066](0066-github-apps-for-many-orgs.md), [0080](0080-permissions-roles-groups-and-agents.md), [0115](0115-data-access-in-grants.md) |
| [0063](0063-moves-without-downtime-and-server-drains.md) | Moves without downtime, and draining a server | accepted; amended by [0091](0091-switches-without-reloads.md) (the hold's fresh port) |
| [0064](0064-changing-an-org-slug.md) | Changing an organization's slug | accepted |
| [0065](0065-sign-in-is-the-platforms.md) | Sign-in is the platform's | accepted; amended by [0081](0081-named-identity-providers.md) (named providers) |
| [0066](0066-github-apps-for-many-orgs.md) | GitHub Apps for many orgs | accepted; amended by [0105](0105-github-apps-per-org.md) (an org's own App) |
| [0067](0067-landing-site-and-console-address.md) | The landing site, and the console's address | accepted |
| [0068](0068-redirects-on-cloudflare-zones.md) | Redirects on Cloudflare zones | accepted |
| [0069](0069-database-insights.md) | Database insights | accepted |
| [0070](0070-sleeping-environments.md) | Sleeping environments (scale to zero) | accepted |
| [0071](0071-deploy-diagnosis.md) | Deploy diagnosis | accepted |
| [0072](0072-mysql-and-redis-in-the-data-panel.md) | MySQL/MariaDB and Redis/Valkey in the Data panel | accepted |
| [0073](0073-public-status-pages.md) | Public status pages | accepted; phases 1 to 5; amended by [0087](0087-unguessable-generated-hostnames.md) (names per organization, random part in addresses) |
| [0074](0074-image-vulnerability-scanning.md) | Image vulnerability scanning | accepted |
| [0075](0075-tracing-over-otlp.md) | Tracing over OTLP | accepted; phases 1 to 6 built |
| [0076](0076-service-page-in-nine-tabs.md) | The service page in nine tabs, one save model, a failure said once | accepted; Requests built; amended by [0099](0099-one-obvious-place-for-each-feature.md) (settings as one page, tab order) |
| [0077](0077-previews-belong-to-services.md) | Previews belong to services | accepted; amended by [0092](0092-preview-database-copies.md) (database copies) |
| [0078](0078-deleting-archived-projects.md) | Renaming and deleting archived projects | accepted |
| [0079](0079-dock-sends-its-own-email.md) | Dock sends its own email: the platform's SMTP server, an outbox, invites first | accepted; built, except the rows marked Later |
| [0080](0080-permissions-roles-groups-and-agents.md) | Permissions, roles, groups and agents: area roles, groups as job functions, personal agents, protected environments, the platform apart | accepted; all seven phases built; superseded in part by [0115](0115-data-access-in-grants.md) |
| [0081](0081-named-identity-providers.md) | Named identity providers: Microsoft, GitLab, Okta, Auth0, Keycloak and Authentik by a tenant, domain or realm | accepted |
| [0082](0082-open-source-license.md) | Open source under the AGPL, with a trademark policy and a CLA; CI safe for a public repo | accepted; public since 2026-11-16 at 0.x |
| [0083](0083-app-templates.md) | App templates: a catalog of apps as project file fragments with inputs, embedded and pinned | accepted; first catalog built |
| [0084](0084-registry-storage-gateway.md) | The registry's storage gateway: pushes land on local disk first and upload to the bucket in the background; bucket health from real traffic, stuck blobs repaired by the next push | accepted; amended by [0089](0089-faster-builds.md) |
| [0085](0085-analytics-consent.md) | Analytics consent: replay waits for `dock.consent(true)` by default, a privacy status per site, policy text to copy | accepted |
| [0086](0086-cancel-a-deploy.md) | Cancel a deploy: any step before the cutover, the serving release keeps serving, `canceled` is no failure | accepted |
| [0087](0087-unguessable-generated-hostnames.md) | Generated hostnames nobody can guess: a random part in new ones, status page names per organization, plain HTTP alike for every host; what CT logs still show | accepted |
| [0088](0088-signed-releases.md) | Signed releases: Ed25519 over `SHA256SUMS`, keys built into dock, checked on every download path from v0.56.0; build-provenance attestations | accepted |
| [0089](0089-faster-builds.md) | Faster builds: half the server's cores (at least two) by default, zstd layers, Railpack images pinned, a hint for Dockerfiles without `.next/cache`, previews keep cold cache mounts; amended: BuildKit pushes through a relay, builders fetch Railpack's images ahead | accepted; amended by [0113](0113-builders-set-from-dock.md) (builder settings from Dock) |
| [0090](0090-wildcard-certificates.md) | Wildcard certificates for generated hostnames: `*.<base>` over ACME DNS-01 through Cloudflare, sent to servers with their routes, no CT log entries or TLS oracle | accepted; amended by [0112](0112-uploaded-certificates.md) (uploads share its worker) |
| [0091](0091-switches-without-reloads.md) | Traffic switches without Caddy reloads: each service's upstream in a file Caddy reads per request, and a move's hold on a fresh port | accepted |
| [0092](0092-preview-database-copies.md) | Previews start with a copy of the base's database: empty, newest snapshot, copy, or masked (sensitive columns replaced while the base is read); forks get none unless allowed; refresh from base | accepted |
| [0093](0093-point-in-time-restore.md) | Point-in-time restore for Postgres: WAL archived by a sidecar that holds the keys, daily base backups in restic, restores to a time into a new service or in place | accepted |
| [0094](0094-deploying-from-github-actions.md) | Deploying from GitHub Actions: an official composite action with the server's CLI, signature checked, `--json-file` for logs with results; GitHub OIDC trust for org agents designed | accepted; OIDC not built |
| [0095](0095-restore-volume-backups.md) | Volume backups restore from Dock, in place after a safety snapshot; manual backups keep their own last 5; Postgres roles in backups; restore targets unusable until loaded | accepted; in-place restore and manual retention built, the rest in progress |
| [0096](0096-checked-backups.md) | Checked backups: a weekly `restic check` reading 1 GB of each repository and a restore drill of every template database into a throwaway service, on the backup scheduler's pass; the result on the Backups tab, an alert on failure | accepted |
| [0097](0097-outside-heartbeat-and-calmer-alerts.md) | An outside heartbeat (Dock requests a URL while it runs, so a dead server is noticed) and calmer alerts: settling, counts, repeats, grouping per channel | accepted; email channels not grouped |
| [0098](0098-recovering-a-lost-server.md) | Recovering a lost server: `install.sh --restore-from-bucket` fetches the control plane from the bucket, recovery mode holds backups back, `dock admin recover` plans and restores volumes before services start | accepted |
| [0099](0099-one-obvious-place-for-each-feature.md) | One obvious place for each feature: the same page shape at every level, one Settings layout with sections, one home per setting, `···` in one order, search finds settings | accepted |
| [0100](0100-public-demo.md) | The public demo: `dock serve` on the fake runtime behind `[demo] user`, every visitor signed in to one shared operator account, account and outbound changes refused, seeded by `dock-demo` and reset every hour | accepted |
| [0101](0101-features-on-and-off.md) | Features on and off: one console page for scanning, analytics and tracing with what each takes; off keeps or removes their data, analytics can be turned off | accepted |
| [0102](0102-nodes-over-any-network.md) | Nodes over any network: the node port on every interface, tokens and hellos carry the Tailscale then public address, nodes fall through in order and keep the list current, the console shows the path, a reachability check before install | accepted |
| [0103](0103-deleting-environments.md) | Deleting an environment: one step from its Settings tab or `dock environment delete`, the gates of a project delete, its services archived then everything of it removed; not the only environment, a preview or one with open previews | accepted |
| [0104](0104-analytics-belong-to-the-service.md) | Analytics belong to the service: one site per service, every non-redirect domain counted, domain changes never touch a site, history moves later with `dock analytics move` | accepted |
| [0105](0105-github-apps-per-org.md) | GitHub Apps of the platform or an org: any number per owner, an org's own private App whose installations on its owner account are the org's, the org's own Apps asked first | accepted |
| [0106](0106-dock-adds-the-analytics-script.md) | Dock adds the analytics script: Dock's own Caddy build with a `dock_inject` handler puts the tag in analytics sites' pages, streamed, CSP-aware; shipped and updated with each release | accepted |
| [0107](0107-security-headers.md) | Security headers: Dock's Caddy adds HSTS, nosniff, a referrer policy and SAMEORIGIN framing to responses that lack them; a staged service setting each release keeps, on for new services, off for existing ones; no CSP | accepted |
| [0108](0108-following-a-compose-file.md) | An environment follows a Compose file in its GitHub repository through the GitHub App: each push that changes it is staged for review; removals only when an admin turns them on; opt-in auto-apply for syncs that remove nothing | accepted |
| [0109](0109-host-security-checks.md) | Host security checks: each server reads its own host about daily and on Check now (SSH passwords and root, ports open that Dock didn't open, Docker's API on TCP, the Docker socket in containers, security updates, reboots, automatic updates, firewalls), read-only as the dock user; results in the console only, one calm platform alert per server, dismiss with a reason | accepted |
| [0110](0110-mongodb.md) | MongoDB as a first-class database: the `mongodb` template (`mongo:8.0`, `MONGODB_URI`), mongodump backups, restores into a new service without `admin`, drills, unmasked preview copies, compose import; no point-in-time restore; the Data panel next | accepted |
| [0111](0111-shells-in-running-containers.md) | Shells in running containers: `dock exec` in the active release's container, the new `shell` permission above deploy, audited, refused by the lock without a request, ended with its caller's access, what it started stopped after where Dock can (best effort); node protocol 39 | accepted |
| [0112](0112-uploaded-certificates.md) | Uploaded certificates: an org's own chain and key serve its verified domains the names cover (the one that expires last wins), sealed, alerts 30 and 7 days before expiry on the wildcard worker's timer, then back to Let's Encrypt | accepted |
| [0113](0113-builders-set-from-dock.md) | Builders set from Dock: a console Builders page, add a builder on a server, caps, timeout, parallel builds, kinds with previews and a limit to orgs or projects in the database (sent over configure-builder, applied when idle, copied once from `[buildkit]`), scans on the builder | accepted |
| [0114](0114-remove-standalone-tempobase.md) | Remove standalone tempoBase: nobody ran it; its binary, UI, image and release assets go, the Data panel in Dock is unchanged | accepted |
| [0115](0115-data-access-in-grants.md) | Data access is a grant: the Data panel role decides, a Sensitive columns role, Developers read outside production; the data access policy, token overrides and the platform's default and ceiling go, each org's policy converted into grants once | accepted |
| [0116](0116-recognising-bots.md) | Recognising bots: a shared catalogue of named bots plus isbot's patterns, the page's automation signs and missing headers scored at the ingest, hosting and scanner networks at the store; left-out page loads counted per day, each bot's requests counted at the proxy, a Bots view; an `ai` channel | accepted |
| [0117](0117-analytics-map.md) | The analytics map: d3-geo over Natural Earth, a globe or a flat map, countries shaded or cities as dots, each country's regions fetched when zoomed in; the store keeps each city's coordinates once and rolls visitors up by city | accepted |
| [0118](0118-analytics-servers-layer.md) | The map's Servers layer: the first page view carries the wait for the page's first byte, the store stamps events with the server whose spool they came through, a line from each city to its server coloured by the median wait, servers placed by their public address and named for operators only | accepted |
| [0119](0119-release-verdicts.md) | Release verdicts: the time after each of the latest releases against as long before it, compared in one store request, changes counted past chance (two-proportion z at 99%, LCP by a fifth and 200 ms), Roll back next to a worse one, outage bands from uptime downs | accepted |
| [0120](0120-sessions-and-journeys.md) | Sessions and journeys: a site's sessions from raw events with flags, one session's events with the server and release behind each page, and the paths of sessions' first pages | accepted |
| [0121](0121-pages-and-events.md) | Pages and events: each page's time on page, bounces, exits and LCP from raw page views, custom events with their change, and one event's properties by value | accepted |
| [0122](0122-remember-visitors.md) | Remember visitors: a second, yearly visitor hash a site can turn on, the people it saw with their days, and retention cohorts by day or week | accepted |
| [0123](0123-crawler-rules.md) | Crawler rules: allow, slow or block bots by kind or company at Dock's proxy, with refused and slowed requests counted | accepted |

## Template

```md
# NNNN: Title

Status: proposed | accepted | superseded by [NNNN](NNNN-slug.md)

Later changes go on the same line: `accepted; superseded in part by
[NNNN](NNNN-slug.md) (which part)`.

## Context
What forces are at play.

## Decision
What we do.

## Consequences
What gets easier, what gets harder.
```
