# Tempo Dock guide

How to install, use and automate Tempo Dock (`dock`). For the design and the
reasons behind it, see the [docs index](../../README.md#docs).

## Start

| Page | For |
|---|---|
| [Install a server](install.md) | Requirements, the one-line install, its options, what it installs, uninstalling |
| [Install and update the CLI](cli.md) | The `dock` client on laptops and CI: install, Homebrew, by hand, `dock self-update` |
| [Getting started](getting-started.md) | From `dock login` to a live app with a domain |
| [Words](words.md) | What project, environment, server, service, release and the rest mean |

## Deploy

| Page | For |
|---|---|
| [Deploying](deploying.md) | Image and source services, private registries, what is uploaded, where settings come from |
| [Builds](builds.md) | How the image is built, build caches |
| [Releases and health checks](releases.md) | Health checks, how a release goes live, cancelling, the pre-deploy command |
| [Roll back, restart, stop](rollback.md) | Back to an earlier release, restart, stop and start a service |
| [Run commands and shells](run.md) | One-off commands and a shell in the running container |
| [Scheduled jobs](jobs.md) | Commands on a schedule |
| [Variables](variables.md) | Shared vs service variables, references, staged changes, secrets |
| [Environments](environments.md) | Staging and production, clone, move to another server, delete |
| [Deploy on git push](git-push.md) | Dock's GitHub App, new services from a repository, webhooks |
| [Deploy from GitHub Actions](github-actions.md) | Deploying from your own CI after tests pass: the Deploy to Tempo Dock action, its token, inputs and exit codes |
| [Preview environments](previews.md) | An environment per pull request, cloned from staging, archived when it closes |
| [Templates](templates.md) | Apps (Umami, n8n, Forgejo, ...) and databases in one step: their services, secrets and a domain |
| [Config as code and Compose](config-as-code.md) | `dock export`, `dock apply FILE`, moving in from Docker Compose |
| [Locked environments](locks.md) | Locks, and the access requests agents send |
| [Archive, rename, move, delete](projects.md) | Archive a service, move services to another project, delete an archived project, rename a service or a project |

## Domains

| Page | For |
|---|---|
| [Custom domains](domains.md) | Adding a hostname, proving control, DNS records, status |
| [Generated and Cloudflare domains](generated-domains.md) | Hostnames Dock makes, domains from Cloudflare, wildcards |
| [Redirects, access and headers](access.md) | Redirects, password or login in front of a service, security headers |
| [TLS certificates](tls.md) | Automatic certificates, wildcard certificates, your own |
| [Uptime checks](uptime.md) | Checks of your domains and of sites outside Dock |

## Data

| Page | For |
|---|---|
| [Databases](databases.md) | Postgres, MySQL, Redis, MongoDB and others as templates, snapshots, permissions |
| [Database backups](backups.md) | Daily backups, where they go, checked backups |
| [Restore a database](restore.md) | Into a new service and switch, point-in-time restore |
| [Browse and query data](data.md) | The Data tab and `dock db`: tables, queries, Redis, MongoDB, connecting from your machine |
| [Change data](data-changes.md) | Staged changes, who may do what, sensitive columns, agents, audit |
| [Database health](database-health.md) | Slow queries, sessions, storage and what to do about them |

## Watch

| Page | For |
|---|---|
| [Logs and errors](watching.md) | Logs, log drains, errors |
| [Alerts](alerts.md) | Alerts, channels, the Inbox, outside heartbeats |
| [Analytics](analytics.md) | Visitors, pages, events, sessions, without a script of your own |
| [Tracing](tracing.md) | Apps' traces and metrics with no setup: OpenTelemetry SDKs send to Dock, `dock traces`, `dock metrics` and a service's Traces page read them |
| [Image vulnerabilities](images.md) | Scans of the images your services run |
| [Status pages](status-pages.md) | A public page of your services' status and 90 days of uptime, from Dock's uptime checks and checks of sites outside Dock |

## Team

| Page | For |
|---|---|
| [Organizations](organizations.md) | Switching, members and roles, tokens, the organization's settings |
| [Two-factor sign-in](two-factor.md) | Authenticator apps, recovery codes, confirming sensitive actions, requiring it, getting back in |
| [Single sign-on](sso.md) | Continue with Google, GitHub or any OpenID Connect provider, set up by operators; who gets an account, invite only, turning passwords off |
| [Email](email.md) | The SMTP server Dock sends through, set up by operators: invites, reset links, security notices, alert email, access requests |

## Automate

| Page | For |
|---|---|
| [Agents](agents.md) | Letting Claude Code, CI and other bots deploy safely |
| [MCP](mcp.md) | Dock's MCP endpoint for Claude Code and other agents |
| [API](api.md) | Auth, OpenAPI spec, event stream, errors, curl examples |
| [All CLI commands](commands.md) | Every `dock` command by area |

## Run the platform

| Page | For |
|---|---|
| [Upgrading Dock](upgrading.md) | `dock update`, how an update runs and rolls back, the nightly channel |
| [Servers and nodes](servers.md) | Placement, draining a server, adding servers as nodes |
| [Network and tunnels](network.md) | Public address, the app firewall, Cloudflare Tunnels, tunnels Dock manages |
| [config.toml](config-toml.md) | Every server setting in `/etc/dock/config.toml` |
| [Registry](registry.md) | Dock's image registry, images in object storage, slow buckets |
| [Statistics, checks and features](server-checks.md) | Server statistics, host security checks, turning optional features off |
| [Back up the platform](platform-backups.md) | The control plane's own backups and where they go |
| [Recover a lost server](recover.md) | Bring the control plane back from its bucket when the server is gone |
| [Move the control plane](move-control-plane.md) | To a new server, with or without the old one as a node |
