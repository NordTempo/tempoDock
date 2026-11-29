# Tech stack

The technologies Dock is built on.

| Area | Choice |
|---|---|
| Daemon + CLI language | **Go**, one static binary for both |
| Packaging | **Single binary** with the web UI embedded (`go:embed`) |
| Platform state | **SQLite** (WAL), `modernc.org/sqlite`, **sqlc**, embedded SQL migrations |
| Reverse proxy | **Caddy**, Dock's own build (`cmd/dock-caddy`), as a separate process configured only by the daemon |
| Domains + TLS | Rendered from the DB, on-demand TLS gated by the daemon |
| API | **Huma** (OpenAPI 3.1 from Go types), SSE for live data |
| Builds | Source, git push, CI image or promotion; capped **BuildKit** on builders set from Dock |
| Servers | One control plane, nodes dial out; each environment lives on one server |
| Databases | Services from templates; stateful services recreate, one replica, tool-native backups |
| Service config | Platform DB, plus optional `dock.toml` in the repo; whole projects as TOML project files |
| Tenancy | Organizations with members and roles, platform operators, internal node boundary |
| Agents | MCP endpoint over core (official Go SDK) |
| Data panel | Postgres (pgx), MySQL/MariaDB, Redis/Valkey and MongoDB, inside Dock |
| Web analytics | DuckDB in its own binary and container (`dock-analytics`, CGO), never linked into `dock` |
| Image registry | CNCF Distribution (`registry:3`) next to the control plane, on disk or S3-compatible storage |
| Backups | restic in job containers, to the server or a storage connection |
| Sign-in | Passwords, passkeys and TOTP (go-webauthn), OIDC providers (go-oidc) |

## Supporting choices

| Area | Choice |
|---|---|
| CLI | Cobra |
| Docker | The official Go SDK (`github.com/moby/moby/client`) |
| Builds without a Dockerfile | Railpack |
| Node link | TLS 1.3 with pinned keys and reverse HTTP/2, standard library only |
| UI | React, Vite, Tailwind, TanStack Router and Query; CodeMirror, Glide Data Grid and rrweb, route-split. API client generated from the spec (`openapi-typescript`, `openapi-fetch`) |
| Secrets at rest | AES-GCM, key file on disk (`0600`), outside the database |
| Reaching the API | Tailscale, or a public address through Caddy |
| Tunnels | cloudflared, run by Dock or by systemd |
| Landing page | Astro, static, deployed on Dock (`site/`) |
| Tooling | `gofmt`, `goimports`, `go vet`, `golangci-lint`; pnpm, strict TypeScript, Biome; GitHub Actions |

## Rejected

- **TypeScript or Bun on the server:** more RAM, and a runtime or a large
  binary to ship.
- **Rust:** a smaller footprint, but slower iteration.
- **An orchestrator (Kubernetes, k3s, Swarm, Nomad):** a layer one server
  doesn't need, with real overhead.
- **Postgres for platform state:** another service to run and back up,
  for data that fits in SQLite.
- **A hosted backend:** conflicts with owning the data and running fully
  self-hosted.
