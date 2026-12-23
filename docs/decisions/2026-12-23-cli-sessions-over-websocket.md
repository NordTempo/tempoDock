# CLI sessions over WebSocket

Status: accepted. Amends [0023](0023-connect-tunnels.md), [0048](0048-one-off-commands.md), [0111](0111-shells-in-running-containers.md) and [2026-12-16-host-shell](2026-12-16-host-shell.md) (the transport of `dock connect`, `dock run`, `dock exec` and `dock server shell`)

## Context

These four commands sent `Upgrade: dock-exec` (or `dock-run`,
`dock-tunnel`, `dock-shell`). That failed in two ways against a control
plane on HTTPS:

- The CLI's HTTP/1.1 transport still offered `h2` in the TLS handshake,
  so a server with HTTP/2 answered in it and the CLI reported "could not
  reach" with the cause left out.
- Cloudflare's proxy drops an `Upgrade` other than `websocket`: the
  request arrived without it and was answered 426. The console's shells,
  WebSockets already, passed.

## Decision

| Topic | Decision |
|---|---|
| Transport | A WebSocket on the same paths, with the session's protocol as its subprotocol. Binary messages carry the same bytes as before (runframe frames, or a tunnel's raw bytes) |
| Auth | Unchanged: the bearer token on the request, no ticket. A browser can't send one with a WebSocket, so the tickets stay the console's way in |
| HTTP version | Go's client opens a WebSocket over HTTP/1.1 by itself, so the CLI has no transport of its own for these |
| Library | `github.com/coder/websocket`, which the server already uses, now in the client-only CLI too: 123 KB more (11,694,240 to 11,817,120 bytes, stripped), no dependencies of its own |
| Idle sessions | The CLI sends an empty binary message each 30 seconds: proxies close quiet sockets. Not a ping: a reader whose own writes are held up (a command slow to read its input) can't answer one in the library's 5 seconds, and the session would end. Not from the server: a message to a client that vanished stays unacknowledged, and TCP then takes about 15 minutes to give up instead of the keep-alive's 2.5, with the shell or run alive meanwhile. The console's shells send none, as before |
| Accepted limits | The same wait moves to a quiet CLI whose server vanished: about 15 minutes instead of 2.5, less harm than a root shell left open. While a command doesn't read its input and the input is backed up, no message gets through either, so a proxy may still close a session that also prints nothing |
| Older CLIs | The server still answers the bare upgrade. A new CLI on an older server gets 426, exit code 8 (`incompatible`) and the hint to update the server or install its version of the CLI |
| Errors | "could not reach" says why, for every command |

## Not done

- DNS-only for the control plane's hostname: it gives up the proxy's
  protection and leaves the commands broken for everyone else behind one.
- The bare upgrade as a fallback in the CLI: `dock self-update` installs
  the server's version.
