// Package scope is what a service is to the packages that work on one:
// its row with its environment's and project's, and the names and labels
// its containers, volumes and network have in Docker. It is pure: core
// finds the rows and authorizes the caller before it hands one out.
package scope

import (
	"fmt"
	"strconv"

	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Env is an environment with its project.
type Env struct {
	Project store.Project
	Env     store.Environment
}

// String is the environment as people write it: project/environment.
func (e Env) String() string { return e.Project.Name + "/" + e.Env.Name }

// Network is the Docker network the environment's containers share.
func (e Env) Network() string {
	if e.Env.Network != "" {
		return e.Env.Network
	}
	return fmt.Sprintf("dock_p%d_e%d", e.Project.ID, e.Env.ID)
}

// Service is a service with its environment and project.
type Service struct {
	Project store.Project
	Env     store.Environment
	Svc     store.Service
}

// String is the service as people write it: project/environment/service.
func (s Service) String() string { return s.Project.Name + "/" + s.Env.Name + "/" + s.Svc.Name }

// Flags name the service to the dock CLI.
func (s Service) Flags() string {
	return "-p " + s.Project.Name + " -e " + s.Env.Name + " -s " + s.Svc.Name
}

// Network is the Docker network of the service's environment.
func (s Service) Network() string { return Env{s.Project, s.Env}.Network() }

// DockerName names something of the service's in Docker, unique on a
// server: a volume by its own name, a job by what it does.
func (s Service) DockerName(part string) string {
	return fmt.Sprintf("dock_p%d_e%d_s%d_%s", s.Project.ID, s.Env.ID, s.Svc.ID, part)
}

// Container is the name of the container of release number.
func (s Service) Container(number int64) string {
	return s.DockerName("r" + strconv.FormatInt(number, 10))
}

// BuildTag is the image tag Dock builds release number as.
func (s Service) BuildTag(number int64) string {
	return fmt.Sprintf("%s%d_e%d_s%d:%d", node.BuildTagPrefix, s.Project.ID, s.Env.ID, s.Svc.ID, number)
}

// Labels mark what belongs to the service on a server of install, and to
// its release releaseID unless that is 0.
func (s Service) Labels(install string, releaseID int64) node.Labels {
	l := node.Labels{
		ControlPlane: install,
		Project:      strconv.FormatInt(s.Project.ID, 10),
		Environment:  strconv.FormatInt(s.Env.ID, 10),
		Service:      strconv.FormatInt(s.Svc.ID, 10),
	}
	if releaseID != 0 {
		l.Release = strconv.FormatInt(releaseID, 10)
	}
	return l
}
