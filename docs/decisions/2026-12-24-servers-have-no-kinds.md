# Servers have no kinds, only the organizations' lists

Status: accepted (decided by the owner, 2026-12-23). Completes [2026-12-23-environments-run-on-servers](2026-12-23-environments-run-on-servers.md) and [2026-12-24-moves-follow-the-environments](2026-12-24-moves-follow-the-environments.md). Supersedes the rest of [0015](0015-server-pools-and-placement.md)'s placement

## Context

Organizations say which servers each environment runs on, but a server
also had to accept production or non-production, could be closed to new
placements, and each project had a server per kind. Two answers to one
question, and an environment could be refused by the one nobody looked at.

## Decision

| Topic | Decision |
|---|---|
| Goes away | "Accepts production", "accepts non-production" and "new placements" on a server, and a project's server per kind |
| Where a new environment goes | One of its organization's servers for it that is online: where the project runs that kind, or anything, or else the one using the smallest share of its memory |
| Any server | Every one the organization may use, those added later too. What a new organization starts with |
| A server named for one environment | Places that one only. It has to be online and open to the organization |
| Emptying a server | Closes it to every organization, and keeps the lists: opened again, they hold as before, also when edited meanwhile. Moving only production or the rest closes nothing |
| Off the organization's list | An environment some project still has moves nowhere until an admin puts it back |
| Before a server goes | The console names the environments that would have none left |
| Builders | What each builds stays a setting of its own, since production builds see production's variables. A server added as a builder doesn't build production until an operator lets it |

An update moves nothing, and a project's next environment lands where it
would have:

- "Any server" becomes the servers that take the environment now, by the
  kind its name gives.
- A named list loses the servers that no longer took the environment.
- A server closed to new placements stays open only to the organizations
  that have something there, and is on no list.
- A pin, and a project whose usual server isn't the one the list would
  give, become an exception for that project and environment, shown in
  its settings. A pin always holds, the other while the server
  is online and has room, or no other on the list has any.
- An install without a server yet keeps "any server".

Three things can differ, always within the servers allowed before: a
project with nothing of the kind yet goes near what it runs, so does one
whose usual server is full (or to the least full, when all are), and one
whose usual server is offline goes to another of the list.
`TestUpgradeKeepsWhereEnvironmentsLand` compares both rules on random
installs.

## Consequences

- A server added later is on no list of an organization that names its
  servers. Its row in the console says so, with the way to add it.
- An environment made with `--kind` against its name's follows its name's
  list, not its kind.
- Scripts that pass `--production`, `--non-production` or
  `--disable-placement` to `dock server` stop working.
