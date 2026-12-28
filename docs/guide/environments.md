# Environments

## Staging and production

Each environment deploys on its own. A source deploy or git push builds
in that environment, with its variables at build time and at runtime.
Each service connects to a branch on its own, for example web in staging
to `main` and in production to `release`:

```sh
dock git connect acme/shop -p shop -e staging -s web --branch main
dock git connect acme/shop -p shop -e production -s web --branch release
```

To run the exact image you tested, build it once in CI and deploy it by
digest (`ghcr.io/acme/web@sha256:...`) to each environment, with `dock
deploy --image` or the [GitHub Action](github-actions.md): a tag can
move between the two deploys. A prebuilt image keeps the build-time
values it was built with, so build it with settings that don't depend on
the environment and read the rest at runtime.

In the UI, the Projects page shows each project's production services (or
another environment's, if it has no production) and what uses what, as
cards or lines, with ▲ on a project that needs you in any environment. The project's Compare page shows two environments side
by side.

## Clone an environment

```sh
dock environment clone staging staging-2               # nothing deployed
dock environment clone production staging --deploy     # and run the same images
```

Creates a new environment with the source's services, settings, variables
and volumes as they are live there. The new name is one of
[the organization's environments](servers.md#which-servers-an-environment-runs-on).
It is placed like `dock environment create`: the kind comes from `--kind`
or the name, and it goes to one of the environment's servers, to the project's server for that kind, or to the one an operator names
with `--server`.

| What | In the clone |
|---|---|
| Services and settings | Copied, archived services left out |
| Volumes | New and empty, created on each service's first deploy |
| Variables | Live at once. Values that are only references are always copied, except a reference to an organization variable (`${{org.KEY}}`), which is copied only if you may edit variables across the whole organization. Other values are copied if you may read them (admin), but never between production and non-production unless an admin passes `--copy-values` (the output then lists them). Otherwise database templates get new credentials and the rest are listed for you to set |
| [Shared databases](databases.md#a-database-several-projects-can-use) | A new, empty database of its own in each one the source uses |
| Domains, git connections, releases, backups, staged changes | Not copied; the output counts them |

Nothing runs until you deploy. `--deploy` deploys the images serving in
the source, one service at a time, and follows them. An image in the
registry is pinned by its digest; on the same server any image is reused
by image ID; otherwise the image is deployed by its reference, which
pulls its tag again if the server doesn't have it, so deploy the source
by digest to be sure the clone runs the same image. It needs read on the source and deploy on the project.

## Move an environment to another server

```sh
dock env move staging --to homelab     # asks first, then follows each step
dock env move staging --status         # the running or latest move
```

Operators move an environment when a server joins or is retired,
without downtime; the UI has the same in the environment's settings. Everything is checked
first: the organization runs the environment on that server
([its list](servers.md#which-servers-an-environment-runs-on)), both servers are online
and run Dock 0.34.0 or later (`dock update apply` updates them), and the
target has the memory, disk, images and Cloudflare tunnels. A fifth of its
memory has to stay free, counted [as when placing](servers.md);
`--over-memory` moves the environment anyway. Then:

| Step | What happens |
|---|---|
| prepare | Images, network and volumes are made on the target |
| sync | Volumes and snapshots copy while the services keep running, in passes that each send only what changed |
| stop | Caddy holds the environment's requests and its containers stop cleanly on the source |
| copy | A last exact pass, then a check pass that compares every file's size, time, mode and owner and must find no difference; the services copy side by side |
| start | Every service starts on the target and passes its health check: the ones with volumes first, each group side by side |
| switch | The environment, routes and domains point at the target, in one go; the hold ends |
| cleanup | The source's containers go |

Requests wait during the hold instead of failing. `--max-hold` (default
30 s, 5 to 600) bounds it: a move whose final copy would not fit fails
during sync, before anything stopped, and a final copy that takes longer
than that after all ends there. A pass reads a changed file whole on both
servers but sends only its changed 8 KB blocks, compressed, so the hold
grows with what was written since the last pass, not with the volume: the
last pass of a 1 GB Postgres taking 20 writes a second sent 4 MB. What a
database keeps in memory until it stops counts too: a Postgres under heavy
writes has up to its `shared_buffers` left to write then. Files under
128 KB, new files and files with hard links go whole. So does every changed
file when the target can't tell how exactly its volumes' file system keeps
times, as on NFS. Volumes can't move from a file system that keeps nanoseconds
to one that keeps whole seconds (ext3, or ext4 with 128-byte inodes: `tune2fs
-l` shows the inode size), since a copy there can't be checked: the move ends
in its first pass, while the services still run. A failure before the switch rolls back:
the environment stays where it was, its data untouched. After the switch the
source keeps forwarding the services' domains to the target
until the source server is removed, so DNS can catch up; Cloudflare
domains follow by themselves, and the move lists the DNS records to
change for the rest. The source's volumes stay as a last copy until you
remove them (the move names them). A deploy during a move waits for it;
`dock run` and jobs run except in the hold; backups, snapshots and
restores are refused until it ends. The environment's lock applies to the
move itself.

Environments that share a [database](databases.md#a-database-several-projects-can-use)
move together. Dock refuses to move one alone and names the others;
`--together` moves them all, as one, to a server the organization runs
each of them on: the projects stop before their database and start after
it, `--max-hold` counts for all of them, and when one fails they all stay.
Nobody connects to the database meanwhile.

To empty a whole server, see
[draining a server](servers.md#moving-environments-and-draining-a-server).

## Rename an environment

```sh
dock environment rename prod production -p shop
```

The new name is one of
[the organization's environments](servers.md#which-servers-an-environment-runs-on).
Its ID, kind, services, containers, volumes, domains, tokens and history
stay, and nothing is redeployed. It takes an admin of the whole project. A
preview keeps its name, and a rename is refused while a service of the
environment is deploying or the environment is moving to another server.

A running container keeps the name it was deployed with, in
`DOCK_ENVIRONMENT` and on its drained logs, until the service's next
release. The old name doesn't redirect and may be reused, so update
`--environment` flags, API paths and [project files](config-as-code.md),
and run `dock link` again in directories linked to it. Access requests
waiting for it end, since they name it as it was: make them again.

## Delete an environment

On the environment's **Settings** tab, choose **Delete** at the bottom and
type its name, or run:

```sh
dock environment delete staging -p shop --confirm staging
```

Its services are archived, then their containers, its network, volumes
and volume snapshots are removed from its server, its sites' analytics
events from the analytics store, and everything Dock knows of it
(releases, variables, domains, jobs, the tokens limited to it) is deleted,
which frees its name and its domains. Closed previews cloned from it go
too. Its activity stays in the audit log and its backups in their restic
repository; the answer says where. It takes an admin of the whole
organization, with its server online, and can't be undone. The project's
only environment can't be deleted (archive the project instead), a
preview is closed rather than deleted, and open previews cloned from it
are closed first.
