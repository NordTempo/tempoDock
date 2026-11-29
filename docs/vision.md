# Vision

Your apps and their data on servers you choose, deployed by you, your
teams and your agents. Deploying there takes one command, and the
platform takes as little of the server as it can.

## Who it's for

- **NordTempo first.** Our apps on our servers, deployed by people and
  agents every day.
- **You and your teams.** Self-hosted, open source under the AGPL-3.0
  ([ADR 0082](decisions/0082-open-source-license.md)). Organizations are
  invite-only: Dock hosts people you know, not strangers.

## Rules

| Rule | In practice |
|---|---|
| **Idle means idle** | No polling. 29 MB and 0% CPU at rest, held by budgets in CI ([performance](performance.md)). |
| **Apps don't need Dock up** | The daemon can crash, restart or update while apps keep serving. |
| **Every change is a release** | Code or config: immutable, health-checked before traffic, one step to roll back. |
| **Nothing destructive by default** | Deleting is rare, explicit and needs an admin. An agent's worst mistake is a failed release that never got traffic ([safety model](safety-model.md)). |
| **One API, two clients** | The CLI and the UI do the same things and hold no logic ([ADR 0026](decisions/0026-ui-cli-parity.md), [experience](experience.md)). |
| **Small and boring** | One binary and SQLite before another service. Focused tests. |

## Not building

- One environment spread over several servers, or automatic failover.
  Environments move between servers without downtime instead
  ([ADR 0063](decisions/0063-moves-without-downtime-and-server-drains.md)).
- An orchestrator layer.
- Paid hosting, open signup, billing, or hosting untrusted workloads
  ([ADR 0008](decisions/0008-keep-doors-open.md) keeps the door open).
- Managed databases beyond a container, a volume and checked backups.
- Our own reverse proxy or container runtime.
