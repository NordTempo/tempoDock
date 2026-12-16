//go:build integration

package docker

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"github.com/NordTempo/tempoDock/internal/node"
)

// A container Dock didn't start can be read, stopped and removed (never
// while it runs); a managed one can't be touched this way.
func TestControlContainer(t *testing.T) {
	e := newEnv(t)
	ctx := ctxTimeout(t, time.Minute)
	created, err := e.cli.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name:   e.name("stray"),
		Config: &container.Config{Image: shellImage, Cmd: []string{"sh", "-c", "echo hello; exec sleep 60"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	id := created.ID
	if err := e.ControlContainer(ctx, node.ContainerControl{ID: id, Action: node.ContainerStart}); err != nil {
		t.Fatal(err)
	}
	var texts []string
	deadline := time.Now().Add(10 * time.Second)
	for !slices.Contains(texts, "hello") && time.Now().Before(deadline) {
		lines, err := e.ForeignLogs(ctx, id, node.LogOptions{})
		if err != nil {
			t.Fatal(err)
		}
		texts = texts[:0]
		for l := range lines {
			texts = append(texts, l.Text)
		}
	}
	if !slices.Contains(texts, "hello") {
		t.Fatalf("logs = %q", texts)
	}
	if err := e.ControlContainer(ctx, node.ContainerControl{ID: id, Action: node.ContainerRemove}); err == nil {
		t.Fatal("removed a running container")
	}
	if err := e.ControlContainer(ctx, node.ContainerControl{ID: id, Action: node.ContainerStop, Timeout: time.Second}); err != nil {
		t.Fatal(err)
	}
	if err := e.ControlContainer(ctx, node.ContainerControl{ID: id, Action: node.ContainerRemove}); err != nil {
		t.Fatal(err)
	}

	app := e.start(node.ContainerSpec{Name: e.name("app"), Image: shellImage, Cmd: "sleep 60", Labels: node.Labels{Service: "1"}})
	if err := e.ControlContainer(ctx, node.ContainerControl{ID: app.ID, Action: node.ContainerStop}); !errors.Is(err, node.ErrNotFound) {
		t.Fatalf("stopping a managed container = %v, want ErrNotFound", err)
	}
	if _, err := e.ForeignLogs(ctx, app.ID, node.LogOptions{}); !errors.Is(err, node.ErrNotFound) {
		t.Fatalf("a managed container's logs = %v, want ErrNotFound", err)
	}
}
