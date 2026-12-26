# Archive, rename, delete

## Archiving a service

`dock service archive web` removes the service's routes, then stops its
container in the background (up to 30 s; progress shows as events on the
last release). Volumes, releases and history are kept. Needs the `admin`
scope, and `--yes` when not on a terminal. It is refused while its
environment switches to another server.

`dock project archive shop` does the same for every service in every
environment of the project, then hides it from `dock project list`
(`--all` shows it). Once their containers are stopped, its environments'
Docker networks are removed, so their addresses go back to `[network]
pool`. An archived project takes no new environments or services. It is
refused while one of its services is deploying or one of its environments
switches to another server.

Archived services can't be rolled back, so their images leave the
rollback window: the registry deletes them at its next prune (an archive
starts one unless one ran in the last hour; otherwise the next deploy
does), and their copies on the service's server go as soon as its
containers have stopped.

Archiving works while a service's server is unreachable; the answer (and
the audit log) says what was left:

- **Offline server:** its containers are stopped and its routes removed
  when it reconnects. A project archive's networks there stay; the answer
  names them for `docker network rm` on that machine.
- **Revoked server:** containers on revoked server homelab were left
  running. Remove them on that machine (`docker ps --filter
  label=dock.managed=true`), or join it again with `dock server add` and
  they are removed when it connects.

## Deleting an archived project

An archived project keeps its volumes, history and name until it is
deleted. On its page, or in Settings › Archived projects, open `···`,
choose **Delete permanently** and type its name, or run:

```sh
dock project delete shop --confirm shop
```

Its containers, networks, volumes and volume snapshots are removed from
its servers, its sites' analytics events from the analytics store, and
everything Dock knows of it (releases, variables, domains, jobs, previews,
the tokens limited to it) is deleted, which frees its name and its
domains. Its activity stays in the audit log. Its backups stay in their
restic repository: the answer names the repository and the tags that find
them, should you want them gone too. Only an archived project can be
deleted, by an admin of the whole organization, with every server it is on
online. It can't be undone.

## Rename a service

On the service's page, open `···` and choose **Rename…**, or run:

```sh
dock service rename db orders-db -p club -e production --dry-run
dock service rename db orders-db -p club -e production
```

This needs an admin. The dialog and `--dry-run` say what it does first.

A service's name is its address on the environment's network, so this one
deploys: the service first, answering to both names, and then the services
whose variables refer to it (`${{db.DATABASE_URL}}`), with the new address.
A service with a volume, like a database, stops for a few seconds; others
don't stop. If the service doesn't start, it keeps its name and runs on.
Volumes, domains, settings, backups and history stay, and its activity
includes what it did under its old name.

- **An address typed by hand** (`DB_HOST=db`, or `db:5432` in a job or
  a start command) is listed, not changed. The
  service answers to its old name until no running service uses it, and only
  then can a new service take that name.
- **A Compose or project file** with the old name makes a new service of that
  name the next time it is applied. Rename it there too.
- **Other environments** keep theirs. Promoting a release matches services by
  name, so rename them the same way.
- **Rolling back** to a release from before a rename runs its image with
  today's name, variables and settings. So does one that uses an address
  nothing answers to any more.
- **While something deploys** in the environment, a rename is refused; try
  again when it ends.
- **Old page addresses** lead to the new ones. Commands and the API say what
  the service is called now.

An archived service can be renamed too, which frees its name. A preview's
services are named after those it copies, and can't be.

## Rename a project

On the project overview, choose **Rename project**, or run:

```sh
dock project rename shop storefront
```

This needs admin access to the whole project. Use the same lowercase name rules
as project creation. An archived project can be renamed too (its page, or
Settings › Archived projects), which frees its name for a new project.

The project's ID, services, containers, volumes, domains, tokens and release
history stay unchanged. Renaming does not redeploy anything, even if a deployment
is in progress. Open console pages follow the new address. Existing release
snapshots, including their `DOCK_PROJECT` value, stay as deployed; newly resolved
configurations use the new name.

Update bookmarked project URLs, explicit `--project` flags and API paths in
scripts. Old names do not redirect and may be reused. Current CLI versions
resolve linked directories by project ID; older clients need updating or
relinking. Historical audit targets retain the name used when the action happened.
