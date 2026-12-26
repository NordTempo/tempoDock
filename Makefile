VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X github.com/NordTempo/tempoDock/internal/version.Version=$(VERSION)

## Every go command builds with -trimpath, so worktrees share the build
## cache: without it Go keeps one copy of each package per directory. The
## same flag in your shell's GOFLAGS makes a plain `go test` share it too.
export GOFLAGS := $(GOFLAGS) -trimpath

.PHONY: build probe build-cli build-analytics test-analytics lint-analytics analytics-binary caddy-binary test-caddy lint-caddy analytics-deps release-local web check hooks test test-race test-property test-integration lint generate dev perf perf-bench perf-artifacts perf-baseline agent-eval

## Heavy targets on a host several people or agents share: with
## DOCK_HEAVY_LOCK set to a lock file path, each recipe line of these
## targets and their prerequisites waits for that lock (scripts/check/
## locked.sh); make check takes it itself, for its Go tests. Unset, nothing
## locks. TMPDIR and GOFLAGS (say -p=2) come from the environment as usual.
HEAVY := test test-race test-property test-integration test-analytics test-caddy perf perf-bench perf-artifacts perf-baseline
ifneq ($(DOCK_HEAVY_LOCK),)
$(HEAVY): SHELL := $(CURDIR)/scripts/check/locked.sh
endif

## build: the single static binary (UI embedded if web/dist is built, and
## dock-probe)
build: probe
	CGO_ENABLED=0 go build -trimpath -ldflags '$(LDFLAGS)' -o bin/dock ./cmd/dock

## probe: dock-probe, the health probe dock embeds and Docker runs inside
## app containers (ADR 0043), and dock-sync, which copies volumes between
## servers in job containers (ADR 0063), for GOOS/GOARCH from the
## environment, gzipped (dock unpacks them on start-up)
probe:
	CGO_ENABLED=0 go build -trimpath -ldflags '-s -w -buildid=' -o internal/node/probe/bin/dock-probe ./cmd/dock-probe
	CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags '-s -w -buildid=' -o internal/node/probe/bin/dock-sync ./cmd/dock-sync
	gzip -9nf internal/node/probe/bin/dock-probe internal/node/probe/bin/dock-sync

## build-cli: the client alone (`-tags dockcli`: no serve/admin/openapi or
## daemon dependencies), for this machine and for macOS and Linux
CLI_PLATFORMS := darwin/arm64 darwin/amd64 linux/amd64 linux/arm64
build-cli:
	CGO_ENABLED=0 go build -tags dockcli -trimpath -ldflags '$(LDFLAGS)' -o bin/dock-cli ./cmd/dock
	@for p in $(CLI_PLATFORMS); do \
		echo "bin/dock-cli-$${p%/*}-$${p#*/}"; \
		CGO_ENABLED=0 GOOS=$${p%/*} GOARCH=$${p#*/} go build -tags dockcli -trimpath -ldflags '$(LDFLAGS)' -o bin/dock-cli-$${p%/*}-$${p#*/} ./cmd/dock || exit 1; \
	done

## build-analytics: dock-analytics, Dock Analytics' store (ADR 0037). Its
## own module, with CGO (DuckDB); needs a C compiler
build-analytics:
	cd cmd/dock-analytics && CGO_ENABLED=1 go build -trimpath -ldflags '-s -w -X main.version=$(VERSION)' -o ../../bin/dock-analytics .

## test-analytics, lint-analytics: the store's module, which `go test ./...`
## and `golangci-lint run ./...` at the root don't enter
test-analytics:
	cd cmd/dock-analytics && go test ./...
lint-analytics:
	cd cmd/dock-analytics && golangci-lint run ./... && go vet ./...

## analytics-binary: bin/dock-analytics-linux-<arch>, the store as Dock
## runs it (built on Debian 12 in Docker, like the release's); point
## [analytics] store_binary at it to run a development build's store
analytics-binary:
	docker build -f deploy/analytics/Dockerfile --target binary --build-arg VERSION=$(VERSION) --output type=local,dest=bin .

## caddy-binary: bin/dock-caddy, Caddy with Dock's handlers (cmd/dock-caddy,
## ADR 0106), built as the release builds it; install it as caddy (on PATH,
## or /usr/local/bin/caddy) to run Dock's own handlers
caddy-binary:
	cd cmd/dock-caddy && CGO_ENABLED=0 go build -trimpath -buildvcs=false -tags nobadger,nomysql,nopgx -ldflags '-s -w' -o ../../bin/dock-caddy .
test-caddy:
	cd cmd/dock-caddy && go test ./...
lint-caddy:
	cd cmd/dock-caddy && golangci-lint run ./... && go vet ./...

