package fake

import (
	"time"

	"github.com/NordTempo/tempoDock/internal/node"
)

// Emit sends a container event to all Events subscribers and applies it to
// the container's state (die → exited, start → running, oom → OOMKilled,
// health_status → Health). One with a Time before the container's start is
// from an earlier run and leaves its state alone.
func (r *Runtime) Emit(ev node.ContainerEvent) {
	r.mu.Lock()
	if c, ok := r.containers[ev.ContainerID]; ok {
		ev.Labels = c.Labels
		action := ev.Action
		if !ev.Time.IsZero() && ev.Time.Before(c.StartedAt) {
			action = ""
		}
		switch action {
		case "die":
			c.State, c.ExitCode = node.StateExited, ev.ExitCode
		case "start":
			c.State = node.StateRunning
		case "restart":
			c.State = node.StateRunning
			c.RestartCount++
		case "oom":
			c.OOMKilled = true
		case "health_status":
			c.Health = ev.Health
		}
		r.runningLocked()
	}
	r.notifyLocked()
	r.sendLocked(ev)
	r.mu.Unlock()
}

func (r *Runtime) sendLocked(ev node.ContainerEvent) {
	if ev.Time.IsZero() {
		ev.Time = time.Now()
	}
	for _, ch := range r.subs {
		select {
		case ch <- ev:
		default:
		}
	}
}
