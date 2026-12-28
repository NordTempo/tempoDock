# Deploy on git push

Connect a service to a repository and branch on GitHub, GitLab, Gitea or
Forgejo, and every push to it deploys the service from source: the commit's files (or a subdirectory's)
go through exactly the pipeline of `dock deploy`, `dock.toml` included.
To run your tests first and deploy only when they pass, deploy from
your workflow instead ([GitHub Actions](github-actions.md)).

```sh
dock git connect acme/shop --branch main
dock git connect acme/monorepo --branch main --dir apps/web
dock git connect acme/monorepo --watch 'apps/web/**' --watch 'packages/ui/**'
dock git connect https://gitlab.com/acme/platform/shop --branch main
dock git status                                           # source, queued push, last delivery, skipped pushes
dock git deploy                                           # the branch's head now (or --ref <sha>)
dock release wait                                         # until that deploy is live or failed
dock git disconnect
```

## Monorepos: watch paths

A service deploys only on pushes that change a file it watches. By
default that is its directory (`--dir`), or the whole repository
without one. To watch other paths, like a shared package, list them,
once per `--watch`:

```sh
dock git connect acme/monorepo --dir apps/web --watch 'apps/web/**' --watch 'packages/ui/**' --watch '!**/*.md'
dock git connect acme/monorepo --dir apps/web --no-watch    # back to apps/web/
```

| Pattern | Matches |
|---|---|
| `packages/ui` | That file, or everything under that directory |
| `apps/web/**` | Everything under `apps/web/` |
| `*.json` | `*` and `?` stay inside one directory level: only the repository root's JSON files |
| `**/*.md` | Markdown files anywhere |
| `!**/*.md` | Leaves those out, even when another pattern matches |

Paths start at the repository root, not at `--dir`. Watch paths replace
the directory, so name it too if it should still count; only `!`
patterns keep the directory and leave files out of it. A push is
compared by the files its commits list. When the host doesn't list them
all (more commits than it sends, or a push of only an empty commit), it
deploys.

A skipped push is listed under the service's **Releases**, with which
files it changed, and in `dock git status`; the latest delivery says
`skipped` too. **Deploy** on one, or `dock git deploy --ref <sha>`,
deploys it anyway. Watch paths are set under **Settings › Source** too,
and pull requests' [previews](previews.md) follow them.

## Into a locked environment

A [locked environment](locks.md)
is locked for agents, so a push deploys into it as usual. Locked for
people too (a full freeze), a push doesn't deploy by itself: it waits
as an access request naming the commit, and with commit statuses on
(`--status`) GitHub shows it pending. An admin approves it
in the UI's Inbox, and the push deploys as usual; a newer push
replaces the one waiting. This is production's deploy approval. Deploy in
the UI or `dock git deploy` by a person isn't held.

## Through Dock's GitHub App

With a GitHub App installed for the org, connecting needs nothing
on GitHub: no webhook, no token, private repositories included, and
commit statuses are on. One push deploys every service of the repository
whose branch it goes to and whose watched files it changes.

An App is the platform's, made by an operator for every org, or an
org's own, made by its admins:

```sh
dock address set dock.example.com     # GitHub delivers pushes here (operator, once)
dock github app create --owner acme   # the org's own App under GitHub org acme (admin)
dock github app create --platform     # or an App for every org (operator)
dock github install                   # install it on its account, for the org
dock github installations             # the org's Apps and installations
dock github repos                     # what the org can connect
```

The org's **Settings → GitHub** does the same, the console's
**System → GitHub** lists every App, and **Settings → Source** suggests
the org's repositories when connecting.

## A new service from a repository

