package remote

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/NordTempo/tempoDock/internal/node"
)

// TestServiceContainers: a node looks up one service's containers itself;
// one before ServiceContainersProtocol lists all, with the same outcome.
func TestServiceContainers(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	service := node.Labels{ControlPlane: "cp1", Project: "1", Environment: "2", Service: "3"}
	add := func(id string, change func(*node.Labels)) {
		l := service
		l.Release = "7"
		change(&l)
		h.rt.AddContainer(node.Container{ID: id, Name: id, Labels: l, State: node.StateRunning})
	}
	add("a-mine", func(*node.Labels) {})
	add("b-legacy", func(l *node.Labels) { l.ControlPlane = "" })
	add("c-next", func(l *node.Labels) { l.Release = "8" })
	add("d-foreign", func(l *node.Labels) { l.ControlPlane = "cp2" })
	add("e-other", func(l *node.Labels) { l.Service = "4" })
	check := func(what string) {
		t.Helper()
		release := service
		release.Release = "7"
		for _, tc := range []struct {
			want node.Labels
			ids  []string
		}{{service, []string{"a-mine", "b-legacy", "c-next"}}, {release, []string{"a-mine", "b-legacy"}}} {
			cs, err := h.client.ServiceContainers(ctx, tc.want)
			var ids []string
			for _, c := range cs {
				ids = append(ids, c.ID)
			}
			if err != nil || !slices.Equal(ids, tc.ids) {
				t.Errorf("%s: containers of %+v = %v, %v; want %v", what, tc.want, ids, err, tc.ids)
			}
		}
	}
	check("current node")
	h.stopNode()
	if _, err := h.client.ServiceContainers(ctx, service); !errors.Is(err, ErrOffline) {
		t.Errorf("offline node: %v, want ErrOffline", err)
	}
	h.startNode(func(n *Node) { n.protocol = ServiceContainersProtocol - 1 })
	waitFor(t, "the older node", func() bool {
		return h.hub.State(h.id).Hello.Protocol == ServiceContainersProtocol-1 && h.client.Online()
	})
	check("older node")
}
