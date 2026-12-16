package node

import (
	"context"
	"time"
)

// Host is what reaches past Dock's own containers onto the server itself,
// the one exception to Containers' rule that only LabelManaged resources
// are seen or touched.
type Host interface {
	// HostShell runs a root login shell on the server itself (`dock
	// server shell`), connected to its caller through req.Stream, and
	// returns its exit code once it ended. It runs in a privileged
	// container of req.Image (which needs busybox's nsenter) in the
	// host's namespaces, labeled a job of req.Labels' control plane;
	// removing that container when the shell exits or ctx ends kills
	// everything the session started that systemd doesn't own. Nothing
	// it shows is logged. On a remote server since node protocol 44; an
	// older node's error says to upgrade it.
	HostShell(ctx context.Context, req HostShellRequest) (int, error)

	// AllContainers lists every container on the server, running or
	// not, Dock's and every other (the server page's inventory, ADR
	// 2026-12-16-server-containers). It is one Docker list call and
	// inspects nothing, so it is cheap enough to poll while someone looks;
	// usage comes from Stats.ContainerStats. On a remote server since
	// node protocol 45; an older node's error says to upgrade it.
	AllContainers(ctx context.Context) ([]HostContainer, error)

	// ControlContainer starts, stops, restarts or removes a container Dock
	// doesn't manage: one without LabelManaged that isn't the registry
	// (the server page's actions, ADR 2026-12-16-server-containers).
	// Any other is ErrNotFound (wrapped). Stop and restart wait up to
	// req.Timeout for a graceful exit; remove is never forced (a running
	// container is an error) and never takes volumes. On a remote server
	// since node protocol 46.
	ControlContainer(ctx context.Context, req ContainerControl) error
	// ForeignLogs streams the logs of a container Dock doesn't manage, as
	// Logs does a managed one's. On a remote server since node protocol 46.
	ForeignLogs(ctx context.Context, id string, opts LogOptions) (<-chan LogLine, error)
}

// HostContainer is one container on a server as AllContainers lists it.
type HostContainer struct {
	ID    string
	Name  string
	Image string
	// State is Docker's: created, running, paused, restarting, removing,
	// exited or dead.
	State string
	// Status is Docker's own words for the state and how long it has
	// held: "Up 3 hours (healthy)", "Exited (0) 2 days ago".
	Status  string
	Created time.Time
	// Ports are the published ports, one per host port and protocol.
	Ports []HostPort
	// Managed: the container carries LabelManaged. Labels.ControlPlane
	// says which install's it is; Role is its LabelRole ("" for a
	// service's app container).
	Managed bool
	Labels  Labels
	Role    string
}

// HostPort is one published port of a HostContainer.
type HostPort struct {
	// IP is the host address it is bound to; "" means every address.
	IP      string
	Public  uint16
	Private uint16
	// Proto is tcp, udp or sctp.
	Proto string
}

// ContainerAction is what ControlContainer does to a container.
type ContainerAction string

// Container actions.
const (
	ContainerStart   ContainerAction = "start"
	ContainerStop    ContainerAction = "stop"
	ContainerRestart ContainerAction = "restart"
	ContainerRemove  ContainerAction = "remove"
)

// ContainerControl is one ControlContainer call: the container's full ID
// or name, and how long stop and restart wait before killing it.
type ContainerControl struct {
	ID      string
	Action  ContainerAction
	Timeout time.Duration
}
