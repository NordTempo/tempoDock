# Every container on a server (`dock server containers`)

Status: accepted

Builds on [2026-12-16-host-shell](2026-12-16-host-shell.md) (root shells
on a server: who may, the per-server switch, the audit),
[0099](0099-one-obvious-place-for-each-feature.md) (the server page as sections) and
[0080](0080-permissions-roles-groups-and-agents.md) (platform
permissions).

## Context

Dock only ever looks at containers it labelled `dock.managed`. A server
often runs other work too: a media server started by hand, an old
compose stack, a container another tool left behind. The server page
showed its services and a memory breakdown that summed everything else
as "other containers", without names, so finding what ate a server's
memory, reading a stray container's logs or stopping it meant SSH.

## Decision

| Topic | Decision |
|---|---|
| What | Every container Docker has on the server, running or not: name, image, Docker's state and status ("Up 3 hours (healthy)", "Exited (0) 2 days ago"), published ports, and for running ones CPU and memory. Each says whose it is: a service's (linked to it, sidecars included), Dock's own (BuildKit, the registry, the analytics store, jobs), another Dock install's on the same Docker host, or not Dock's |
| Where | The server page's Services section becomes Containers: one list in three groups (services, Dock, not Dock's) with a filter, actions as buttons on the rows. `GET /servers/{server}/containers`, `dock server containers <server>` |
| Who reads | Whoever opens the server page: `servers.manage`, as `GET /servers/{server}` already asks |
| Cost | One Docker list call (no inspect per container) and the cgroup files service usage already reads, per request. The console fetches it only while the section is open, every 10 seconds, and not in a hidden tab. Nothing samples it on a timer |
| CPU | A rate needs two samples. Core keeps each server's last read in memory and rates against it; a container it has no sample of (the first read, one that just started) is sampled again half a second later, so the first read waits that long once and never shows a made-up 0% |
| Acting | Logs, start, stop, restart and remove, only on containers Dock doesn't manage (not on a service's, Dock's own, or another install's, which the node refuses too). They take the root shell's rules: a person holding `servers.shell` (an operator in the console or with `dock login --platform`; never a token, an agent or the MCP server), on a server whose Shell switch is on. A change (start, stop, restart, remove) needs a sign-in confirmed in the last 15 minutes, as opening the shell does; reading logs doesn't. With the switch on, the same person could do all of it in the shell, so this adds no power Dock didn't already hand out; with it off, Dock touches nothing it didn't start |
| Remove | Never forced on a running container (stop it first) and never takes volumes, named or anonymous: what a container Dock didn't make keeps is not Dock's to delete |
| Audit | `server.container.start`, `.stop`, `.restart`, `.remove` and `.logs` in the platform audit log: who, the server, the container's name and image |
| Transport | Node protocol 45 adds `all-containers`; 46 adds `control-container` and `foreign-logs`. An older node's error says to upgrade dock on it |
| Adopt | Not built. Turning a container into a Dock service means mapping its image, environment, volumes, network and ports onto a service's settings and moving its data: a feature of its own, not something listing gives for free |

## Consequences

- The memory breakdown's "other containers" can now be named on the
  same page, and a stray container can be stopped without SSH.
- A server with thousands of containers sends them all in one message
  (about 300 bytes each, within the node link's 1 MiB cap up to roughly
  3000). Paging waits until someone has such a server.
- Turning Shell on for a server now also means container actions there.
  The Shell section says so.
