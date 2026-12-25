# Deploying

Every deploy creates a **release**: an image plus the fully resolved config
(variables, port, limits, mounts, health check). A release only gets traffic
after its health check passes. Releases are immutable, so any release that
served traffic can be started again exactly as it was.

## Ways to deploy

| Path | Command | Image built | Status |
|---|---|---|---|
| Source | `dock deploy` | On the server, by BuildKit | Available |
| Image | `dock deploy --image ghcr.io/acme/web:1.4.2` | Elsewhere (CI); the server only pulls | Available |
| Git push | `dock git connect acme/shop --branch main`, then `git push` ([Deploy on git push](git-push.md)) | On the server, by BuildKit, like `dock deploy` | Available |
| GitHub Actions | The Deploy to Tempo Dock action, after your tests ([guide](github-actions.md)) | On the server, or in CI for an image | Available |

### Image services and source services

A service's `image` setting says which kind it is:

- **Image service** (`image` set, e.g. `postgres:17`): every image deploy
  sets `image` to the image it deployed, so `dock deploy --image X` and the
  UI agree. The UI's **Deploy** button redeploys (and pulls again) the
  `image` setting, i.e. the last image deployed. Changing the setting with
  `dock service update --image` and applying deploys the new image.
- **Source service** (`image` empty): built from uploaded source. The UI's
  Deploy button is disabled; deploy with `dock deploy`.

A service switches kind with its deploys: deploying an image to a source
service makes it an image service, and a source deploy clears `image`
again. Rollbacks and restarts don't change the setting, so after rolling
back an image service, Deploy brings the newer image back.

The CLI always names the image (`dock deploy --image <ref>`); the API's
`POST .../releases` with an empty body deploys the `image` setting.

### Private registries

An image from a private registry is pulled with the organization's
credentials for its registry host.
An admin adds them once, in Settings › Registries or with the CLI:

```sh
printf %s "$GHCR_TOKEN" | dock registry login ghcr.io --username acme-bot --password-stdin
dock registry credentials          # hosts and usernames; passwords are never shown
dock registry logout ghcr.io
```

The host is as in the image reference: `ghcr.io`, `registry.example.com:5000`,
or `docker.io` for Docker Hub (also for images named without a host, like
`acme/web`). Images from other hosts are pulled anonymously. Use a
read-only token (for GitHub, a token with `read:packages`). Credentials
take effect on the next pull; a pull the registry refuses says which
command fixes it. Builds don't use them: a Dockerfile's `FROM` image must
be public.

Both paths take the service's own [staged changes](variables.md#staged-changes)
live with them.

## What a source deploy uploads

`dock deploy` packs the current directory (or linked directory) as a gzipped
tar:

- A root `.dockerignore` decides what's included, with Docker's rules.
- Without one, `.gitignore` files (root and nested) apply.
- `.git` is always left out. `Dockerfile`, `.dockerignore` and `dock.toml`
  are always kept.
- Uploads over `max_upload_mb` (default 512) fail with `too_large`, before
  anything is built (HTTP 413, exit code 1). Ignore large files or deploy
  an image.

## Settings: where they come from

For each setting, first match wins:

1. `dock.toml` in the uploaded source ([reference](../dock-toml.md)). Shown
   as locked in the UI and listed in the release's `config.from_repo_file`.
2. The service's settings (`dock service create`, `dock service update`).
   Changes are [staged](variables.md#staged-changes) like variables.
3. Server defaults from `[defaults]` in `config.toml`.

| Setting | Default |
|---|---|
| Port | `8080`, also injected as `PORT` |
| Health check path | none (see [Health checks](releases.md#health-checks)) |
| Health check timeout | 60 s |
| Memory | 512 MB |
| CPUs | 1 |
| Start command | the image's own; a set command runs with `sh -c` after the image's entrypoint, and one in exec form, a JSON array like `["worker", "--queue", "mail"]`, is passed to the entrypoint as arguments without a shell (for images whose entrypoint takes its mode as arguments) |
| Pre-deploy command | none; see [Pre-deploy command](releases.md#pre-deploy-command) |
| Pre-deploy timeout | 10 minutes (at most 1 hour) |

Image deploys have no `dock.toml`; config releases and rollbacks keep the
`dock.toml` settings of the release they're based on.

Memory is a hard limit with no swap: an app that needs more is killed by
the kernel and restarted by Docker. A health check reports this as "ran out
of memory (limit N MB)", and so does `dock status` for a running service.
Raise `memory_mb` if that happens.

## Release sources

The `source` field of a release says what created it.

| Source | Created by |
|---|---|
| `upload` | Source deploy, or a git push (`commit` set) |
| `image` | Image deploy (which also sets the service's `image` setting), or applying a change to that setting |
| `config` | Applying staged changes, `dock redeploy`, or adding a domain to a service whose port wasn't published yet |
| `rollback` | `dock rollback` (`from_release` is the copied release) |
| `restart` | `dock restart`, or `dock service start` |
| `promote` | `dock environment clone --deploy`, a preview, or a restore into a copy: the image of another environment's active release |

Releases that reuse an image (`config`, `rollback`, `restart`, `promote`)
keep the `commit` of the release they copy, so the code a release runs is
always known.
