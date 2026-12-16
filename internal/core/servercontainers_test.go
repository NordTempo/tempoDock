package core

import (
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/node"
)

func TestServerContainers(t *testing.T) {
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	h.deploy(web, "nginx:1")
	started := time.Now().Add(-time.Hour)
	h.rt.AddOtherContainers(
		node.HostContainer{ID: "o1", Name: "plex", Image: "plex", State: "running", Created: started},
		node.HostContainer{ID: "o2", Name: "watchtower", Image: "watchtower", State: "exited"},
		node.HostContainer{ID: "o3", Name: "dock-registry", Image: "registry:3", State: "running", Created: started},
		node.HostContainer{ID: "o4", Name: "dock-buildkit", State: "running", Managed: true, Role: node.RoleBuildKit, Labels: node.Labels{ControlPlane: h.c.install}, Created: started},
		node.HostContainer{ID: "o5", Name: "their-web", State: "running", Managed: true, Labels: node.Labels{ControlPlane: "another", Service: "1"}, Created: started},
	)
	srv := h.c.localName()
	if _, err := h.c.ServerContainers(h.ctx, Actor{Kind: "token", OrgID: 1, Name: "ops", Scope: apitypes.ScopeAdmin}, srv); CodeOf(err) != apitypes.CodeForbidden {
		t.Fatalf("an org admin listed a server's containers: %v", err)
	}
	l, err := h.c.ServerContainers(h.ctx, testSystem, srv)
	if err != nil {
		t.Fatal(err)
	}
	type row struct {
		name  string
		owner apitypes.ContainerOwner
		what  string
	}
	var got []row
	for _, c := range l.Containers {
		what := c.Role
		if c.Service != "" {
			what = c.Project + "/" + c.Environment + "/" + c.Service
		}
		got = append(got, row{c.Name, c.Owner, what})
		if (c.State == "running") != (c.Usage != nil) || c.Usage != nil && c.Usage.CPUPercent <= 0 {
			t.Errorf("%s (%s) has usage %+v", c.Name, c.State, c.Usage)
		}
	}
	want := []row{
		{l.Containers[0].Name, apitypes.OwnerService, "shop/production/web"},
		{"dock-buildkit", apitypes.OwnerDock, "BuildKit"},
		{"dock-registry", apitypes.OwnerDock, "registry"},
		{"their-web", apitypes.OwnerAnotherInstall, ""},
		{"plex", apitypes.OwnerNone, ""},
		{"watchtower", apitypes.OwnerNone, ""},
	}
	if len(got) != len(want) {
		t.Fatalf("containers = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("container %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}
