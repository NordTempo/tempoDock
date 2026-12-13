# Agents

How to let an AI agent (Claude Code, a CI job, any bot) deploy with `dock`
without being able to break or destroy things.

The model: the agent gets a **scoped API token**, never SSH or Docker access.
`dock login` in the browser is for people at a terminal; it gives the CLI
your own access, as much of it as your agent setting lets your agents use
(see [Your agents](#your-agents)). Agents of the organization get their
own token, limited to what they deploy.
Every rule is enforced by the daemon, not by the agent behaving. The worst
outcome of a bad deploy is a failed release that never got traffic.

## 1. Create a token

As an admin of the organization, with an unlimited admin token (the one
from install). The token belongs to that organization and never acts in
another:

```sh
dock token create claude-shop-staging \
  --scope deploy --project shop --environment staging --expires 30d --json
```

With `--json` it prints `{"token": {...}, "secret": "dock_..."}`. The secret
is shown once. Pick the narrowest fit:

| Scope | Use for |
|---|---|
| `read` | Monitoring and triage bots: status, logs, releases, resource use, variable names |
| `deploy` | Agents that ship: deploy, roll back, restart, variables, domains |
| `admin` | Humans only. Never give an agent `admin` |

| Limit | Token can touch |
|---|---|
| none | Every project |
| `--project shop` | All environments of `shop`, and create new ones |
| `--project shop --environment staging` | Only `shop/staging` (recommended for agents) |

Tokens are stored hashed, show `last_used_at`, and can be revoked any time:
`dock token list`, `dock token revoke <id>`.

A token is an agent of the organization: its scope and limit are grants
(its scope's roles at its limit's place), which an admin can widen, end
or add to by putting it in groups, like a person:

```sh
dock token access claude-shop-staging                       # its grants and groups
dock token grant claude-shop-staging logs:view -p shop      # read shop's logs too
dock group add Triage claude-shop-staging --agent           # what Triage gives
dock grant revoke 42                                        # end a grant
```

They decide while the platform's permission model does: from the start
on a new install, and after `dock platform access-model enforce` on one
from before the model; until then its scope and limit do.

### The organization's agent rules

Admins cap every agent of the organization, people's and its own, in
Settings › Agent rules or with `dock agent rule`, and can make their
changes somewhere wait for an approver:

```sh
dock agent rule data=propose --kinds production        # no agent writes production data
dock agent rule deploy=all --kinds production --ask    # agents' production deploys wait for an approver
```

The rules cap tokens too, so a token only tightens them: loosening a rule
and exempting a trusted token (a CI token, in Settings › Agent rules) are
for a person in the browser, and the CLI, which acts with a token, does
neither. `dock token bypass ci off` ends an exemption.

Asking first is for changes inside an environment (the Deploy, Variables,
Logs, Domains, Analytics and Projects areas); for the others, lower the
level. An agent that asks first before it uses something can't hand it
on either: it makes no token, grant, invite or role with it. A person
does.

## 2. Give it to the agent

```sh
export DOCK_URL=http://100.64.0.10:7070
export DOCK_TOKEN=dock_...
```

With `DOCK_URL` set, contexts and the config file are ignored entirely, so a
fresh sandbox needs nothing else. Keep the token in the sandbox's or CI's
secret store, not in the repo. The agent's machine must reach the API (e.g.
on the tailnet).

Check what the token can do:

```sh
curl -fsS -H "Authorization: Bearer $DOCK_TOKEN" "$DOCK_URL/api/v1/me"
# {"kind":"token","name":"claude-shop-staging","scope":"deploy","project":"shop","environment":"staging"}
```

Tell commands where to deploy with flags, or `dock link` once in a
persistent workspace:

```sh
dock deploy --project shop --environment staging --service web --json
```

Every command that acts on a service takes `--project/-p`,
`--environment/-e` and `--service/-s`. A directory's link still supplies
them when `DOCK_URL` is set; only its context (server) is ignored.

## 3. Output and exit codes

- **Always pass `--json`.** stdout is then exactly one JSON value; fields are
  only ever added, never renamed or removed. Tokens are never printed.
- **Errors** are one JSON object on stderr:

  ```json
  {"error": {"code": "health_check_failed", "exitCode": 6, "message": "...", "hint": "..."}}
  ```

  `code` is the server's reason when it gave one (`deploy_in_progress`,
  `hostname_taken`, `build_failed`, ...), otherwise the exit code's name.
