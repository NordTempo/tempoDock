package fake

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/NordTempo/tempoDock/internal/node"
)

// AddOtherContainers puts containers Dock didn't start on the fake
// server: AllContainers lists them after the managed ones, and
// ContainerStats samples the running ones.
func (r *Runtime) AddOtherContainers(cs ...node.HostContainer) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.others == nil {
		r.others = map[string]*otherContainer{}
	}
	for _, c := range cs {
		r.others[c.ID] = &otherContainer{HostContainer: c}
	}
}

// otherContainer is a container AddOtherContainers added; cpu is its CPU
// time so far, which every sample moves on by 5ms.
type otherContainer struct {
	node.HostContainer
	cpu uint64
}

// AllContainers implements node.Containers: the managed containers, then
// what AddOtherContainers added, each sorted by ID.
func (r *Runtime) AllContainers(context.Context) ([]node.HostContainer, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]node.HostContainer, 0, len(r.containers)+len(r.others))
	for _, id := range slices.Sorted(maps.Keys(r.containers)) {
		c := r.containers[id]
		out = append(out, node.HostContainer{
			ID: c.ID, Name: c.Name, Image: c.Image, State: string(c.State), Status: fakeStatus(c),
			Created: c.StartedAt, Managed: true, Labels: c.Labels,
		})
	}
	for _, id := range slices.Sorted(maps.Keys(r.others)) {
		out = append(out, r.others[id].HostContainer)
	}
	return out, nil
}

func fakeStatus(c *node.Container) string {
	if c.State == node.StateRunning {
		return "Up " + time.Since(c.StartedAt).Round(time.Second).String()
	}
	if c.State == node.StateExited {
		return fmt.Sprintf("Exited (%d)", c.ExitCode)
	}
	return string(c.State)
}

// ContainerStats implements node.Stats.
func (r *Runtime) ContainerStats(_ context.Context, ids []string) ([]node.ContainerStats, error) {
	r.statsCalls.Add(1)
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []node.ContainerStats
	now := time.Now()
	for _, id := range ids {
		if o, ok := r.others[id]; ok {
			if o.State == string(node.StateRunning) {
				o.cpu += 5000
				out = append(out, node.ContainerStats{ID: id, Time: now, CPUUsec: o.cpu, Memory: 96 << 20})
			}
			continue
		}
		c, ok := r.containers[id]
		if !ok {
			continue
		}
		if s, ok := r.ctrStats[id]; ok {
			out = append(out, s)
			continue
		}
		if c.State != node.StateRunning {
			continue
		}
		s := node.ContainerStats{
			ID: id, Time: now, CPUUsec: uint64(now.Sub(c.StartedAt).Microseconds() / 4), //nolint:gosec // started in the past
			Memory: 64 << 20, MemoryLimit: uint64(r.specs[id].Resources.MemoryBytes), //nolint:gosec // limits are positive
		}
		out = append(out, s)
	}
	return out, nil
}
