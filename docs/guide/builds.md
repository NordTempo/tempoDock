# Builds

| Situation | Build |
|---|---|
| `build.dockerfile` in `dock.toml`, or the service's `dockerfile_path` | That Dockerfile |
| `Dockerfile` at the root | That Dockerfile |
| Neither | Railpack zero-config build. `build.command` / `build_command` overrides the build command |

- **Variables at build time.** Dockerfile builds get every variable as a
  build arg (declare `ARG NAME` to use it). Railpack builds get them as
  secrets, so they don't end up in image layers.
- **Builders are set in Dock**:
  the console's Builders page (Servers, Builders) or `dock builder`. Add
  a builder by picking a server; each has its caps, parallel builds,
  build timeout, the kinds it builds (production, non-production,
  previews), an optional limit to some orgs or projects, and what it
  scans. A build goes to the app's own server when it builds that kind
  for that project, else another builder, the control plane last.
  Without the registry, builds run where the app runs.
- **One build at a time per builder, unless you raise it.** A second
  build waits ("Waiting for another build on this server to finish").
  Parallel builds (`dock builder update NAME --parallel N`, 1 to 16)
  share the builder's memory cap, so each gets about memory / N: keep
  that above about 1 GB. With more than one, each build pushes through
  Docker, a few seconds slower than BuildKit's own push.
- **Capped.** BuildKit runs in its own container (`dock-buildkit`) with
  the builder's memory (2 GB by default, or a quarter of the server's
  memory, 2 to 8 GB, for one added from the console) and CPUs (default:
  half the server's cores, at least two), and a quarter of the normal CPU
  weight, so apps win any contention. A build that needs more memory fails
  with `build_failed` and says so; running apps are unaffected. Raise the
  cap (`dock builder update NAME --memory MB`) or build in CI and deploy
  the image. New caps take effect when nothing builds there.
- **First Railpack build** downloads the version resolver Railpack plans
  with (mise, 55 MB, 150 MB unpacked) from its GitHub release to
  `/tmp/railpack`. Dock downloads it itself and uses it only when it
  matches the SHA-256 this Dock version was built with; a download that
  doesn't match fails the build and is not kept.

## Build caches

Each builder keeps one BuildKit cache, so a second build only redoes what
changed:

- **Layers** are shared by every build on the server. A step whose inputs
  didn't change (the same base image, files and command) is `CACHED`: with
  `COPY package.json pnpm-lock.yaml ./` before the install, a change that
  leaves the lockfile alone skips the install.
- **Cache mounts** (`RUN --mount=type=cache`) are kept per environment, so
  one environment can't read or change another's. Railpack builds use them
  for the package manager's store and framework caches (`.next/cache`) on
  their own. A preview environment starts with empty ones: a pull request's
  code is untrusted, and must not write into the caches its base
  environment's builds read.
- `[retention] build_cache_keep_mb` (default 2048) is what a disk prune
  leaves of the cache.

A Dockerfile build keeps only what its cache mounts name. Without one on
the step that runs `next build`, every Next.js build compiles the whole app
again, and the build log says so. Mount `.next/cache` (under the
`WORKDIR`) and the package manager's store:

```dockerfile
RUN --mount=type=cache,target=/root/.local/share/pnpm/store pnpm i --frozen-lockfile
COPY . .
RUN --mount=type=cache,target=/app/.next/cache pnpm run build
```

The same goes for other tools: `/root/.npm` for npm, `/usr/local/share/.cache/yarn`
for Yarn 1, `/root/.cache/pip` for pip, `/root/.cache/go-build` for Go. A
cache mount isn't part of the image, so don't put what the app reads at
runtime there.

Build output is kept per release: `dock logs --build` (the newest build),
`dock logs --build --release 41`. Service output: `dock logs`, with
`--follow`, `--since 10m`, `--tail 500` and `--release N`.

A release's output outlives its container. When a release is replaced,
fails or is archived, Dock copies what its container wrote to the server
it ran on before removing it, so `dock logs --release 41` still shows
last night's crash in the release before this one (`--follow` ends after
it). Monitor, **Logs** has the same in its release list: the live release
first, then earlier ones with kept output. Each service keeps the newest
64 MB (compressed) for 30 days, and a server 2 GB in all; `[logs]` in
[config.toml](config-toml.md) changes that. On a disk with less
than 1 GB or 5% free nothing new is kept, so history never fills it: the
container is still removed, the release's events say its logs weren't
kept, and the deploy goes on. Kept output damaged by a crash or a full
disk reads up to the damage. `--grep` and secret masking apply to kept
output as to live output: grep matches the masked text. A server running a
dock older than the control plane keeps only a failed release's last 200
lines, on the control plane. Output a running container wrote before
Docker rotated it (30 MB per container) is gone.
