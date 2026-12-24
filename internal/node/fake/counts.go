package fake

import (
	"context"

	"github.com/NordTempo/tempoDock/internal/node"
)

// AddTraffic queues what the next DrainTraffic returns.
func (r *Runtime) AddTraffic(t ...node.HostTraffic) {
	r.mu.Lock()
	r.traffic = append(r.traffic, t...)
	r.mu.Unlock()
}

// DrainTraffic implements node.Traffic: what AddTraffic queued since the
// last call.
func (r *Runtime) DrainTraffic(context.Context) ([]node.HostTraffic, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	t := r.traffic
	r.traffic = nil
	return t, nil
}

// AddOutgoing queues what the next DrainOutgoing returns.
func (r *Runtime) AddOutgoing(o ...node.ReleaseOutgoing) {
	r.mu.Lock()
	r.outgoing = append(r.outgoing, o...)
	r.mu.Unlock()
}

// DrainOutgoing implements node.Outgoing: what AddOutgoing queued since
// the last call.
func (r *Runtime) DrainOutgoing(context.Context) ([]node.ReleaseOutgoing, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	o := r.outgoing
	r.outgoing = nil
	return o, nil
}
