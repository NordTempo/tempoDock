# A root shell on a server (`dock server shell`)

Status: accepted (decided by the agent for the coordinator; UI pick
pending)

Builds on [0111](0111-shells-in-running-containers.md) (shells in
running containers: its frames, node call, tickets and ending),
[0080](0080-permissions-roles-groups-and-agents.md) (platform
permissions) and [0101](0101-features-on-and-off.md) (optional features
are off until turned on).

## Context

Dock opens shells in a service's container (ADR 0111), never on the
server itself. Looking at a full disk outside Docker, a stuck unit,
the firewall, kernel messages or the dock service still meant SSH: a
key per operator on every server, no record in Dock of who logged in,
and a port open (or a Tailscale ACL) for it. Servers that joined over
the node link alone have no other way in.

A root shell on the host is the most an operator can hold in Dock,
so it is off until an operator turns it on for that server, and is
only ever opened by a person.

## Decision

| Topic | Decision |
|---|---|
| Command | `dock server shell <server>`: a login shell (`bash -l` where the host has bash, `sh -l` otherwise) as root, in `/root`, with stdin and a terminal. Terminal only: no `-- <command>` form, and the API refuses a session without `tty` and `stdin`, so it isn't a way to script hosts (that is what deploys, jobs and `dock run` are for) |
| Switch | Per server, `servers.shell`, off for every server, existing and new. `dock server update <server> --shell` / `--no-shell`, `PATCH /servers/{server}` `{shell}`, and the server page. Turning it on or off is `servers.manage`, audited as `server.update`. Off ends every shell open on that server at once. No platform-wide switch beside it: one switch per server is the one place that decides, and the Features page doesn't list it (it lists what takes memory and disk) |
| Permission | `servers.shell`, a new platform permission (ADR 0080). Only the operator role holds it; platform viewers never do |
| Who | A person: a browser session, or a platform login (`dock login --platform`), whose user holds `servers.shell` now. Never an org token or an org login (they don't run the platform), never a platform token an operator made in Console › Tokens (no person behind it; that is what automation and agents get), never the MCP server (no tool). A browser session confirms it's you (passkey or password) when its sign-in is older than the usual 15 minutes, as other sensitive actions do |
| Agents | Never. No MCP tool, no agent token reaches it, and an operator-made platform token is refused even with the operator role. What Dock can't do is tell an agent driving a person's own `dock login --platform` apart from that person: the session is terminal only and audited under the person's name, which is as far as a server can go. The answer there is the person not handing an agent their platform login |
| How | The node starts a container from the restic image already pinned for snapshots (busybox's `nsenter`): privileged, the host's PID and network namespaces, labeled a job of this control plane. It runs `nsenter -t 1 -m -u -i -n -p` into PID 1's namespaces and the host's own shell there. The dock service can't open one itself: it runs as the `dock` user, sandboxed (`ProtectSystem=strict`, `NoNewPrivileges`), and a shell inside that sandbox wouldn't be the host. Docker access is already root on the host; this uses it in one place, for one switch |
| Ending | Removing the container ends the session and everything it started: with the host's PID namespace, containerd kills every process in the container's cgroup when it stops, `setsid` and `nohup` ones included (checked on Debian 13, Docker 29). A process the shell hands to systemd (`systemctl start`, `systemd-run`) is systemd's and stays, as it would over SSH. The session ends when the shell exits, the caller goes away, the switch goes off, the person's access changes (platform role, disabled account, revoked login), their sign-in or login expires, the control plane stops, or after 24 hours. A container a stopped node left behind is removed with the other cut-short jobs when it starts again |
| Transport | The `dock exec` frames (`runframe`) over `GET /servers/{server}/shell`, upgraded to `dock-shell`, bearer tokens only. The browser asks for a ticket (`POST /servers/{server}/shell-tickets`, behind the CSRF guard) and opens `GET /servers/{server}/shell/ws` with it, from the console's own origin, as for container shells. Remote servers: node protocol 44 adds `host-shell`, one full-duplex call framed like `exec`; an older node's error says to upgrade dock on it |
| Audit | `server.shell` in the platform audit log when the session opens: who, the server, and how they signed in. Nothing typed or shown is kept |
| Public demo | Off, as every shell is |

## Consequences

- No SSH key or open port is needed to look at a server, and every
  root session has a name in the audit log.
- The node link can now start a root shell on every server whose switch
  is on. A control plane that is taken over could turn the switch on
  first; servers that must never allow it need another layer (a node
  setting that refuses the op) that isn't built until someone asks.
- What a session did as root isn't recorded, only that it happened.
