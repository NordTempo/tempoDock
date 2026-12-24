package remote

import (
	"context"

	"github.com/NordTempo/tempoDock/internal/node"
)

// JoinNetworksProtocol is the first node protocol that serves
// join-networks.
const JoinNetworksProtocol = 49

type joinNetworksRequest struct {
	Container string        `json:"container"`
	Joins     []networkJoin `json:"joins,omitempty"`
}

type networkJoin struct {
	Network string   `json:"network"`
	Aliases []string `json:"aliases,omitempty"`
}

// JoinNetworks implements node.Containers.
func (c *Client) JoinNetworks(ctx context.Context, id string, joins []node.NetworkJoin) error {
	if err := c.needProtocol(ctx, JoinNetworksProtocol, "connect projects to a shared database"); err != nil {
		return err
	}
	req := joinNetworksRequest{Container: id, Joins: make([]networkJoin, len(joins))}
	for i, j := range joins {
		req.Joins[i] = networkJoin(j)
	}
	_, err := unaryCall[empty](ctx, c, opJoinNetworks, req)
	return err
}

func (r joinNetworksRequest) node() []node.NetworkJoin {
	out := make([]node.NetworkJoin, len(r.Joins))
	for i, j := range r.Joins {
		out[i] = node.NetworkJoin(j)
	}
	return out
}
