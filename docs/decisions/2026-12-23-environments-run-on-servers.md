# Environments run on servers, and organizations say which

Status: accepted (decided by the owner, 2026-12-23). Supersedes in part [0015](0015-server-pools-and-placement.md) (an environment with chosen servers isn't placed by kind) and [0062](0062-org-alerts-and-operators.md) (an org's admins see the servers it may use). Superseded in part by [2026-12-24-servers-have-no-kinds](2026-12-24-servers-have-no-kinds.md) (the switches and placing by kind are gone). Amends [2026-12-17-choosing-a-new-environments-server](2026-12-17-choosing-a-new-environments-server.md)

## Context

Where an environment runs came from three places: switches on each server
(accepts production, accepts non-production, no new placements), a pin per
project, and a server named while creating one environment. None of them
says "this organization's production runs on tools-1", so an operator with
a production server, a staging server and one for internal tools had to
pin every project.

The owner's model: an environment runs on a server. An organization
defines which environments there are and where each runs; its projects
pick from them. Organizations and projects themselves run on no server.

## Decision

| Topic | Decision |
|---|---|
| Who defines them | Each organization, not the console, so two of them can use the same name for different servers |
| What is stored | A name with either "any server" or named servers. Every organization has `production` and `previews`, which stands for all previews of pull requests |
| Who changes it | The organization's unlimited admins, among the servers it may use |
| What they see | The names of those servers and whether they are online: no load, no other organizations. Other members see no servers |
| Which servers an organization may use | Every one, until an operator names the organizations that may use a server. Checked wherever something new arrives: creating, cloning, previews, pins, moves and drains |
| Several servers | Where the project already runs, else [the one using the smallest share of its memory](2026-12-24-servers-picked-by-use.md) |
| None can take it | Refused with the reason, never placed elsewhere |
| An organization loses a server | What runs there stays and still deploys; the server drops off its environments, and its projects' pins to it end. A move already running finishes |
| Kind | Stays what protects production (data access, locks, sleeping, builders). It decides placement only for "any server" |

It lands in steps. Where things run changes only when someone chooses a
server:

- An upgrade gives every organization its two fixed environments and the
  names its projects use, all on "any server", which places by kind as
  0015 does. So every next environment lands where it did before.
- Moves, drains and pins follow in
  [2026-12-24-moves-follow-the-environments](2026-12-24-moves-follow-the-environments.md).
- The switches on a server keep working. A chosen server
  still has to accept the kind and take new placements.
- A project has only environments its organization defines. Another name
  is refused when creating, cloning or renaming an environment and in a
  project file; an upgrade first defines every name in use.
- A project file never names a server, and a new project gets only the
  environments its file lists.

The last step replaces the switches, turning "any server" into the servers that
accept each environment then.

## Consequences

- An organization's admins learn the names of the servers it may use. An
  operator who doesn't want that limits those servers first.
- `previews` as a project's own environment shares its line with the
  previews.
