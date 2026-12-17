package apitypes

// ServerStatus is a server's link status (ADR 0014 section 5).
type ServerStatus string

// Server statuses. The local server is always online.
const (
	// ServerOnline: connected and compatible; deploys go through.
	ServerOnline ServerStatus = "online"
	// ServerOffline: not connected since LastSeenAt; deploys are rejected
	// with server_offline.
	ServerOffline ServerStatus = "offline"
	// ServerIncompatible: connected, but its dock is too old for this
	// control plane; nothing is deployed there until it is upgraded.
	ServerIncompatible ServerStatus = "incompatible"
	// ServerJoining: a join token was issued (`dock server add`) and the
	// server hasn't joined with it yet.
	ServerJoining ServerStatus = "joining"
	// ServerRevoked: its key was revoked; it stays out until it joins
	// again with a new token. Its environments stay.
	ServerRevoked ServerStatus = "revoked"
)

// ServerLink is an environment's server link as its members see it.
type ServerLink struct {
	Status   ServerStatus `json:"status" enum:"online,offline,incompatible,joining,revoked"`
	Updating bool         `json:"updating,omitempty" doc:"The control plane is updating the server"`
}