- **Never prompts** when stdin isn't a terminal. Missing input is exit code 2
  with the flag to pass. `--yes` skips confirmations, never permission checks.

| Exit | Name | What the agent should do |
|---|---|---|
| 0 | `ok` | Continue (verify the deploy, below) |
| 1 | `error` | Stop and report the message |
| 2 | `usage` | Fix the command using `hint`. Nothing was done |
| 3 | `auth` | Stop. Missing token or the token lacks the scope: `message` says why, `hint` what would allow it and whom to ask. Report both. Don't look for another credential |
| 4 | `not_found` | Check names with `dock project list`, `dock service list`. Don't create things to make it pass unless asked |
| 5 | `conflict` | `deploy_in_progress`: run `dock release wait`, which follows the running release until it is done, then retry. `environment_locked`: tell the user, then `dock request wait <id>` ([Locked environments](locks.md)). `hostname_taken`: stop and report |
| 6 | `deploy_failed` | Build or health check failed. **Traffic was not switched; don't roll back.** Read logs, fix, deploy again |
| 7 | `unreachable` | Retry with backoff (10 s, 30 s, 60 s), then stop and report |
| 8 | `incompatible` | Stop. CLI and server versions differ |

## Your agents

An agent that runs with your `dock login` (Claude Code at your terminal)
acts for you: it can do what you can, as you are now, and no more. On
your Account page, or with `dock agent`, you decide how much of that your
agents may use, per area role and environment kind, and where they ask
you first:

```sh
dock agent settings                                   # each area's level per kind
dock agent set deploy=view --kinds production         # look, don't touch, in production
dock agent set deploy=edit --kinds production --ask   # or: ask me first
dock agent set data=off                               # no Data panel at all
dock agent set logs=view --agent 42                   # narrow one agent only
```

- With no setting, agents may use everything you have but approving.
- In the Data panel your agents get what your Data panel grants give you
  ([data](data.md)), up to the `data` level you set here: an admin's agent
  with `data=all` opens tunnels as the admin does. Below `full`, sensitive
  columns stay masked for them.
- An agent may tighten its setting itself; loosening it takes you, signed
  in on the Account page.
- A change where you asked to be asked becomes an access request that
  only you decide, in the Inbox: `setting variables in shop/production
  waits for ada@example.com's approval as access request #12`. Approved,
  it runs as the agent.
- This applies while the platform's permission model decides (a new
  install's does; an older one after `dock platform access-model
  enforce`); until then your role does.

## What a `deploy` token can and can't do

| Can | Can't |
|---|---|
| Deploy source or images, roll back, restart | Archive services (`admin`) |
| Run one-off commands in a service's image (`dock run`, MCP `run_command`) with its variables, audited with the exit code; secret values in their output are masked | Run anything on the host itself |
| Create services in its environment | Create projects (needs an unlimited token); create environments when limited to one |
| Set, unset and apply variables | Read secret values, even in the staged-changes diff |
| Add, generate and remove domains | Manage tokens or users |
| Change service settings and add volumes (both staged) | Delete volumes (nothing deletes volumes as a side effect) |
| Clone an environment (when not limited to one): references and new template credentials come along | Copy secret values into the clone; they are listed for someone to set |
| Read status, releases, logs, audit events of its environment | See or touch any other project or environment |
| | Reach Docker, BuildKit, Caddy or the host. Deploy over the platform itself |

Within its environment a `deploy` token can still do harm that passes a
health check: remove a domain, or set a wrong variable. And the code it
deploys or runs reads the service's variables: masking stops `dock run
printenv`, not a command that encodes them first, so deploying and running
reach the secrets of the environments a token may deploy to. So:

- Limit agents to non-production environments; deploy production
  yourself.
- Give services a health check path that checks their dependencies.
- Review `dock audit --json`: every change is recorded with the token's name.

## Deploy, verify, roll back

`dock deploy` waits until the release is `active` or `failed` and streams
progress to stderr. With `--json` it then prints the final release
(`number`, `status`, `error_code`, ...), also when it failed. To follow a
release that is already running (another deploy, or one whose wait was
cut off), `dock release wait [N]` waits until it is done and exits the
same way.

A failed deploy needs no rollback. To learn why it failed (or why the live
release crash loops or turned unhealthy), `dock diagnose --json` (MCP
`diagnose`) returns one bundle: the likely cause with its fix
(`cause.rule`, `cause.summary`, `cause.fix.cli`; an empty rule means no
rule matched), what was ruled out (`checked`), and the evidence. Rollback
is for a release that went live but misbehaves:

```sh
#!/usr/bin/env bash
# Deploy the linked service, smoke-test it, roll back if the smoke test fails.
set -uo pipefail
check_url="https://web-shop-staging.apps.example.com/healthz"

