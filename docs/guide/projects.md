# Archive, rename, move, delete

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

On the service's page, open `···` and choose **Rename or move…**, or run:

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

## Move services to another project

On the project's page, open the environment's `···` and choose **Move
services…**, or run:

```sh
dock service move web db mailer -p tickets -e production --to club/production --dry-run
dock service move web db mailer -p tickets -e production --to club/production \
  --rename web=tickets-web --rename db=tickets-db
```

This needs an admin of the project they leave who can deploy in the one they
go to. Both environments have to be in one organization, on one server and of
one kind: production moves to production. The dialog and `--dry-run` say what
the move does first.

A service with a volume, like a database, stops for a few seconds, and the
services that use it wait along: their requests are held, not refused. The
others don't stop. If one doesn't start in the new project, all of them are
back as they were.

Dock removes the old containers last. If it can't, the services already run in
the new project, but deploys in both environments wait. The project's page and
`dock service move --status` say why, and Dock tries again until it can.

| Moves along | Stays |
|---|---|
| Volumes, variables, domains, releases, logs, stats, errors, alerts, uptime checks, backups and their schedule, scheduled jobs, the Git connection, the analytics site | The old project's shared variables, its log drains, tokens limited to it, and who has access to it |

- **Shared variables** of the old project become the service's own, so its
  values stay the same. It gets those of the new project too, except where it
  has its own.
- **What uses each other** moves together. If only one of the two would move,
  Dock says which and waits: take the other along, or go on with `--break`.
- **A shared database** they use has to be connected to the environment they
  go to first, with the same data (`dock db connect --data`). The old project
  still owns its tables, so only it can change them.
- **A path of a domain** between one that moves and one that stays keeps
  working, and keeps both environments on their server.
- **An address typed by hand** (`DB_HOST=db`) that the move would change stops
  it. Dock names the variable: make it a reference first, like
  `DB_HOST=${{db.DOCK_PRIVATE_DOMAIN}}`.
- **Its old name** isn't kept. A service that gets another name in the new
  project doesn't answer there to the one it had in the old project. Only a
  rename within a project keeps the old name while it is used.
- **A Compose or project file** in the old project makes them again there the
  next time it is applied. Take them out of it. One in the new project that
  removes what it doesn't have needs them in it first.
- **Open previews** of what moves close. The next push opens them in the new
  project.
- **Rolling back** to a release from before the move runs its image with
  today's name, variables and settings.
- **Their pages** are under the new project. Commands with the old one say
  where a service went.

To move back, move them the other way.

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
