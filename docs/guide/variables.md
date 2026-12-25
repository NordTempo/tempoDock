# Variables

Variables become environment variables in a service's container (and build
args at build time, see [deploying](builds.md)).

## Scopes

| Scope | Set with | Received by |
|---|---|---|
| Shared (environment) | `dock env set KEY=value --shared` | Every service in the environment |
| Service | `dock env set KEY=value` (linked service) or `--service web` | That service only; overrides a shared variable with the same name |

`set`, `unset` and `import` take `--shared` or `--service/-s`; `dock env
list` shows the shared variables plus the service's (every service's
without one).

```sh
dock env set LOG_LEVEL=info --shared
dock env set DATABASE_URL=postgres://... --service api
dock env unset LEGACY_FLAG
dock env import .env                 # bulk set from a .env file
dock env list                        # names, scope and staged state; no values
```

Names: letters, digits and `_`, not starting with a digit.

## References

A value can reference another service's variable, or a shared one. They are
resolved when a release is created, so each release is self-contained.

| Syntax | Resolves to |
|---|---|
| `${{api.KEY}}` | Variable `KEY` as service `api` sees it (its own, shared, or injected) |
| `${{shared.KEY}}` | Shared variable `KEY` |
| `${{org.KEY}}` | Organization variable `KEY`, the same in every project |

```sh
dock env set API_URL='http://${{api.DOCK_PRIVATE_DOMAIN}}:${{api.PORT}}' --service web
dock env set DATABASE_URL='${{postgres.DATABASE_URL}}' --service api
```

Quote values with `${{ }}` in single quotes so the shell leaves them alone. A
reference to a missing service or variable, or a cycle, is an error, and
applying fails as a whole. `shared` and `org` can't be used as service names.

### What uses what

A project's page names, beside each service, the services its live
variables point at: a reference (also one behind `${{shared.KEY}}`), or an
address whose host is a service's name or one of its domains
(`redis://cache:6379`, `DB_HOST=db`, `https://api.example.com`). Point at
a service to see which variables. No values are shown. What only shared
variables point at isn't named, since any service may use them or set its
own instead.

No name there doesn't mean two services aren't connected. Dock can't see an
address in the code or in a file, and it doesn't guess about a bare name
in a variable whose own name doesn't say it's a host (`DATABASE=db`).

### Organization variables

Values every project needs, like an error tracker's DSN, live once in the
organization (Settings › Variables, or `dock org env`) and are
used where a variable says `${{org.KEY}}`. They are never added to
services by themselves. Admins set and reveal them; everyone sees which
services use each.

A reference hands the organization's value to the service that holds
it, so adding one (`KEY=${{org.NAME}}`) needs the permission to edit
variables across the whole organization. Someone whose access ends at a
project, an environment or a kind of environment keeps the references
their variables already have, and asks an admin to add another.

```sh
dock org env set SENTRY_DSN=https://...
dock env set 'SENTRY_DSN=${{org.SENTRY_DSN}}' --service web
dock org env redeploy SENTRY_DSN   # roll a new value out to every service using it
```

A changed value reaches a service on its next release; `redeploy` starts
one for each running service that uses it. An organization variable in
use can't be removed.

Services in an environment reach each other by service name on the
environment's private network, so `DOCK_PRIVATE_DOMAIN` is just the name.

## Injected variables

Set by the platform on every release. They win over your variables, and the
`PORT` and `DOCK_` names can't be set by hand.

| Variable | Value |
|---|---|
| `PORT` | The service's port setting (default `8080`). Listen on it |
| `DOCK_PROJECT` | Project name |
| `DOCK_ENVIRONMENT` | Environment name |
| `DOCK_SERVICE` | Service name |
| `DOCK_PRIVATE_DOMAIN` | Hostname on the private network (the service name) |
| `DOCK_PUBLIC_DOMAIN` | The service's domain, if it has one: the first of your own that has worked, else the first added. A wildcard only when there is no other, and never one that redirects |

### When the domain changes

`DOCK_PUBLIC_DOMAIN` is set when a release is created, so a running app keeps
the address it started with. When you add, swap or remove a domain and a
variable uses it (`BETTER_AUTH_URL=https://${{app.DOCK_PUBLIC_DOMAIN}}`, also
through a shared variable or from another service), Dock says which services
still run with the old address: on the domain, on each service's Overview, in
`dock status` and after `dock domain add` and `remove`.

`dock redeploy`, or **Redeploy** beside the notice, starts the image that runs
now with the current values, without a build. Staged changes stay staged.
`dock restart` copies the running release, so it keeps the old address.

Dock sees variables, not code: an app that reads `DOCK_PUBLIC_DOMAIN` itself
gets no notice, and needs the redeploy too. With no domain left, a variable
that references it has no value, and the next deploy fails until the service
has one again.

### OpenTelemetry

While tracing is on (`dock tracing on`, operators), every service's
containers also start with the standard OpenTelemetry variables, so an app
instrumented with a stock OpenTelemetry SDK sends its traces to Dock with no
setup. Unlike the ones above, **your own value wins**, and they are per
signal, so Dock's token only ever goes to Dock. A service that sets
`OTEL_EXPORTER_OTLP_ENDPOINT`, `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT`,
`OTEL_TRACES_EXPORTER` or `OTEL_SDK_DISABLED` gets none of them: it keeps
sending where it did, and `dock traces` says so.

