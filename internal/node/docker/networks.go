package docker

import (
	"context"
	"fmt"
	"slices"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"

	"github.com/NordTempo/tempoDock/internal/node"
)

// JoinNetworks implements node.Containers.
func (r *Runtime) JoinNetworks(ctx context.Context, id string, joins []node.NetworkJoin) error {
	c, err := r.inspect(ctx, id)
	if err != nil {
		return err
	}
	own := node.LabelsFrom(c.Config.Labels)
	r.netMu.Lock()
	defer r.netMu.Unlock()

	want := make(map[string][]string, len(joins))
	for _, j := range joins {
		want[j.Network] = j.Aliases
	}
	var have map[string]*network.EndpointSettings
	if c.NetworkSettings != nil {
		have = c.NetworkSettings.Networks
	}
	for name, ep := range have {
		res, err := r.cli.NetworkInspect(ctx, name, client.NetworkInspectOptions{})
		if err != nil {
			return fmt.Errorf("inspect network %s: %w", name, err)
		}
		if !isManaged(res.Network.Labels) || node.LabelsFrom(res.Network.Labels).Environment == own.Environment {
			delete(want, name)
			continue
		}
		if aliases, ok := want[name]; ok && ep != nil && sameAliases(ep.Aliases, aliases, c.ID) {
			delete(want, name)
			continue
		}
		if _, err := r.cli.NetworkDisconnect(ctx, name, client.NetworkDisconnectOptions{Container: c.ID, Force: true}); err != nil && !cerrdefs.IsNotFound(err) {
			return fmt.Errorf("leave network %s: %w", name, err)
		}
	}
	for name, aliases := range want {
		res, err := r.cli.NetworkInspect(ctx, name, client.NetworkInspectOptions{})
		if cerrdefs.IsNotFound(err) {
			return notFound("network", name)
		}
		if err != nil {
			return fmt.Errorf("inspect network %s: %w", name, err)
		}
		if theirs := node.LabelsFrom(res.Network.Labels); !isManaged(res.Network.Labels) || theirs.ControlPlane != own.ControlPlane {
			return fmt.Errorf("network %q is not managed by this platform", name)
		}
		if _, err := r.cli.NetworkConnect(ctx, name, client.NetworkConnectOptions{
			Container: c.ID,
			// Below the environment's own network, which stays the way out.
			EndpointConfig: &network.EndpointSettings{Aliases: aliases, GwPriority: -1},
		}); err != nil {
			return fmt.Errorf("join network %s: %w", name, err)
		}
	}
	return nil
}

// sameAliases compares an endpoint's aliases with want; older Dockers add
// the container's short ID to them.
func sameAliases(have, want []string, id string) bool {
	have = slices.DeleteFunc(slices.Clone(have), func(a string) bool { return a == id[:min(12, len(id))] })
	want = slices.Clone(want)
	slices.Sort(have)
	slices.Sort(want)
	return slices.Equal(have, want)
}
