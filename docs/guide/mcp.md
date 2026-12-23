# MCP

The daemon is also an MCP server, so agents like Claude Code can operate
Dock through tools instead of the CLI: no install, no output parsing. It is
one endpoint for the whole platform, data included, at `/api/v1/mcp`
(Streamable HTTP). It takes the same scoped token, and every tool goes
through the same permission checks and audit as the API: a tool can do
exactly what the token can.

`dock mcp` prints the config for your current context. In the repository,
with the agent's token in `DOCK_TOKEN`:

```sh
claude mcp add --transport http --scope project dock https://dock.example.com/api/v1/mcp \
  --header 'Authorization: Bearer ${DOCK_TOKEN}'
```

That writes `.mcp.json`, which other clients read too:

```json
{
  "mcpServers": {
    "dock": {
      "type": "http",
      "url": "https://dock.example.com/api/v1/mcp",
      "headers": { "Authorization": "Bearer ${DOCK_TOKEN}" }
    }
  }
}
```

Claude Code fills in `${DOCK_TOKEN}` from the environment, so the file can
be committed. `dock mcp --show-token` prints the context's own token
instead; that is your login, so don't hand it to an agent.

Where MCP isn't allowed, `dock skill install` teaches the agent the CLI
instead ([Teach it the CLI](agents.md#teach-it-the-cli)).

| Tools | |
|---|---|
| Look | `whoami`, `list_projects`, `project_overview`, `export_project`, `service_status`, `service_stats`, `list_releases`, `release_details`, `diagnose`, `logs`, `list_servers`, `host_checks` (a server's host security findings; operators and platform viewers), `list_alerts` (the org's; `platform` for operators), `status_pages`, `list_errors`, `traces` (a service's traces, slowest since a release; with `trace`, one trace's spans), `metrics` (a service's app metrics: its charts' latest, lowest and highest; with `name`, one metric split by an attribute), `list_vulnerabilities` (what is vulnerable in live images and the fix), `list_registry_credentials` (admin; hosts and usernames only), `audit_log` |
| Ship | `deploy_image`, `redeploy`, `cancel_deploy`, `stop_service`, `start_service`, `rollback`, `clone_environment`, `wait_for_release`, `run_command`, `list_runs` |
| Git | `git_source` (where pushes deploy from, watch paths, skipped pushes), `set_watch_paths`, `deploy_commit` (a commit, branch or tag; also a skipped push) |
| Jobs | `list_jobs` (with `job`, its latest runs), `set_job`, `run_job`, `remove_job` |
| Templates | `list_templates` (with `name`, its services and inputs), `use_template` (`plan` only says what it creates) |
| Previews and sleep | `get_previews`, `get_preview`, `refresh_preview_data` (copy a preview's databases from its base again), `sleep_environment`, `wake_environment` |
| Status pages | `status_incident_open` (a draft unless told to post), `status_incident_update` (post, publish a draft, resolve, or change a draft's words), `status_maintenance` (schedule, start, complete, extend, cancel), `outside_uptime_checks` (list, add, update or remove the organization's checks of sites outside Dock; admin) |
| Configure | `create_service`, `update_service`, `set_pre_deploy_command`, `list_variables`, `set_variables`, `show_changes`, `apply_changes`, `discard_changes`, `list_domains`, `add_domain` (without hostname: a generated one; with `path`, that path of another service's domain), `check_domain`, `remove_domain` |
| Volumes | `list_volumes`, `add_volume`, `list_snapshots`, `create_snapshot`, `restore_snapshot` (into a new service only), `restore_to_time` (a Postgres database as it was at a moment, into a new service) |
| Project files | `plan_project_file`, `apply_project_file`, `import_compose` |
| Analytics | `analytics`: a site's stats, a breakdown, browser errors, Web Vitals, replays (listed only; watched in the UI), goals or funnels, or the project's sites |
| Data | `data_status`, `data_schema`, `data_rows`, `data_keys` (Redis; with `key`, one key), `data_query`, `data_insights`, `data_cancel`, `propose_data_changes` |
| Ask | `request_access`, `wait_for_request`, `list_requests` |

- **Project and environment default to the token's limits**, so a token
  for `shop/staging` only names the service. The server's instructions
  say who the token is; `whoami` shows it too.
- **The tool list fits the token**, since every tool costs the agent's
  context on every turn: a token limited to one environment sees no
  project or environment arguments and no
  `clone_environment`, and without data access there (the default) only
  `data_status` of the data tools; a `read` token only tools that change
  nothing; only operators and admins their own tools. A client lists the
  tools when it connects, so access granted later shows on reconnect.
- **Deploy tools wait** until the release is active or failed (default
  300 seconds, `wait_seconds` up to 900) and stream each step as a
  progress notification. A failed release comes back with its reason and
  the last lines of its container's output and build, so the agent can fix
  it without rolling back. When a wait runs out, or someone else's release
  is deploying, `wait_for_release` follows it the same way; there is no
  need to poll `release_details`.
- **Fixing a failed health check**: `update_service` stages a new `port`
  or `health_check_path` (and the other settings), `show_changes` reviews
  it and `apply_changes` deploys it, health checked like any release.
  The staging tools (`set_variables`, `update_service`,
  `set_pre_deploy_command`, `add_volume`) also take `apply`, which does
  both in one call, like the CLI's `--deploy`.
- **Logs** can be filtered: the `logs` tool takes `grep` (a plain
  substring; all lower case matches any case) and `stderr` (stderr lines
  only), applied after `tail`, like `dock logs --grep` and `--stderr`.
- **Errors are tool results** with the API's codes and a hint:
  `forbidden` means stop and report, `deploy_in_progress` means call
  `wait_for_release`, then retry. Its `release` field (in the API's error
  too) names the release that is deploying.
- **Data** follows the token's [Data panel grants](data-changes.md#who-may-do-what):
  tokens get nothing until an admin grants it (`dock token grant ci
  data:read`). `propose_data_changes` stores a changeset for someone to
  approve, and commits it only on non-production with `write` access;
  never on production.
- **Docs**: every guide page is a resource, `dock://docs/<page>`
  (`dock://docs/mcp` is this page), so an agent can read how Dock works
  and explain it to you.
- **Locked environments** refuse every change with `environment_locked`
  and file an access request ([Locked environments](locks.md)); `wait_for_request` waits for the
  decision. `request_access` asks first, with a reason, anywhere.
- **Not over MCP**, each for a reason:
  - Source deploys: use `dock deploy`; uploading a build context through
    a tool call would buffer it.
  - A shell in the running container (`dock exec`): `run_command` runs
    commands in a new container instead and leaves the serving one alone.
  - Archiving services and projects, removing volumes, deleting
    snapshots, in-place restores: they throw data away, so a person does
    them.
  - Locking and unlocking environments, approving access requests: a
    token must not loosen what a person set.
  - Log drains: they send logs off the server.
  - A service's access password, registry credentials, tokens, users:
    credentials a person chooses.
  - Creating projects and environments (`clone_environment` and
    `apply_project_file` aside), git connections, backups, alert channels
    and resolving alerts, servers, data setup: platform setup for admins.