| Variable | Value |
|---|---|
| `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` | `http://dock-otlp:80/t/dtr1.../v1/traces`: the server's own Caddy, which passes exports to its trace ingest (on a server behind a Cloudflare Tunnel `:4318`, the default port of `[traces] ingest_listen`: the ingest itself), with the release's own token in the path (it can only send spans, and no SDK sends a path to another backend the way it merges headers) |
| `OTEL_EXPORTER_OTLP_TRACES_PROTOCOL` | `http/protobuf` (Dock takes OTLP over HTTP, protobuf or JSON, not gRPC) |
| `OTEL_TRACES_EXPORTER`, `OTEL_SDK_DISABLED` | `otlp` and `false`, an SDK's defaults: a container's variables come before its image's (a Dockerfile's `ENV`), so an image's value for either doesn't turn tracing off. To send traces elsewhere or turn them off, set the variable on the service |
| `OTEL_SERVICE_NAME` | Service name |
| `OTEL_RESOURCE_ATTRIBUTES` | `service.namespace=<project>,deployment.environment.name=<environment>,service.version=r<release>` |
| `OTEL_EXPORTER_OTLP_METRICS_ENDPOINT`, `OTEL_EXPORTER_OTLP_METRICS_PROTOCOL` | Dock's endpoint, which keeps the app's metrics (a service's runtime, library and own metrics, up to 2,000 series a day); not set when the service sets any `OTEL_EXPORTER_OTLP_*` variable or `OTEL_METRICS_EXPORTER` |
| `OTEL_EXPORTER_OTLP_METRICS_TEMPORALITY_PREFERENCE` | `delta`, with Dock's metrics endpoint: sums and histograms arrive as what changed each minute |
| `OTEL_EXPORTER_OTLP_LOGS_*` | Dock's endpoint, which answers and drops them (an SDK sends them by default, and without a place to send them logs an error a minute; Dock keeps the container's output); not set when the service sets any `OTEL_EXPORTER_OTLP_*` variable or `OTEL_LOGS_EXPORTER` |

They are set when a container starts, so turning tracing on or off reaches a
service with its next deploy or restart.

## Staged changes

Setting and unsetting variables, changing service settings and adding volumes
are **staged**: stored next to the live values, not yet running.

```sh
dock env set FEATURE_X=on            # staged
dock changes                         # diff of everything staged in the environment
dock apply                           # make it all live
dock discard                         # or drop it all
```

| Change | Goes live when |
|---|---|
| Service variable, setting or volume | The next `dock deploy` of that service, or `dock apply` |
| Shared variable | Only `dock apply`, because it affects every service |

`dock env set ... --deploy` (also on `unset` and `import`) stages and
applies in one step.

Single changes can be dropped too; the rest stays staged:

```sh
dock discard FEATURE_X               # the linked service's FEATURE_X
dock discard LOG_LEVEL --shared      # a shared variable
dock discard -s web                  # everything staged for web
```

The UI's per-row undo does the same, for variables, settings and volumes
(API: `POST .../changes/discard` with a selection, see [API](api.md)).

Applying is one transaction, then one `config` release per affected running
service, each health-checked like any deploy. Affected means a service with
changes of its own, or one whose resolved variables change: every service
for a shared variable, and every service referencing a changed variable,
however indirectly (changing `postgres`'s `DATABASE_URL` also redeploys the
`api` that uses `${{postgres.DATABASE_URL}}`). `dock changes` lists them
under "Applying redeploys" (API: `redeploys`; `affected` also has the
services that aren't running). Services that aren't running pick the
change up on their first deploy. A service already deploying is
listed under `skipped` and picks it up on its next release. A `dock deploy`
that takes a service's own staged variables live does the same for the
services referencing them, and its output names them.

**If a release fails, its changes are staged again.** The values in effect
are those of the active release, so a failed release's variable, setting
and volume changes go back to staged (live values back to what is running),
and `dock changes` shows them with the failure (API: `last_failure`). Fix
them and apply again, or discard them. Nothing broken ships with the next
unrelated deploy. This covers a service's own changes and the shared
variables applied with it; a shared variable goes back to staged even if
other services already went live with it. A change made again since the
failed release is left as it is.

Setting a variable back to its live value un-stages it.

## Secrets at rest

- Variable values and every release's resolved config are encrypted with
  AES-256-GCM.
- The key is `/var/lib/dock/secret.key`, outside the DB, so a leaked
  `dock.db` alone reveals nothing. Back up both
  ([install](platform-backups.md)).
- Values are never in API responses unless explicitly revealed. Release
  objects only list variable names (`config.variable_keys`).

## Who can see what

| Scope | Names | Set / unset / apply | Values |
|---|---|---|---|
| `read` | yes | no | no |
| `deploy` | yes | yes | no (write-only) |
| `admin` | yes | yes | yes, with `dock env list --reveal` or `dock changes --reveal` |

A `deploy` token can replace a value but never read one, including in the
staged-changes diff. Values still reach the app, so anything the app prints
to its logs is visible to whoever can read logs.

Rolling back restores the variable values of the release you roll back to.
The service's own variables go back to that release's values, so the next
apply or deploy keeps them; the release's events and the audit log name
them. Shared variables keep their current values, since other services use
them too: the rollback says which ones the old release ran with older
values, and the next deploy uses the current ones. What is staged stays
staged.
