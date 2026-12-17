# Choosing a new environment's server

Status: accepted (decided by the agent, on Saile's direction). Amends [0015](0015-server-pools-and-placement.md)

## Context

Creating or cloning an environment always placed it automatically: where
the project's environments of its kind are, or for the first of a kind
the eligible server with the most free room. An operator who wanted a
load test on the homelab's second server had to create it and then move
it, or pin the project before its first environment of the kind. The New
environment dialog is to offer the choice, so the API needs it first.

## Decision

| Topic | Decision |
|---|---|
| Interface | An optional `server` on `CreateEnvironmentRequest` and `CloneEnvironmentRequest`; `--server` on `dock environment create` and `clone`. Empty means automatic placement, as before |
| Who | Platform operators only (`servers.manage`, as pins and moves). Server names are the platform's ([0062](0062-org-alerts-and-operators.md)): anyone else naming a server is refused, and nobody else is shown the choice. Creating an environment needs the org, where a platform credential never acts ([0080](0080-permissions-roles-groups-and-agents.md)), so an operator's org login counts their platform role for this, as for reserved hostnames; the operators' two-factor rule still applies |
| Eligible | Placement's own rule: the server accepts the kind, is online and isn't disabled for placement. The project's placement for the kind is always fine, since automatic placement would put it there anyway |
| Placement | Without a placement for the kind (a pin, or an earlier environment of the kind), the chosen server becomes it, so later ones follow. With one, a choice places only that environment; the placement stays. Rule 2 of 0015 is a default since [0053](0053-moving-environments.md), so a project split across servers within a kind is allowed |
| Audit | Unchanged: the org's log names no server |

## Consequences

- Operators no longer create-then-move or pin to put one environment
  elsewhere.
- A chosen server that differs from the project's leaves the project
  split within a kind, which a move or drain treats like any other
  environment.