With the App installed, a service can start from a repository: **New
service › GitHub** lists the repositories the App can read (the newest
push first), then the directories of one that look like an app (a
`Dockerfile`, `package.json`, `go.mod` and the like) at a branch. Tick
one or several: each becomes a service connected to its directory, and
the branch's head deploys at once. In a monorepo, pushes that change
nothing in a service's directory don't deploy it ([watch paths](#monorepos-watch-paths)).

```sh
dock github paths acme/shop                       # directories that look like an app
dock service create web --repo acme/shop --dir apps/web
dock service create api --repo acme/shop --dir apps/api --branch staging
```

Connecting through the App checks that the branch exists and the
directory is one on it, so a typo fails at once.

An org's own App is private: only the GitHub account that owns it can
install it, and an installation there is the org's at once. No other org
sees it, and an installation on another account counts for nothing.
When an org may use several Apps (its own and the platform's), connecting
a repository goes through its own first, and `dock github install` takes
`--app <slug>`.

A platform App is private by default too: only the GitHub account that
owns it (yours, or `--owner acme`) can install it. With `dock github app
create --platform --public`, any GitHub account can, so each org deploys
from its own.
Each installation is assigned to one org, and only that org's services
can read its repositories. An install link is yours alone: it opens in the
browser you are signed in to Dock with, so sending it to someone else
installs nothing. After an install, GitHub sends the browser back to
Dock, then on to GitHub's authorize page for the App: if GitHub says you
can access the installation, Dock asks you to confirm the org and then
assigns it. Org admins install it for their own org with `dock github
install`. When someone else owns the GitHub account, they install the
App on GitHub and an operator assigns it. Installations made on GitHub directly are assigned by an
operator with `dock github assign <id> <org>`.

A platform App made before Dock kept its client secret lets
only operators' install links work. `dock github status` shows the
callback URL to add in the App's settings on GitHub; generate a client
secret there, then `printf %s "$SECRET" | dock github app secret <slug>`.

Removing an App (`dock github app remove <slug>`) or installing it again
forgets its installations. Services connected through them keep their
connection: the first push or pull request another installation delivers
for their repository moves them to it, if that installation is their
org's. Until then they don't deploy on push; `dock git connect` again
moves one right away.

## Through a webhook

Without the App, or with `--mode webhook`, each service has its own
webhook:

```sh
dock git connect acme/shop --mode webhook
printf %s "$GITHUB_TOKEN" | dock git connect acme/shop --mode webhook --token-stdin --status
```

`connect` prints the webhook to add on GitHub (repository → Settings →
Webhooks): its Payload URL, content type `application/json`, the secret
(shown once; `--rotate-secret` makes a new one) and "Just the push event".
The UI does the same under the service's **Settings → Source**: open
**Deploys from** for the webhook, the token and when the last push arrived.

A token stays with the repository it was given for: changing the branch
or the directory keeps it, and connecting the service to another
repository needs a token for that one (`--token-stdin`), or an empty one
to go on without.

| What arrives | What happens |
|---|---|
| A push to the branch | Queued, then deployed as a source release with the commit SHA, subject and author on it (`deploy abc1234 fix checkout`) |
| A push while a deploy of the service runs | Waits for it; a newer push replaces it. A push never cancels a running deploy; you can ([Cancel a deploy](releases.md#cancel-a-deploy)) |
| Other branches, tags, deleted branches | Ignored |
| A push changing nothing the service watches (its `--dir`, or its `--watch` paths) | Skipped, listed on Releases and `dock git status` |
| The commit already live | Ignored (`dock git deploy` deploys it anyway), unless a push of another commit is on its way: then this one replaces it |
| A bad or missing signature, an unknown webhook | Refused (401, 404) |
| A delivery ID seen in the last 7 days (a replay or a GitHub redelivery) | Answered, nothing deployed; use `dock git deploy` instead |

- **GitHub needs a public address to deliver to.** Dock's public address
  ([`dock address set`](install.md)) serves `/hooks/github/` (and
  `/hooks/git/`, for GitLab and Gitea). To keep the
  API private, set [`[hooks] public_host`](config-toml.md) instead
  to a hostname that points at the control plane (like an app domain):
  Caddy serves only `https://<public_host>/hooks/` there. Until
  there is one, `connect` works but says how to set it.
- **Private repositories over a webhook** need a fine-grained token with Contents read
  access to the repository; `--status` (commit statuses: pending, then
  success or failure, linking to the release when `[hooks] ui_url` is set)
  also needs Commit statuses read and write. Tokens are stored encrypted
  and never shown again: the API and UI only say whether one is set.
- Pushed releases are created by `github:<pusher>` (`gitlab:` and
  `gitea:` for those hosts); `dock git deploy`
  releases by whoever ran it. Connecting, changing and deploying need
  `deploy` on the environment.
- What happened to the latest delivery shows in `dock git status`, and in
  GitHub's delivery log (the response body).

## From GitLab, Gitea or Forgejo

A repository on gitlab.com or a GitLab of your own, or on a Gitea or
Forgejo (codeberg.org, gitea.com, your own), connects through a webhook
the same way. Pass the repository's address; Dock knows those hosts, and
for another one `--provider gitlab` or `--provider gitea` (Forgejo
included) says what it runs:

```sh
dock git connect https://gitlab.com/acme/platform/shop --branch main
printf %s "$TOKEN" | dock git connect https://git.example.com/acme/shop --provider gitea --token-stdin --status
```

`connect` prints the webhook to add there, and the UI's **Settings ›
Source** takes the address and shows the same steps:

| Host | Where | Set |
|---|---|---|
| GitLab | Settings › Webhooks › Add new webhook | URL, Secret token, Trigger: Push events |
| Gitea, Forgejo | Settings › Webhooks › Add webhook › Gitea (or Forgejo) | Target URL, content type `application/json`, Secret, Trigger on: Push events |

A private repository needs an access token, and so do commit statuses:

| Host | Token | For statuses |
|---|---|---|
| GitLab | A project access token (or a personal one) with `read_api` | `api`; Dock posts `running`, then `success` or `failed` |
| Gitea, Forgejo | An access token with repository read | Repository write |

Everything else is as above: branch, directory, queueing, locks,
`dock git deploy`. Previews of merge and pull requests are built from
GitHub only, for now. A host of your own must be at a public address,
unless an operator allows private ones for apps
([`[network] allow_private`](config-toml.md)). A token goes only to an
`https://` host, or to an `http://` one where private addresses are
allowed.
