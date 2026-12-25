package fake

import (
	"context"
	"maps"
	"slices"

	"github.com/NordTempo/tempoDock/internal/node"
)

// ReleaseContainers implements node.Containers.
func (r *Runtime) ReleaseContainers(_ context.Context, want node.Labels) ([]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, cid := range slices.Sorted(maps.Keys(r.containers)) {
		if l := r.containers[cid].Labels; l.Release == want.Release && l.Matches(want) {
			out = append(out, cid)
		}
	}
	return out, nil
}

// ServiceContainers implements node.Containers.
func (r *Runtime) ServiceContainers(_ context.Context, want node.Labels) ([]node.Container, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []node.Container
	for _, cid := range slices.Sorted(maps.Keys(r.containers)) {
		if c := r.containers[cid]; c.Labels.Service == want.Service && c.Labels.Matches(want) {
			out = append(out, *c)
		}
	}
	return out, nil
}
