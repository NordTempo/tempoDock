//go:build integration

package docker

import (
	"context"
	"io"
	"slices"
	"testing"
	"time"

	"github.com/moby/moby/client"

	"github.com/NordTempo/tempoDock/internal/node"
)

// A shared database is reached by its name from the projects connected to
// it, which don't reach each other through it.
func TestJoinNetworks(t *testing.T) {
	e := newEnv(t)
	ctx := ctxTimeout(t, 2*time.Minute)
	labels := func(env string) node.Labels { return node.Labels{Project: "9", Environment: env, Service: "1"} }
	for _, n := range []string{"db", "a", "b"} {
		if err := e.EnsureNetwork(ctx, e.name(n), node.Labels{Project: "9", Environment: n}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = e.cli.NetworkRemove(context.Background(), e.name(n), client.NetworkRemoveOptions{}) })
	}
	start := func(name, network string, spec node.ContainerSpec) node.Container {
		spec.Name, spec.Network, spec.Labels = e.name(name), network, labels(name)
		return e.start(spec)
	}
	db := start("db", e.name("db"), node.ContainerSpec{Image: httpImage, Aliases: []string{"db"}})
	sleep := node.ContainerSpec{Image: shellImage, Cmd: "sleep 120"}
	a, b := start("a", e.name("a"), sleep), start("b", e.name("b"), sleep)

	reaches := func(from node.Container, host string) bool {
		code, err := e.Exec(ctx, node.ExecRequest{
			ContainerID: from.ID, Labels: from.Labels, Session: "s", Stream: &node.JobStream{Stdout: io.Discard, Stderr: io.Discard},
			Cmd: []string{"wget", "-q", "-T", "3", "-O", "/dev/null", "http://" + host},
		})
		if err != nil {
			t.Fatal(err)
		}
		return code == 0
	}
	join := func(joins ...node.NetworkJoin) {
		t.Helper()
		if err := e.JoinNetworks(ctx, db.ID, joins); err != nil {
			t.Fatal(err)
		}
	}
	to := func(n string) node.NetworkJoin {
		return node.NetworkJoin{Network: e.name(n), Aliases: []string{"main"}}
	}

	if reaches(a, "main") {
		t.Fatal("a reaches the database before it's connected")
	}
	join(to("a"), to("b"))
	join(to("a"), to("b")) // Again changes nothing.
	if !reaches(a, "main") || !reaches(b, "main") {
		t.Fatal("a connected project doesn't reach the database")
	}
	join(to("b"))
	if reaches(a, "main") || !reaches(b, "main") {
		t.Fatal("leaving a's network should leave b's alone")
	}
	c, err := e.inspect(ctx, db.ID)
	if err != nil {
		t.Fatal(err)
	}
	var in []string
	for n := range c.NetworkSettings.Networks {
		in = append(in, n)
	}
	slices.Sort(in)
	if !slices.Equal(in, []string{e.name("b"), e.name("db")}) {
		t.Fatalf("the database is in %q", in)
	}
}
