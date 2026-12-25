package docker

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/sorted"
)

// AllContainers implements node.Host: every container on the
// host, from one list call.
func (r *Runtime) AllContainers(ctx context.Context) ([]node.HostContainer, error) {
	res, err := r.cli.ContainerList(ctx, client.ContainerListOptions{All: true})
	if err != nil {
		return nil, fmt.Errorf("list containers: %w", err)
	}
	out := make([]node.HostContainer, 0, len(res.Items))
	for _, s := range res.Items {
		out = append(out, toHostContainer(s))
	}
	return out, nil
}

func toHostContainer(s container.Summary) node.HostContainer {
	name := s.ID[:min(12, len(s.ID))]
	if len(s.Names) > 0 {
		name = strings.TrimPrefix(s.Names[0], "/")
	}
	return node.HostContainer{
		ID:      s.ID,
		Name:    name,
		Image:   s.Image,
		State:   string(s.State),
		Status:  s.Status,
		Created: time.Unix(s.Created, 0),
		Ports:   hostPorts(s.Ports),
		Managed: isManaged(s.Labels),
		Labels:  node.LabelsFrom(s.Labels),
		Role:    s.Labels[node.LabelRole],
	}
}

// hostPorts keeps published ports, once each: Docker lists a port bound
// on every address twice, for 0.0.0.0 and ::.
func hostPorts(ps []container.PortSummary) []node.HostPort {
	var out []node.HostPort
	for _, p := range ps {
		if p.PublicPort == 0 {
			continue
		}
		hp := node.HostPort{Public: p.PublicPort, Private: p.PrivatePort, Proto: p.Type}
		if p.IP.IsValid() && !p.IP.IsUnspecified() {
			hp.IP = p.IP.String()
		}
		if !slices.Contains(out, hp) {
			out = append(out, hp)
		}
	}
	sorted.By(out, func(a, b node.HostPort) int {
		return cmp.Or(cmp.Compare(a.Public, b.Public), cmp.Compare(a.Proto, b.Proto), cmp.Compare(a.IP, b.IP))
	})
	return out
}

// ControlContainer implements node.Host.
func (r *Runtime) ControlContainer(ctx context.Context, req node.ContainerControl) error {
	name, _, err := r.foreign(ctx, req.ID)
	if err != nil {
		return err
	}
	secs := int(math.Ceil(max(req.Timeout, 0).Seconds()))
	switch req.Action {
	case node.ContainerStart:
		_, err = r.cli.ContainerStart(ctx, req.ID, client.ContainerStartOptions{})
	case node.ContainerStop:
		_, err = r.cli.ContainerStop(ctx, req.ID, client.ContainerStopOptions{Timeout: &secs})
	case node.ContainerRestart:
		_, err = r.cli.ContainerRestart(ctx, req.ID, client.ContainerRestartOptions{Timeout: &secs})
	case node.ContainerRemove:
		_, err = r.cli.ContainerRemove(ctx, req.ID, client.ContainerRemoveOptions{})
		if cerrdefs.IsConflict(err) {
			return fmt.Errorf("container %s can't be removed while it runs, restarts or is paused; stop it first", name)
		}
	default:
		return fmt.Errorf("unknown container action %q", req.Action)
	}
	if err != nil {
		return fmt.Errorf("%s container %s: %w", req.Action, name, err)
	}
	return nil
}

// ForeignLogs implements node.Host.
func (r *Runtime) ForeignLogs(ctx context.Context, id string, opts node.LogOptions) (<-chan node.LogLine, error) {
	_, tty, err := r.foreign(ctx, id)
	if err != nil {
		return nil, err
	}
	return r.streamLogs(ctx, id, opts, tty)
}

// foreign returns the name of a container Dock doesn't manage and
// whether it has a TTY, or ErrNotFound (wrapped) for one Dock manages or
// one that isn't there.
func (r *Runtime) foreign(ctx context.Context, id string) (name string, tty bool, err error) {
	res, err := r.cli.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	if cerrdefs.IsNotFound(err) {
		return "", false, notFound("container", id)
	}
	if err != nil {
		return "", false, fmt.Errorf("inspect container %s: %w", id, err)
	}
	name = strings.TrimPrefix(res.Container.Name, "/")
	var labels map[string]string
	if cfg := res.Container.Config; cfg != nil {
		labels, tty = cfg.Labels, cfg.Tty
	}
	if isManaged(labels) || name == registryContainer {
		return "", false, fmt.Errorf("container %s is Dock's, not one to manage from here: %w", name, node.ErrNotFound)
	}
	return name, tty, nil
}
