package docker

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"github.com/NordTempo/tempoDock/internal/node"
)

// AllContainers implements node.Containers: every container on the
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
	slices.SortFunc(out, func(a, b node.HostPort) int {
		return cmp.Or(cmp.Compare(a.Public, b.Public), cmp.Compare(a.Proto, b.Proto), cmp.Compare(a.IP, b.IP))
	})
	return out
}
