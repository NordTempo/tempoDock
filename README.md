<p align="center">
  <img src="site/public/favicon.svg" alt="Tempo Dock" width="96">
</p>

<h1 align="center">Tempo Dock</h1>

<p align="center">
  <strong>Deploy your apps to servers you own.</strong><br>
  One binary, <code>dock</code>, is the CLI, the web UI and the server.
  Built for you and your teams, and safe to hand to agents.
</p>

<p align="center">
  <a href="https://demo.nordtempo.com">Demo</a> ·
  <a href="#install">Install</a> ·
  <a href="#what-you-get">Features</a> ·
  <a href="https://dock.nordtempo.com/docs">Docs</a> ·
  <a href="https://dock.nordtempo.com">Website</a>
</p>

<p align="center">
  <a href="https://github.com/NordTempo/tempoDock/releases"><img src="https://img.shields.io/github/v/release/NordTempo/tempoDock" alt="Latest release"></a>
  <a href="https://github.com/NordTempo/tempoDock/actions/workflows/ci.yml"><img src="https://img.shields.io/github/actions/workflow/status/NordTempo/tempoDock/ci.yml?branch=main&label=ci" alt="CI status"></a>
  <a href="go.mod"><img src="https://img.shields.io/github/go-mod/go-version/NordTempo/tempoDock" alt="Go version"></a>
  <a href="LICENSE"><img src="https://img.shields.io/github/license/NordTempo/tempoDock" alt="License"></a>
</p>

<p align="center">
  <img src="https://dock.nordtempo.com/readme/overview.jpg" alt="The projects page: what needs you, every service in every environment, recent deploys" width="100%">
</p>

## Install

On Debian 12 or 13, or Ubuntu 22.04 or 24.04. Installs Docker if it's
missing.

```sh
curl -fsSL https://dock.nordtempo.com/install.sh | sudo bash
```

It ends with the console's address, your login, and the line that
installs the CLI on your laptop (macOS, Linux, WSL) and signs it in:

```sh
curl -fsSL https://dock.nordtempo.com/cli.sh | sh -s -- https://dock.example.com
```

Both scripts check the release's signed checksums before they run
anything. Homebrew, more servers and other options: the
[install guide](https://dock.nordtempo.com/docs/install).

## Deploy

```sh
cd ~/code/shop
dock project create shop
# build, health check, then traffic
dock deploy -p shop -e production -s web
# TLS once DNS points at the server
dock domain add shop.example.com -p shop -e production -s web
```

Any repo with a Dockerfile, or one [Railpack](https://railpack.com) can
build. A failed health check never gets traffic: the previous release
keeps serving. [Getting started](https://dock.nordtempo.com/docs/getting-started)

## What you get

| | |
|---|---|
| **Deploys** | From source, an image, a git push or GitHub Actions. Rollback in one step. A preview per pull request that sleeps when idle. |
| **Diagnosis** | A failed deploy says why: a missing variable, the wrong port, a memory limit, a crash loop. |
| **Domains** | Automatic TLS and wildcards. Cloudflare DNS, tunnels and redirects. A password or a Dock login in front. |
| **Data** | Postgres, MySQL, Redis and MongoDB in the browser. Changes are reviewed before they commit. |
| **Backups** | Daily to any S3 bucket, checked by restoring them. Volume snapshots, point-in-time restore for Postgres. |
| **Watching** | Logs, errors tied to the release, OpenTelemetry traces and metrics, cookieless analytics, uptime checks, status pages. |
| **Security** | Every live image scanned, host checks, security headers. SSO, passkeys, two-factor, an audit log. |
| **Agents** | An MCP endpoint, `--json` on every command, scoped tokens. A locked environment waits for a person. |
| **Servers** | Add one with one command. Move environments between servers without downtime. Update Dock from the console. |
| **Apps** | 32 app templates and 7 database templates, each with its volume, secrets and domain. |

## Light on the server

29 MB of memory and 0% CPU when idle. The CLI starts in 11 ms. Platform
state is one SQLite file. Apps keep serving while Dock restarts or
updates. [Budgets](docs/performance.md)

Dock is at 0.x and runs NordTempo's production
([releases](https://github.com/NordTempo/tempoDock/releases)).

## Docs

Using Dock: the [guide](https://dock.nordtempo.com/docs).
Why and how it's built: [vision](docs/vision.md) ·
[architecture](docs/architecture.md) · [safety model](docs/safety-model.md) ·
[performance](docs/performance.md) · [tech stack](docs/tech-stack.md) ·
[decisions](docs/decisions/README.md) · [roadmap](docs/roadmap.md).
Reference: [CLI](docs/cli.md) · [dock.toml](docs/dock-toml.md) ·
[project files](docs/project-file.md) · [UI design](docs/design/README.md).

## Develop

```sh
make dev    # daemon on a fake runtime, no Docker needed, 127.0.0.1:7070
make test
```

Go, Node 24 and pnpm. Everything else, and the checks before a pull
request: [CONTRIBUTING.md](CONTRIBUTING.md).

## License

[AGPL-3.0](LICENSE). Apps you deploy on Dock stay your own programs, not
covered by it. Copyright Elias Skauge Eriksen (ENK), publishing as
NordTempo. Names and logos: [TRADEMARKS.md](TRADEMARKS.md). Contributions:
the [CLA](CLA.md). Security issues: [SECURITY.md](SECURITY.md).
