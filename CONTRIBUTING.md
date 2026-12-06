# Contributing

Thanks for helping. Issues and pull requests are welcome. Everyone
taking part follows the [Code of Conduct](CODE_OF_CONDUCT.md).

## Setup

Needs Go (see `go.mod`), Node 24 and pnpm. Docker, Caddy and BuildKit are
only needed for integration tests and real deploys; the analytics store
(`cmd/dock-analytics`, its own module) also needs a C compiler.

```sh
make check             # format, regenerate, lint and test what your change touches
make check FULL=1      # all of it, whatever changed
make hooks             # optional: run make check before every git push
make dev               # daemon on an in-memory fake runtime, API on 127.0.0.1:7070
make web && make build # build the UI, then bin/dock with it embedded
make build-cli         # bin/dock-cli: the client alone (no daemon)
make build-analytics   # bin/dock-analytics, the analytics store (CGO)
make test              # unit tests
make test-integration  # against the local Docker Engine, Caddy and BuildKit
make generate          # sqlc queries, OpenAPI spec and the UI's API client
make perf              # performance budgets (docs/performance.md)
```

`cd web && pnpm dev` serves the UI with hot reload, proxying `/api` to the
daemon. `e2e/fresh-install.sh` runs [`deploy/install.sh`](deploy/install.sh)
and [`install-cli.sh`](scripts/release/install-cli.sh) on bare servers.
`e2e/slot up` brings up throwaway servers for the scenarios in
[e2e](e2e/README.md). `make release-local VERSION=v0.0.0-dev` builds a
release's artifacts into `dist/`; pushing a `v*` tag publishes one.
`scripts/release/cut` cuts a release: a first run picks main's newest
commit that passed CI and the version, and drafts the notes from the
pull requests; a second, with the notes rewritten, tags and pushes,
waits for the release workflow, applies the notes and checks the
release's assets against `scripts/release/assets`. `--dry-run` changes
nothing.

## Rules

- **Security issues:** report them privately, never in an issue
  ([SECURITY.md](SECURITY.md)).
- **Checks:** [AGENTS.md](AGENTS.md) holds the rules for people and
  coding agents alike: performance budgets, conventions, tests. Run
  `make check FULL=1` before you open a pull request.
- **Bigger changes:** open an issue first, so we can agree on the approach
  before you build it. Design decisions are recorded in
  [docs/decisions](docs/decisions).
- **Pull requests:** one logical change, a conventional commit title
  (`fix(core): ...`), and a description of the problem and how you solved
  it.
- **CLA:** on your first pull request a bot asks you to accept the
  [Contributor License Agreement](CLA.md) with a comment. You keep your
  copyright; the agreement lets the maintainer offer Tempo Dock under other terms
  too, such as the hosted version.

By contributing you agree your work is published under the
[AGPL-3.0](LICENSE).
