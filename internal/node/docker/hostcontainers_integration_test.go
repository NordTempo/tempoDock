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
	if texts := foreignLines(t, e, id, "hello"); !slices.Contains(texts, "hello") {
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

	tty, err := e.cli.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name:   e.name("tty"),
		Config: &container.Config{Image: shellImage, Tty: true, Cmd: []string{"sh", "-c", "echo hello from a tty; exec sleep 60"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = e.cli.ContainerRemove(ctx, tty.ID, client.ContainerRemoveOptions{Force: true}) })
	if err := e.ControlContainer(ctx, node.ContainerControl{ID: tty.ID, Action: node.ContainerStart}); err != nil {
		t.Fatal(err)
	}
	if got := foreignLines(t, e, tty.ID, "hello from a tty"); !slices.Contains(got, "hello from a tty") {
		t.Fatalf("a TTY container's logs = %q", got)
	}

	app := e.start(node.ContainerSpec{Name: e.name("app"), Image: shellImage, Cmd: "sleep 60", Labels: node.Labels{Service: "1"}})
	if err := e.ControlContainer(ctx, node.ContainerControl{ID: app.ID, Action: node.ContainerStop}); !errors.Is(err, node.ErrNotFound) {
		t.Fatalf("stopping a managed container = %v, want ErrNotFound", err)
	}
	if _, err := e.ForeignLogs(ctx, app.ID, node.LogOptions{}); !errors.Is(err, node.ErrNotFound) {
		t.Fatalf("a managed container's logs = %v, want ErrNotFound", err)
	}
}

// foreignLines reads a container's logs until want shows up, for up to
// 10 seconds.
func foreignLines(t *testing.T, e *testEnv, id, want string) []string {
	t.Helper()
	var texts []string
	for deadline := time.Now().Add(10 * time.Second); !slices.Contains(texts, want) && time.Now().Before(deadline); {
		lines, err := e.ForeignLogs(t.Context(), id, node.LogOptions{})
		if err != nil {
			t.Fatal(err)
		}
		texts = texts[:0]
		for l := range lines {
			texts = append(texts, l.Text)
		}
	}
	return texts
}
