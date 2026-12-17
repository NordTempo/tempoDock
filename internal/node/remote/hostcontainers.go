package remote

import (
	"context"
	"time"

	"github.com/NordTempo/tempoDock/internal/node"
)

// AllContainersProtocol is the first node protocol that serves
// all-containers.
const AllContainersProtocol = 45

// ControlContainerProtocol is the first node protocol that serves
// control-container and foreign-logs.
const ControlContainerProtocol = 46

type controlContainerRequest struct {
	ID        string `json:"id"`
	Action    string `json:"action"`
	TimeoutMS int64  `json:"timeout_ms,omitempty"`
}

type wireHostContainer struct {
	ID        string               `json:"id"`
	Name      string               `json:"name"`
	Image     string               `json:"image"`
	State     string               `json:"state"`
	Status    string               `json:"status,omitempty"`
	CreatedMS int64                `json:"created_ms,omitempty"`
	Ports     capped[wireHostPort] `json:"ports,omitempty"`
	Managed   bool                 `json:"managed,omitempty"`
	Labels    wireLabels           `json:"labels"`
	Role      string               `json:"role,omitempty"`
}

type wireHostPort struct {
	IP      string `json:"ip,omitempty"`
	Public  uint16 `json:"public"`
	Private uint16 `json:"private"`
	Proto   string `json:"proto"`
}

type allContainersResult struct {
	Containers capped[wireHostContainer] `json:"containers"`
}

// AllContainers implements node.Host on a remote server.
func (c *Client) AllContainers(ctx context.Context) ([]node.HostContainer, error) {
	if err := c.needProtocol(ctx, AllContainersProtocol, "list every container on it"); err != nil {
		return nil, err
	}
	r, err := unaryCall[allContainersResult](ctx, c, opAllContainers, empty{})
	if err != nil {
		return nil, err
	}
	out := make([]node.HostContainer, len(r.Containers))
	for i, w := range r.Containers {
		hc := node.HostContainer{
			ID: w.ID, Name: w.Name, Image: w.Image, State: w.State, Status: w.Status,
			Managed: w.Managed, Labels: w.Labels.node(), Role: w.Role,
		}
		if w.CreatedMS > 0 {
			hc.Created = time.UnixMilli(w.CreatedMS).UTC()
		}
		for _, p := range w.Ports {
			hc.Ports = append(hc.Ports, node.HostPort{IP: p.IP, Public: p.Public, Private: p.Private, Proto: p.Proto})
		}
		out[i] = hc
	}
	return out, nil
}

func serveAllContainers(rt node.Runtime) func(context.Context, empty) (allContainersResult, error) {
	return func(ctx context.Context, _ empty) (allContainersResult, error) {
		cs, err := rt.AllContainers(ctx)
		out := allContainersResult{Containers: make(capped[wireHostContainer], len(cs))}
		for i, c := range cs {
			w := wireHostContainer{
				ID: c.ID, Name: c.Name, Image: c.Image, State: c.State, Status: c.Status,
				Managed: c.Managed, Labels: toWireLabels(c.Labels), Role: c.Role,
			}
			if !c.Created.IsZero() {
				w.CreatedMS = c.Created.UnixMilli()
			}
			for _, p := range c.Ports {
				w.Ports = append(w.Ports, wireHostPort{IP: p.IP, Public: p.Public, Private: p.Private, Proto: p.Proto})
			}
			out.Containers[i] = w
		}
		return out, err
	}
}

// ControlContainer implements node.Host on a remote server.
func (c *Client) ControlContainer(ctx context.Context, req node.ContainerControl) error {
	if err := c.needProtocol(ctx, ControlContainerProtocol, "start, stop or remove containers Dock doesn't manage"); err != nil {
		return err
	}
	_, err := callWithLogs[empty](ctx, c, opControlContainer, req.Timeout+c.hub.callTimeout(), controlContainerRequest{ID: req.ID, Action: string(req.Action), TimeoutMS: req.Timeout.Milliseconds()}, nil, nil)
	return err
}

// ForeignLogs implements node.Host on a remote server.
func (c *Client) ForeignLogs(ctx context.Context, id string, opts node.LogOptions) (<-chan node.LogLine, error) {
	if err := c.needProtocol(ctx, ControlContainerProtocol, "show the logs of containers Dock doesn't manage"); err != nil {
		return nil, err
	}
	s, err := c.session(ctx)
	if err != nil {
		return nil, err
	}
	return streamOn(ctx, s, opForeignLogs, logsRequest{ID: id, Follow: opts.Follow, Tail: opts.Tail, Since: opts.Since}, wireLogLine.node)
}

func serveControlContainer(rt node.Runtime) func(context.Context, controlContainerRequest) (empty, error) {
	return func(ctx context.Context, a controlContainerRequest) (empty, error) {
		return empty{}, rt.ControlContainer(ctx, node.ContainerControl{ID: a.ID, Action: node.ContainerAction(a.Action), Timeout: ms(a.TimeoutMS)})
	}
}