## analytics-deps: fail if cmd/dock links DuckDB or CGO code (ADR 0037).
## CI runs it. depguard (make lint) keeps internal/analytics, which dock
## and the analytics store's module both link, to the standard library.
analytics-deps:
	@deps="$$(CGO_ENABLED=0 go list -deps ./cmd/dock)" || exit 1; \
	if printf '%s\n' "$$deps" | grep -qi duckdb; then echo "cmd/dock links DuckDB (ADR 0037)" >&2; exit 1; fi; \
	echo "analytics-deps: ok, dock links no DuckDB"

## release-local: every release artifact into dist/ without publishing
## anything (scripts/release/build.sh): make release-local VERSION=v0.0.0-dev.
## The release workflow runs this on a v* tag and uploads dist/.
release-local: web
	scripts/release/build.sh $(VERSION)

## web: build Dock's UI into web/dist
web:
	cd web && pnpm install --frozen-lockfile && pnpm build

## test: unit tests (no Docker needed)
test:
	go test ./...

## test-race: the race detector on the most concurrent packages (CI's race
## job). SQLite's C, translated to Go, and the libc and allocator under it
## run uninstrumented: they took four fifths of the CPU and hold no code of
## ours. Not all of modernc.org/...: the driver shares generic code with
## our packages, and leaving it out reports races that aren't there
RACE_PKGS := ./internal/core/... ./internal/api/... ./internal/mcp/...
RACE_FLAGS := -race $(foreach p,sqlite/lib libc memory,-gcflags=modernc.org/$(p)=-race=false)
test-race:
	go test $(RACE_FLAGS) -timeout 30m $(RACE_PKGS)

## test-property: core's property tests (internal/core/property_test.go):
## PROPERTY_RUNS random sequences of deploys, moves, drains, restores and
## restarts each, invariants checked after every step; RACE=1 runs them
## under the race detector. CI's property job runs a short one, the
## nightly a long one. A failure prints its seed (DOCK_PROPERTY_SEED).
PROPERTY_RUNS ?= 50
test-property:
	DOCK_PROPERTY_RUNS=$(PROPERTY_RUNS) go test $(if $(RACE),$(RACE_FLAGS)) -count=1 -timeout 60m -run '^TestProperty' ./internal/core

## test-integration: tests against a real Docker Engine (and Caddy,
## BuildKit), only those: make test runs the unit tests. PART=core runs
## internal/core's, PART=rest the others, as CI's two integration jobs do
test-integration: probe
	scripts/integration-tests.sh $(PART)

## check: is my change good? Formats, regenerates, lints and tests what
## the change touches against origin/main, printing ok/FAIL per step
## (scripts/check). FULL=1 checks everything; BASE=<rev> compares with
## another base
check:
	@go run ./scripts/check $(if $(FULL),-full) $(if $(BASE),-base '$(BASE)')

## hooks: an opt-in git pre-push hook that runs make check
hooks:
	@go run ./scripts/check hooks

## lint: make check's static part on everything: golangci-lint, go vet
## (for macOS too), the scripts/ci checks, analytics-deps and Dock's
## Caddy (CI's lint job). Not the analytics store's module, which needs a
## C toolchain: make check lints it with its tests, CI's analytics job too
lint:
	@go run ./scripts/check -full -static-only

## generate: sqlc queries, the UI's API client, the recorder, the ADR index and
## docs/feature-map.md
generate:
	go generate ./...
	cd web && pnpm gen:api && pnpm build:recorder && pnpm gen:featuremap

## dev: run the daemon locally on a fake runtime (no Docker), config in dev/
dev:
	DOCK_FAKE_RUNTIME=1 go run ./cmd/dock serve --config dev/config.toml

## agent-eval: how well AI agents use Dock (scripts/agenteval): real model
## runs through MCP against a fake daemon per case. Not in CI; it uses
## Claude Code's subscription. AGENT_EVAL_FLAGS='-mode cli -cases rollback'
agent-eval:
	go run ./scripts/agenteval $(AGENT_EVAL_FLAGS)

## perf: check performance budgets (docs/performance.md); builds the UIs and binaries first
perf: web build build-analytics
	go run ./scripts/perf $(PERF_FLAGS)

## perf-bench: only the Go benchmarks against the baseline; needs no
## builds. PART=core runs internal/core's, PART=rest the others, as CI's
## two perf-bench jobs do
perf-bench:
	go run ./scripts/perf -checks bench -bench-part '$(PART)' $(PERF_FLAGS)

## perf-artifacts: every check but the benchmarks (CI runs the two as jobs)
perf-artifacts: web build build-analytics
	go run ./scripts/perf -skip bench $(PERF_FLAGS)

## perf-baseline: re-record binary sizes and benchmarks in scripts/perf/baseline.json
perf-baseline: web build build-analytics
	go run ./scripts/perf -update-baseline $(PERF_FLAGS)
