package fake

import (
	"context"
	"fmt"
	"slices"

	"github.com/NordTempo/tempoDock/internal/node"
)

// RemoveNetwork implements node.Containers, recorded as "remove network
// <name>".
func (r *Runtime) RemoveNetwork(_ context.Context, name string, labels node.Labels) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	have, ok := r.networks[name]
	if !ok || !have.Matches(labels) {
		return fmt.Errorf("network %s: %w", name, node.ErrNotFound)
	}
	r.op("remove network %s", name)
	delete(r.networks, name)
	return nil
}

// JoinNetworks implements node.Containers, recorded as "join networks
// <container name>". NetworkJoins returns what it set.
func (r *Runtime) JoinNetworks(_ context.Context, id string, joins []node.NetworkJoin) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	c, ok := r.containers[id]
	if !ok {
		return fmt.Errorf("container %s: %w", id, node.ErrNotFound)
	}
	for _, j := range joins {
		if _, ok := r.networks[j.Network]; !ok {
			return fmt.Errorf("network %s: %w", j.Network, node.ErrNotFound)
		}
	}
	if r.joins == nil {
		r.joins = map[string][]node.NetworkJoin{}
	}
	r.op("join networks %s", c.Name)
	r.joins[id] = slices.Clone(joins)
	return nil
}

// NetworkJoins returns the other environments' networks a container is in.
func (r *Runtime) NetworkJoins(id string) []node.NetworkJoin {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.joins[id])
}
