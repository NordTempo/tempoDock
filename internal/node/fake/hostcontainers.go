package fake

import (
	"context"
	"errors"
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

// AddDemoContainers puts a few containers someone started by hand on the
// fake server, as `dock serve` with DOCK_FAKE_RUNTIME=1 shows them.
func (r *Runtime) AddDemoContainers() {
	up := time.Now().Add(-12 * 24 * time.Hour)
	r.AddOtherContainers(
		node.HostContainer{ID: "demo-plex", Name: "plex", Image: "linuxserver/plex:latest", State: "running", Status: "Up 12 days", Created: up,
			Ports: []node.HostPort{{Public: 32400, Private: 32400, Proto: "tcp"}}},
		node.HostContainer{ID: "demo-pihole", Name: "pihole", Image: "pihole/pihole:2025.11", State: "running", Status: "Up 12 days (healthy)", Created: up,
			Ports: []node.HostPort{{Public: 53, Private: 53, Proto: "udp"}, {Public: 8081, Private: 80, Proto: "tcp"}}},
		node.HostContainer{ID: "demo-watchtower", Name: "watchtower", Image: "containrrr/watchtower", State: "exited", Status: "Exited (0) 3 weeks ago", Created: up},
		node.HostContainer{ID: "demo-old-nginx", Name: "old-nginx", Image: "nginx:1.25", State: "created", Status: "Created", Created: up},
	)
}

// otherContainer is a container AddOtherContainers added; cpu is its CPU
// time so far, which every sample moves on by 5ms.
type otherContainer struct {
	node.HostContainer
	cpu uint64
}

// AllContainers implements node.Host: the managed containers, then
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

// ControlContainer implements node.Host for what
// AddOtherContainers added, recorded as "<action> container <id>".
func (r *Runtime) ControlContainer(_ context.Context, req node.ContainerControl) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	o, ok := r.others[req.ID]
	if !ok {
		return fmt.Errorf("container %s: %w", req.ID, node.ErrNotFound)
	}
	switch req.Action {
	case node.ContainerStart, node.ContainerRestart:
		o.State, o.Status = string(node.StateRunning), "Up 1 second"
	case node.ContainerStop:
		o.State, o.Status = string(node.StateExited), "Exited (0) 1 second ago"
	case node.ContainerRemove:
		if o.State == string(node.StateRunning) {
			return errors.New("container " + o.Name + " is running; stop it first")
		}
		delete(r.others, req.ID)
	default:
		return fmt.Errorf("unknown container action %q", req.Action)
	}
	r.op("%s container %s", req.Action, req.ID)
	return nil
}

// ForeignLogs implements node.Host: three lines for a container
// AddOtherContainers added; following, the stream then stays open until
// ctx ends.
func (r *Runtime) ForeignLogs(ctx context.Context, id string, opts node.LogOptions) (<-chan node.LogLine, error) {
	r.mu.Lock()
	o, ok := r.others[id]
	r.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("container %s: %w", id, node.ErrNotFound)
	}
	ch := make(chan node.LogLine, 3)
	now := time.Now()
	for i, text := range []string{"starting " + o.Name, "listening", "ready"} {
		ch <- node.LogLine{Time: now.Add(time.Duration(i-3) * time.Second), Stream: "stdout", Text: text}
	}
	if !opts.Follow {
		close(ch)
		return ch, nil
	}
	go func() {
		<-ctx.Done()
		close(ch)
	}()
	return ch, nil
}
