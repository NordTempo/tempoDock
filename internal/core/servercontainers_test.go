package core

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/node"
)

func TestServerContainers(t *testing.T) {
	t.Parallel()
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

func TestInventoryKeepsTheNewerSample(t *testing.T) {
	t.Parallel()
	var s inventoryState
	t0 := time.Now()
	s.keep(1, []node.ContainerStats{{ID: "x", Time: t0.Add(time.Second), CPUUsec: 2}}, 0)
	s.keep(1, []node.ContainerStats{{ID: "x", Time: t0, CPUUsec: 1}, {ID: "y", Time: t0}}, 0)
	if got := s.prev(1); got["x"].CPUUsec != 2 || len(got) != 2 {
		t.Fatalf("after an older read = %+v, want x's newer sample and y", got)
	}
	s.forget(1)
	s.keep(1, []node.ContainerStats{{ID: "x", Time: t0.Add(2 * time.Second)}}, 0)
	if got := s.prev(1); len(got) != 0 {
		t.Fatalf("a read that overlapped forgetting kept %+v", got)
	}
}

// Containers Dock doesn't manage are acted on by a person who may open a
// root shell, on a server whose shell is on, never on Dock's own; each
// action is audited, and a change needs a recent sign-in.
func TestControlServerContainer(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	h.deploy(web, "nginx:1")
	h.rt.AddOtherContainers(
		node.HostContainer{ID: "o1", Name: "plex", Image: "plex", State: "running"},
		node.HostContainer{ID: "o2", Name: "dock-registry", Image: "registry:3", State: "running"},
		node.HostContainer{ID: "o3", Name: "looper", Image: "looper", State: "restarting"},
	)
	console := operatorSession(t, h)
	srv := h.c.localName()
	if l, err := h.c.ServerContainers(h.ctx, console.a, srv); err != nil || l.Actions || l.ActionsBlocked == "" {
		t.Fatalf("with the shell off the list offers actions: %+v, %v", l, err)
	}
	if err := h.c.ControlServerContainer(h.ctx, console.a, srv, "plex", node.ContainerStop); CodeOf(err) != apitypes.CodeConflict {
		t.Fatalf("stopped with the shell off: %v", err)
	}
	h.shellServer()
	if l, err := h.c.ServerContainers(h.ctx, console.a, srv); err != nil || !l.Actions {
		t.Fatalf("with the shell on the list offers no actions: %+v, %v", l, err)
	}
	if err := h.c.ControlServerContainer(h.ctx, testSystem, srv, "plex", node.ContainerStop); CodeOf(err) != apitypes.CodeForbidden {
		t.Fatalf("the system stopped a container: %v", err)
	}
	if err := h.c.ControlServerContainer(h.ctx, age(t, h, console).a, srv, "plex", node.ContainerStop); CodeOf(err) != apitypes.CodeReauthRequired {
		t.Fatalf("a sign-in not confirmed recently: %v", err)
	}
	for _, name := range []string{"plex", "looper"} {
		if err := h.c.ControlServerContainer(h.ctx, console.a, srv, name, node.ContainerRemove); CodeOf(err) != apitypes.CodeConflict {
			t.Fatalf("removed %s, not stopped: %v", name, err)
		}
	}
	_, webID := h.activeContainer(web)
	for _, name := range []string{"dock-registry", webID} {
		if err := h.c.ControlServerContainer(h.ctx, console.a, srv, name, node.ContainerStop); CodeOf(err) != apitypes.CodeConflict {
			t.Errorf("stopped %s: %v", name, err)
		}
	}
	for _, act := range []node.ContainerAction{node.ContainerStop, node.ContainerRemove} {
		if err := h.c.ControlServerContainer(h.ctx, console.a, srv, "plex", act); err != nil {
			t.Fatalf("%s: %v", act, err)
		}
	}
	if !slices.Contains(h.rt.Ops(), "remove container o1") {
		t.Fatalf("node ops %v", h.rt.Ops())
	}
	evs := h.platformAudit("server.container.stop")
	if len(evs) != 1 || evs[0].Summary != "stopped container plex (plex) on server "+srv {
		t.Fatalf("audit = %+v", evs)
	}
}

func TestServerContainerLogs(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.rt.AddOtherContainers(node.HostContainer{ID: "o1", Name: "plex", Image: "plex", State: "running"})
	console := operatorSession(t, h)
	srv := h.shellServer()
	stream, err := h.c.ServerContainerLogs(h.ctx, age(t, h, console).a, srv, "plex", LogQuery{})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	if err := stream(h.ctx, func() {}, func(ls ...apitypes.LogLine) error {
		for _, l := range ls {
			got = append(got, l.Text)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []string{"starting plex", "listening", "ready"}) || len(h.platformAudit("server.container.logs")) != 1 {
		t.Fatalf("logs = %q", got)
	}
}

// Following a container's logs ends when its server's shell is turned
// off, and doesn't start if it went off after the stream was asked for.
func TestServerContainerLogsEndWithTheShell(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.rt.AddOtherContainers(node.HostContainer{ID: "o1", Name: "plex", Image: "plex", State: "running"})
	console := operatorSession(t, h)
	srv := h.shellServer()
	stream, err := h.c.ServerContainerLogs(h.ctx, console.a, srv, "plex", LogQuery{Follow: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.UpdateServer(h.ctx, testSystem, srv, apitypes.UpdateServerRequest{Shell: new(false)}); err != nil {
		t.Fatal(err)
	}
	if err := stream(h.ctx, func() { t.Error("opened with the shell turned off after it was asked for") }, func(...apitypes.LogLine) error { return nil }); CodeOf(err) != apitypes.CodeConflict {
		t.Fatalf("a stream asked for before the shell went off = %v", err)
	}
	h.shellServer()
	stream, err = h.c.ServerContainerLogs(h.ctx, console.a, srv, "plex", LogQuery{Follow: true})
	if err != nil {
		t.Fatal(err)
	}
	ready := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- stream(h.ctx, func() { close(ready) }, func(...apitypes.LogLine) error { return nil })
	}()
	<-ready
	if _, err := h.c.UpdateServer(h.ctx, testSystem, srv, apitypes.UpdateServerRequest{Shell: new(false)}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, errHostShellOff) {
			t.Fatalf("stream ended with %v, want errHostShellOff", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the logs kept following with the shell off")
	}
}

func TestFindContainer(t *testing.T) {
	t.Parallel()
	all := []node.HostContainer{
		{ID: "aaaaaaaaaaaa1111", Name: "one"},
		{ID: "aaaaaaaaaaaa2222", Name: "aaaaaaaaaaaa1111"},
	}
	for ref, want := range map[string]string{"aaaaaaaaaaaa1111": "one", "aaaaaaaaaaaa2": "aaaaaaaaaaaa1111", "one": "one"} {
		if h, err := findContainer("s", all, ref); err != nil || h.Name != want {
			t.Errorf("%q found %q, %v; want %q", ref, h.Name, err, want)
		}
	}
	if _, err := findContainer("s", all, "aaaaaaaaaaaa"); CodeOf(err) != apitypes.CodeValidation {
		t.Errorf("an ambiguous prefix = %v", err)
	}
}

func TestServerContainersLive(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.rt.AddOtherContainers(node.HostContainer{ID: "o1", Name: "plex", State: "exited"})
	stream, err := h.c.ServerContainersLive(h.ctx, testSystem, h.c.localName())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(h.ctx)
	defer cancel()
	var got []apitypes.ServerContainers
	err = stream(ctx, func() {}, func(ls ...apitypes.ServerContainers) error {
		got = append(got, ls...)
		cancel()
		return nil
	})
	if err != nil || len(got) != 1 || len(got[0].Containers) != 1 || got[0].Containers[0].Name != "plex" {
		t.Fatalf("live = %+v, %v", got, err)
	}
}
