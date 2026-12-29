# Config as code and Compose

## Export a project's config

```sh
dock project export shop > shop.dock.toml
```

Prints the project's live configuration as TOML (`--format json` for
JSON): environments, services and their settings, volumes, domains, git
connections and variables. Secret values are never included: a variable
is listed by name, unless its value is only references
(`${{postgres.DATABASE_URL}}`). Everything is sorted by name, so the file
diffs well in git.

## Config as code: `dock apply FILE`

The export is also a project file you can apply
(format in [project files](../project-file.md)):

```sh
dock project export shop > dock.project.toml   # edit it, commit it
dock apply dock.project.toml --plan             # what would change (--json for agents)
dock apply dock.project.toml                    # stage it
dock changes -e production                      # review, like any staged change
dock apply -e production                        # make it live
```

Applying a file never changes anything live: the difference becomes staged
changes in each environment, reviewed and applied like edits from the CLI
or UI, under the same permissions, environment locks and audit log. New
services are staged too (they run nothing until applied); a new image or
database service gets its first release when the environment's changes
are applied. `--deploy` applies right after staging. A project or
environment the file names that doesn't exist is created, empty, and a
new project gets only the environments in the file. The organization must
have them ([its environments](servers.md#which-servers-an-environment-runs-on)):
a file with another one is refused.

- **Nothing is removed by default.** Variables, domains and services the
  file doesn't mention are listed as kept. `--prune` stages their removal
  (archiving a service needs an admin, to stage and to apply). Volumes and
  environments are never removed by a file.
- **Secrets stay out of the file.** List a secret's name in `variables`;
  the plan says which ones still need a value and the command to set it.
  `values` holds the variables you do want in git: literals and
  references.
- **Shared databases connect at once**, by an admin, before anything is
  staged: the variables that name them need them. A file never disconnects
  one.
- `-e ENV` applies one environment of the file, which is what a token
  limited to one environment needs. A locked environment refuses a token's
  file as a whole, with what it would change there.
- Applying the same file twice stages nothing new.

## Move in from Docker Compose

```sh
dock import compose                          # plan ./docker-compose.yml as project <directory name>
dock import compose stack.yml -p shop -o dock.project.toml
dock import compose -p shop --apply          # create it
dock import compose -p shop --prune --stage  # later: update it, to review
```

`dock import compose` converts a Compose file into a project file and shows its
plan; nothing changes without `--apply` (or `--stage`). In the UI: New
project › Compose file, and Update from Compose in an environment's
Settings.

Run it again on a changed Compose file to update the project: the plan
lists the services it adds and changes, and the ones the file leaves out,
which are kept. `--prune` archives those (an admin's; volumes and backups
are kept, as with `dock service archive`). A Compose file never removes
domains, jobs or variables added in Dock. `--stage` stages the update for
review with `dock changes` instead of applying it, and `-e` picks the
environment (default production).

### Follow a Compose file in GitHub

```sh
dock compose follow acme/shop -p shop -e production --path deploy/compose.yaml
dock compose status -p shop -e production
```

An environment can follow a Compose file in a repository the
organization's GitHub App reads.
Each push to its branch that changes the file (or its `.env`, or an
`env_file` it reads) is converted and planned, and the changes are staged
in the environment for review: nothing runs until someone applies them
(`dock apply`, or Review and apply in the UI). Services the file drops are
kept, unless an admin follows with `--prune`; then their archive is staged,
and an admin applies it. `--auto-apply` applies a sync by itself when it
only adds and changes, nothing else is staged and no secret needs a value.
A sync sets a secret only while it has no value in Dock; later changes to
it are made in Dock (`dock env set`).
Services built from source still deploy as before. In the UI: the
environment's Settings › Compose.

| Compose | Dock |
|---|---|
| `image`, `build` | The service's image, or a source service (deploy it with `dock deploy <context>`) |
| `postgres`, `redis`, `mongo` images | Dock's database templates, with backups. Other services' URLs and passwords pointing at them become references (`${{db.DATABASE_URL}}`) |
| `environment`, `env_file`, `.env` | Variables. Passwords, tokens and keys are secrets: kept out of the file, their values staged from the Compose file (or asked for with `--apply` on a terminal) |
| `ports`, `expose` | The service's port; a published HTTP port gets a generated domain |
| Named and anonymous volumes | Named Dock volumes. Bind mounts and tmpfs aren't mounted (warned) |
| `depends_on`, `healthcheck`, `command`, `entrypoint`, resource limits | Start order, HTTP health check path, start command, memory and CPU limits. A command that uses a secret from `.env` reads it from a secret variable, through a shell; values inside a JSON argument are written out, with a warning that names their variables |

Anything Dock can't run as written (privileged mode, host networking,
capabilities, devices, extra ports, replicas, ...) is printed as a
warning, never dropped silently.