# The release serving now, to roll back to.
prev=$(dock releases --json | jq -r 'map(select(.status == "active"))[0].number // empty')

for attempt in 1 2 3; do
  dock deploy --json >release.json 2>error.json
  code=$?
  case $code in
    0) break ;;
    5) dock release wait >/dev/null 2>&1 ;;  # another deploy in progress: follow it to its end
    7) sleep $((attempt * 20)) ;;           # server unreachable
    6) jq . error.json; exit 6 ;;     # build/health check failed; previous release still serving
    *) jq . error.json; exit "$code" ;;
  esac
done
[ "$code" -eq 0 ] || exit "$code"

number=$(jq -r .number release.json)
for _ in $(seq 10); do
  if curl -fsS --max-time 5 "$check_url" >/dev/null; then
    echo "release $number is live"; exit 0
  fi
  sleep 3
done

echo "release $number failed the smoke test; rolling back to $prev" >&2
[ -n "$prev" ] && dock rollback "$prev" --json
exit 1
```

After an exit 6, the reason is in the error's `message` and the release's
`error`. Build output: `dock logs --build`; app output of the failed release:
`dock logs --release <number>`.

## Instructions for the agent

Paste into the repo's `CLAUDE.md` (or `AGENTS.md`), adjusted to your names:

```md
## Deploying (Tempo Dock)

This repo deploys with the `dock` CLI. `DOCK_URL` and `DOCK_TOKEN` are set.
The token can deploy `shop/staging` only.

- Always pass `--json`. Parse stdout. Errors are one JSON object on stderr:
  `{"error": {"code", "exitCode", "message", "hint"}}`.
- Deploy: `dock deploy --project shop --environment staging --service web --json`.
  It waits until the release is live or failed.
- Branch on the exit code:
  - 0: deployed. Verify it (below).
  - 5 with code `deploy_in_progress`: run `dock release wait --json` (it
    follows the running release until it is done), then deploy again.
  - 6: build or health check failed. Nothing changed; the previous release
    still serves. Do not roll back. Read `dock logs --build` and
    `dock logs --release <number>`, fix, deploy again.
  - 7: server unreachable. Retry with backoff, then stop and report.
  - 2, 3, 4, 8 or 1: stop and report the error and its `hint`. Don't work
    around it.
- Verify after 0: `curl -fsS https://web-shop-staging.apps.example.com/healthz`
  and look for errors in `dock logs --since 2m --json`.
- If verification fails: `dock rollback <number of the previously active release> --json`,
  then report what happened.
- Variables: `dock env set KEY=value --json` stages a change; the next deploy
  takes it live. Secret values are write-only for you; never try to print them.
- Never ask for an admin token, use SSH or Docker on the server, or deploy
  to production.
```

## CI

On GitHub Actions, use the **Deploy to Tempo Dock** action: it installs
the CLI the server runs with its signature checked, deploys, shows the
build in the job's log and fails the job when the release fails
([Deploy from GitHub Actions](github-actions.md)).

Elsewhere, the runner needs the CLI: `install-cli.sh` from the release
the server runs (`dock version` shows it), with `DOCK_VERSION` set and
`DOCK_REQUIRE_SIGNATURE=1` so a release whose signature doesn't check out
doesn't install. The deploy itself only uses `DOCK_URL` and `DOCK_TOKEN`;
`--json-file` keeps the build's progress in the log and writes the result
for the job to read ([CLI conventions](../cli.md#output)):

```sh
curl -fsSL https://github.com/NordTempo/tempoDock/releases/download/v0.56.0/install-cli.sh \
  | DOCK_VERSION=v0.56.0 DOCK_REQUIRE_SIGNATURE=1 sh
dock deploy --image "ghcr.io/acme/web:$CI_COMMIT_SHA" \
  --project shop --environment staging --service web --json-file release.json
```

The runner must reach the API: use Dock's [public address](network.md#public-address)
as `DOCK_URL`, or join the runner to the tailnet. Never expose the API port itself.
