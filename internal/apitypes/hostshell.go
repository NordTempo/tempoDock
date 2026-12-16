package apitypes

import "time"

// Root shells on servers (`dock server shell`).

// HostShellProtocol is the Upgrade token of a root shell session: `GET
// /servers/{server}/shell` with `Connection: Upgrade` and `Upgrade:
// dock-shell`, then runframe frames both ways, as for ExecProtocol.
const HostShellProtocol = "dock-shell"

// HostShellEnd is a root shell session's Exit frame: the shell's exit
// code, or why it didn't get one.
type HostShellEnd struct {
	// ExitCode is the shell's, when it exited.
	ExitCode *int `json:"exit_code,omitempty"`
	// Error says why the session ended without an exit code, Code is its
	// error code when it has one (conflict: shells are off on the server;
	// server_offline; forbidden: the caller's access changed).
	Code   ErrorCode `json:"code,omitempty"`
	Error  string    `json:"error,omitempty"`
	Server string    `json:"server"`
}

// HostShellTicket lets a browser open a root shell's WebSocket: `GET
// /servers/{server}/shell/ws` with the subprotocols `dock-shell` and the
// ticket. It is good once, for ExecTicketSeconds, for the person and
// server it was made for.
type HostShellTicket struct {
	Ticket    string    `json:"ticket"`
	ExpiresAt time.Time `json:"expires_at"`
}
