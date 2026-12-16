package apitypes

import "time"

// ContainerOwner says whose a container on a server is (ADR
// 2026-12-16-server-containers).
type ContainerOwner string

const (
	// OwnerService is a service's container (or its sidecar) on this
	// control plane.
	OwnerService ContainerOwner = "service"
	// OwnerDock is Dock's own: BuildKit, the registry, the analytics
	// store, jobs and the like.
	OwnerDock ContainerOwner = "dock"
	// OwnerAnotherInstall is a container another Dock install manages on
	// the same Docker host. It is left alone.
	OwnerAnotherInstall ContainerOwner = "another_install"
	// OwnerNone is a container Dock doesn't manage.
	OwnerNone ContainerOwner = "none"
)

// ServerContainers is every container on a server, Dock's and every
// other (GET /servers/{server}/containers).
type ServerContainers struct {
	Server string `json:"server"`
	// Containers are services' first, then Dock's own, then the rest, by
	// name within each.
	Containers []ServerContainer `json:"containers"`
	ReadAt     time.Time         `json:"read_at"`
	// Actions says whether the caller may act on containers Dock doesn't
	// manage here (logs, start, stop, restart, remove); ActionsBlocked
	// says why not, when not.
	Actions        bool   `json:"actions"`
	ActionsBlocked string `json:"actions_blocked,omitempty"`
}

// ServerContainer is one container on a server.
type ServerContainer struct {
	// ID is the full container ID; Name is Docker's name for it.
	ID    string `json:"id"`
	Name  string `json:"name"`
	Image string `json:"image"`
	// State is Docker's: created, running, paused, restarting, removing,
	// exited or dead.
	State string `json:"state" example:"running"`
	// Status is Docker's own words for the state and how long it has
	// held.
	Status    string          `json:"status" example:"Up 3 hours (healthy)"`
	CreatedAt time.Time       `json:"created_at"`
	Ports     []ContainerPort `json:"ports"`
	Owner     ContainerOwner  `json:"owner" enum:"service,dock,another_install,none"`
	// Project, Environment and Service name a service's container (Owner
	// service), when the service is still placed on this server.
	Project     string `json:"project,omitempty"`
	Environment string `json:"environment,omitempty"`
	Service     string `json:"service,omitempty"`
	// Role says what one of Dock's own containers is, or "sidecar" for a
	// service's sidecar.
	Role string `json:"role,omitempty" example:"BuildKit"`
	// Usage is a running container's sample. CPU needs two samples: a
	// container first seen in this read has it from a second sample half a
	// second later.
	Usage *ServiceUsage `json:"usage,omitempty"`
}

// ContainerPort is one published port.
type ContainerPort struct {
	// HostIP is the address it is bound to; empty means every address.
	HostIP        string `json:"host_ip,omitempty"`
	HostPort      int    `json:"host_port"`
	ContainerPort int    `json:"container_port"`
	Protocol      string `json:"protocol" example:"tcp"`
}
