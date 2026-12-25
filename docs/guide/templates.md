# Templates

A template creates an app in one step: its services, volumes, generated
secrets and a domain. Umami comes with its Postgres, Paperless-ngx with
Postgres and Redis, Twenty with a worker. Postgres and Redis are templates
too.

## Use one

```sh
dock template list                      # the catalog
dock template show umami                # its services and inputs
dock template use umami -e production   # create and deploy
dock template use umami --new-project -p stats -e production   # in a project of its own
```

In the UI: **New service › Template**, or **New project › From template**
for a project of its own. Pick the app, fill in its inputs, Create.

- The main service gets the name you give (`--name`, default the
  template's), the others `NAME-<part>`: `umami` and `umami-db`. Use a
  template twice in one environment with another name.
- A template with a domain gets the one you pass (`--domain`) or a
  generated one. A server without a base domain needs `--domain`.
- Inputs are `--set KEY=VALUE`, one per input. `show` lists them, with
  their defaults; secrets are sealed like any variable.
- It waits for the first deploys (`-d` doesn't). Other staged changes in
  the environment stay staged.

An app that publishes no image, such as Doop, is built from its public
GitHub repository on your server, at the version the template names. The
first deploy takes a few minutes longer; `show` says `builds owner/repo@v1.2.3`.

## Afterwards

The services are ordinary: change settings, variables and volumes, roll
back, archive, as with any service. Generated secrets are variables;
admins reveal them on the Variables tab. The service page says which
template made it (`dock service show`), and a newer template never changes
it. Each template's notes say what to do first, such as creating the
admin account.

An app built from its repository is connected to it like any
[repository source](git-push.md), with no webhook set up, so a new
version deploys only when you ask:

```sh
dock git connect doop-design/doop --branch v0.20.0 -s doop -e production
dock git deploy -s doop -e production
```

Apps whose first visitor becomes the admin, that come with a default
password, or that have no sign-in of their own start behind your Dock
sign-in: only your organization's members can open them. Set the app up,
then open it to everyone with `dock access public` (or Settings,
Domains), or keep it private.

## Edit before creating

```sh
dock template use n8n --file -e production > n8n.toml
# edit it, then:
dock apply n8n.toml --plan
```

`--file` prints the project file a template expands to. Its generated
secrets are names without values there: set them with `dock env set`
before deploying, or apply the file and set them on the staged services.
For an app built from its repository, the file's first lines give the
commands that connect it and build the template's commit.
An app that starts behind your Dock sign-in has `access = "login"` in the
file, so it does there too.

## Your organization's templates

Admins save an environment's services as the organization's own template,
which its members find first in the picker and use like Dock's:

```sh
dock template save shop-stack -p shop -e production --services api,worker,db
dock template show umami --toml > stats.toml   # start from one of Dock's
dock template save --file stats.toml           # after changing its name
dock template remove shop-stack                # services made from it stay
```

In the UI: the project's Settings › Config file, **Save as template…**. Settings, volumes,
jobs and the references between the services are kept, a service
deploys after those it references, parts named after the main service
(`shop-db`) lose its name (`db`), and database templates stay templates. Variables that aren't references become inputs
the form asks for: a template never carries a value someone set. Services
that build from source aren't saved this way: deploy them from an image
first, or write the service in a template file with a public GitHub
repository and the commit to build:

```toml
[[services]]
  name = "app"
  git = { repository = "acme/shop", branch = "v1.4.0" }
  commit = "<the tag's full 40-character commit>"
```

## For agents

MCP `list_templates` (with `name`: its inputs) and `use_template` (with
`plan` to only see what it creates).

## What isn't a template

Apps that need the Docker socket, host networking, UDP or other TCP ports
from outside, host folders or GPUs don't run on Dock, nor do pairs of
services sharing one volume. For anything else, `dock import compose`
converts its compose file.
