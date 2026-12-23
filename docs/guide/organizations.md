# Organizations

An organization owns projects, members, tokens and settings. One person
can belong to several and switch between them in the menu's switcher
or with `dock org use`. Servers are the operators': an organization
defines its environments and
[which servers each runs on](servers.md#which-servers-an-environment-runs-on).

```sh
dock org list               # yours, the current one marked
dock org use acme           # act in acme from now on
dock org create acme --name "Acme"
dock org rename --slug acme-inc   # old links and CLI links keep working
```

## Members and roles

Members are people with one role in the organization:

| Role | May |
|---|---|
| `read` | See projects, logs, metrics and variable names |
| `deploy` | Also deploy, change settings and variables (values stay write-only), run commands, resolve errors and alerts |
| `admin` | Also read variable values, manage members, tokens, locks, previews and the organization's settings |

```sh
dock org invite ana@example.com --role deploy   # prints an invite link to send
dock org invites                                # pending ones
dock org member role ana@example.com admin
dock org member remove ana@example.com
```

Reading or changing database data is a role like the others, the Data
panel's ([Data](data-changes.md#who-may-do-what)). An admin can require two-factor
sign-in for every member (`dock org two-factor on`, see
[Two-factor sign-in](two-factor.md)).

## Groups, roles and grants

A member's role puts them in one of the groups every organization starts
with: Admins, Developers and Viewers (Approvers is a fourth, for people
who decide access requests). A group gives built-in roles, an area at a
level like `deploy:edit` or `logs:view` (`dock role list`), on the whole
organization, one project or one environment, optionally only for some
environment kinds (production, other, previews) or a while. Make your own
groups for job functions, like contractors on one project's staging:

```sh
dock group create Contractors
dock group grant Contractors deploy:edit -p shop -e staging
dock group grant Contractors logs:view -p shop
dock group add Contractors ola@example.com
dock grant ola@example.com data:read -p shop --for 4h   # a one-off
dock can ola@example.com                                # what adds up
```

An organization's own roles bundle built-in roles and single permissions
under one name, granted like a built-in one:

```sh
dock role create "Release manager" --include deploy:edit,variables:edit --permission errors.manage
dock group grant Leads "Release manager"
```

The same is in Settings › Members, Groups and Roles, and Settings › Data
access lists every grant that gives access to databases' data. On a new
install groups and grants decide from the start. An install that had
people before groups keeps deciding by role, with groups only showing what
would change, until the platform's operator switches the permission model
(`dock platform access-model enforce`); data access follows groups and
grants either way.

## Tokens

Tokens act for CI, scripts and agents. Each has a role of its own and can
be limited to one project or environment. Database access is a grant of
its own (`dock token grant ci data:read`).

```sh
dock token create ci --scope deploy --project shop
dock token create agent --scope deploy --project shop --environment staging
dock token list
dock token revoke 7
```

Locking an environment (`dock env lock production`) makes tokens' changes
there wait as access requests for an admin; people signed in are not
stopped. See [Agents](agents.md).

## Organization settings

| Setting | What |
|---|---|
| Variables | Values every project's services can reference as `${{org.KEY}}` (`dock org env set`) |
| Environments | The environments its projects can have and the servers new ones are created on (`dock org environment set`, [guide](servers.md#which-servers-an-environment-runs-on)) |
| Alerts | Where the organization's alerts go (`dock alerts channel`) |
| GitHub | The organization's own GitHub Apps and its installations of the platform's, for deploys on push and previews (`dock github app create`, `dock github install`) |
| DNS | Connections that create DNS records: Cloudflare (tunnels and redirects too, `dock cloudflare add`) and other providers (`dock dns add`) |
| Registries | Credentials for private images (`dock registry login`) |
| Data access | Who can read or change databases' data, from groups and grants (`dock group grant`, `dock grant`) |

## Activity

The menu's **Activity** lists every change in the organization, by
whom (`dock audit`). Opened from a project, it shows that project's.
