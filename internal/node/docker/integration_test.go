//go:build integration

package docker

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/image"
	"github.com/moby/moby/client"

	"github.com/NordTempo/tempoDock/internal/node"
)

const (
	httpImage  = "traefik/whoami:latest"
	shellImage = "alpine:latest"
)

// testEnv is a Runtime plus a unique name prefix. Every container, network
// and volume named with the prefix, or labelled with it as its
// ControlPlane, is force-removed when the test ends.
type testEnv struct {
	*Runtime
	t      *testing.T
	prefix string
}

// newEnv is a runtime whose networks are in 10.214.0.0/16, apart from
// those of internal/core's tests (networkPool), which run beside these.
func newEnv(t *testing.T) *testEnv {
	t.Helper()
	r, err := New(netip.MustParsePrefix("10.214.0.0/16"))
	if err != nil {
		t.Fatal(err)
	}
	e := &testEnv{Runtime: r, t: t, prefix: fmt.Sprintf("pt-%d", time.Now().UnixNano())}
	ctx := context.Background()
	for _, img := range []string{httpImage, shellImage} {
		if ok, _ := r.HasImage(ctx, img); !ok {
			if _, err := r.Pull(ctx, img, nil); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Cleanup(func() {
		e.removeAll()
		_ = r.Close()
	})
	return e
}

// removeAll removes what the test made, and fails the test when a network
// or volume stays behind.
func (e *testEnv) removeAll() {
	ctx := context.Background()
	mine := []client.Filters{
		client.Filters{}.Add("name", e.prefix),
		client.Filters{}.Add("label", node.LabelControlPlane+"="+e.prefix),
	}
	for _, f := range mine {
		list, err := e.cli.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: f})
		if err != nil {
			e.t.Errorf("list the test's containers: %v", err)
		}
		for _, c := range list.Items {
			if _, err := e.cli.ContainerRemove(ctx, c.ID, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true}); err != nil && !cerrdefs.IsNotFound(err) {
				e.t.Logf("remove container %v: %v", c.Names, err)
			}
		}
	}
	for _, f := range mine {
		nets, err := e.cli.NetworkList(ctx, client.NetworkListOptions{Filters: f})
		if err != nil {
			e.t.Errorf("list the test's networks: %v", err)
		}
		for _, n := range nets.Items {
			if _, err := e.cli.NetworkRemove(ctx, n.ID, client.NetworkRemoveOptions{}); err != nil && !cerrdefs.IsNotFound(err) {
				e.t.Errorf("network %s is left behind: %v", n.Name, err)
			}
		}
		vols, err := e.cli.VolumeList(ctx, client.VolumeListOptions{Filters: f})
		if err != nil {
			e.t.Errorf("list the test's volumes: %v", err)
		}
		for _, v := range vols.Items {
			if _, err := e.cli.VolumeRemove(ctx, v.Name, client.VolumeRemoveOptions{}); err != nil && !cerrdefs.IsNotFound(err) {
				e.t.Errorf("volume %s is left behind: %v", v.Name, err)
			}
		}
	}
}

func (e *testEnv) name(s string) string { return e.prefix + "-" + s }

// network makes an environment's network, removed when the test ends, and
// returns the labels of a container on it.
func (e *testEnv) network() (string, node.Labels) {
	e.t.Helper()
	name, labels := e.name("net"), node.Labels{Project: "p1", Environment: "e1"}
	if err := e.EnsureNetwork(context.Background(), name, labels); err != nil {
		e.t.Fatal(err)
	}
	return name, labels
}

func (e *testEnv) start(spec node.ContainerSpec) node.Container {
	e.t.Helper()
	c, err := e.Start(context.Background(), spec)
	if err != nil {
		e.t.Fatal(err)
	}
	return c
}

func ctxTimeout(t *testing.T, d time.Duration) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	t.Cleanup(cancel)
	return ctx
}

func TestPull(t *testing.T) {
	e := newEnv(t)
	const ref = "busybox:latest"
	if had, _ := e.HasImage(context.Background(), ref); !had {
		t.Cleanup(func() { _, _ = e.cli.ImageRemove(context.Background(), ref, client.ImageRemoveOptions{}) })
	}
	var out bytes.Buffer
	id, err := e.Pull(ctxTimeout(t, 2*time.Minute), ref, &out)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("pull output:\n%s", out.String())
	if !strings.HasPrefix(id, "sha256:") {
		t.Errorf("id = %q", id)
	}
	if !strings.Contains(out.String(), "Status:") || strings.Contains(out.String(), "{") {
		t.Errorf("progress output not readable:\n%s", out.String())
	}
	if ok, err := e.HasImage(context.Background(), ref); !ok || err != nil {
		t.Errorf("HasImage = %v, %v", ok, err)
	}
	// A digest-pinned ref that is on the server isn't pulled again. Other
	// tests push busybox to registries of their own, so pick its Hub digest.
	img, err := e.cli.ImageInspect(context.Background(), ref)
	i := slices.IndexFunc(img.RepoDigests, func(d string) bool { return strings.HasPrefix(d, "busybox@") })
	if err != nil || i < 0 {
		t.Fatalf("inspect %s: %v, digests %v", ref, err, img.RepoDigests)
	}
	digest := img.RepoDigests[i]
	out.Reset()
	if pinned, err := e.Pull(ctxTimeout(t, time.Minute), digest, &out); err != nil || pinned != id {
		t.Errorf("Pull(%s) = %q, %v; want %q", digest, pinned, err, id)
	}
	if !strings.Contains(out.String(), "already on the server") {
		t.Errorf("digest pull output = %q, want no pull", out.String())
	}
	if ok, err := e.HasImage(context.Background(), "dock-test/does-not-exist:nope"); ok || err != nil {
		t.Errorf("HasImage(missing) = %v, %v", ok, err)
	}
	// The caller names the image; the error must not repeat it.
	if _, err := e.Pull(ctxTimeout(t, time.Minute), "dock-test/does-not-exist:nope", nil); err == nil || strings.HasPrefix(err.Error(), "pull ") {
		t.Errorf("Pull(missing) err = %v", err)
	}
}

func TestLifecycle(t *testing.T) {
	e := newEnv(t)
	ctx := ctxTimeout(t, time.Minute)

	evCtx, stopEvents := context.WithCancel(ctx)
	events, err := e.Events(evCtx)
	if err != nil {
		t.Fatal(err)
	}

	net, vol := e.name("net"), e.name("data")
	for range 2 { // idempotent
		if err := e.EnsureNetwork(ctx, net, node.Labels{Project: "p1", Environment: "e1"}); err != nil {
			t.Fatal(err)
		}
		if err := e.EnsureVolume(ctx, vol, node.Labels{Project: "p1"}); err != nil {
			t.Fatal(err)
		}
	}
	// The network gets a /24 from the pool and a dk- bridge.
	res, err := e.cli.NetworkInspect(ctx, net, client.NetworkInspectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if cfg := res.Network.IPAM.Config; len(cfg) != 1 || cfg[0].Subnet.Bits() != 24 || !e.pool.Contains(cfg[0].Subnet.Addr()) {
		t.Errorf("network subnets = %v, want one /24 in %s", cfg, e.pool)
	}
	if br := res.Network.Options[BridgeNameOption]; br != bridgeName(net) {
		t.Errorf("bridge name = %q, want %q", br, bridgeName(net))
	}
	// Another environment or project can't take over the same names.
	if err := e.EnsureNetwork(ctx, net, node.Labels{Project: "p1", Environment: "e2"}); err == nil {
		t.Error("EnsureNetwork accepted another environment's network")
	}
	if err := e.EnsureVolume(ctx, vol, node.Labels{Project: "p2"}); err == nil {
		t.Error("EnsureVolume accepted another project's volume")
	}

	labels := node.Labels{Project: "p1", Environment: "e1", Service: "s1", Release: "r1"}
	spec := node.ContainerSpec{
		Name:      e.name("web"),
		Image:     httpImage,
		Labels:    labels,
		Env:       map[string]string{"WHOAMI_NAME": "platform"},
		Network:   net,
		Aliases:   []string{"web"},
		Port:      80,
		Mounts:    []node.Mount{{Volume: vol, Path: "/data"}},
		Resources: node.Resources{MemoryBytes: 64 << 20, NanoCPUs: 5e8},
	}
	c := e.start(spec)
	if c.State != node.StateRunning || c.HostPort == 0 || c.Labels != labels || c.Name != spec.Name {
		t.Fatalf("started container = %+v", c)
	}

	if err := e.HealthCheck(ctx, c, node.HealthCheck{Path: "/", Timeout: 20 * time.Second, Interval: 200 * time.Millisecond}); err != nil {
		t.Fatal(err)
	}
	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/", c.HostPort))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()

	if _, err := e.Start(ctx, spec); err == nil || !strings.Contains(err.Error(), "already in use") {
		t.Errorf("duplicate Start err = %v", err)
	}

	list, err := e.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !containsID(list, c.ID) {
		t.Errorf("List does not include %s", c.ID)
	}

	if err := e.Stop(ctx, c.ID, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	stopped, err := e.Inspect(ctx, c.ID)
	if err != nil || stopped.State != node.StateExited {
		t.Errorf("after Stop: %+v, %v", stopped, err)
	}

	want := map[string]bool{"start": false, "die": false}
	for !want["start"] || !want["die"] {
		select {
		case ev := <-events:
			if ev.ContainerID == c.ID {
				want[ev.Action] = true
				if ev.Labels != labels {
					t.Errorf("event labels = %+v", ev.Labels)
				}
			}
		case <-ctx.Done():
			t.Fatalf("missing events: %v", want)
		}
	}
	stopEvents()
	for range events { // channel must close once ctx is done
	}

	if err := e.Remove(ctx, c.ID, node.RemoveOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Inspect(ctx, c.ID); !cerrdefs.IsNotFound(err) {
		t.Errorf("Inspect after Remove err = %v", err)
	}
	if _, err := e.cli.VolumeInspect(ctx, vol, client.VolumeInspectOptions{}); err != nil {
		t.Errorf("volume gone after Remove: %v", err)
	}
}

func TestHealthCheckCrashFailsFast(t *testing.T) {
	e := newEnv(t)
	net, labels := e.network()
	ctx := ctxTimeout(t, time.Minute)
	cases := []struct {
		name string
		spec node.ContainerSpec
		hc   node.HealthCheck
	}{
		{"tcp", node.ContainerSpec{Image: shellImage, Cmd: "sleep 1; exit 1", Port: 8080}, node.HealthCheck{}},
		{"http", node.ContainerSpec{Image: shellImage, Cmd: "sleep 1; exit 1", Port: 8080}, node.HealthCheck{Path: "/"}},
		// Exited before Start inspected it, so it publishes no port: still
		// reported as the exit, not as a missing port.
		{"http-exits-at-once", node.ContainerSpec{Image: shellImage, Cmd: "exit 1", Port: 8080}, node.HealthCheck{Path: "/"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.spec.Name, tc.spec.Network, tc.spec.Labels = e.name("crash-"+tc.name), net, labels
			tc.hc.Timeout = 30 * time.Second
			c := e.start(tc.spec)
			began := time.Now()
			err := e.HealthCheck(ctx, c, tc.hc)
			if err == nil || !strings.Contains(err.Error(), "container exited with code 1 during health check") {
				t.Fatalf("err = %v", err)
			}
			if d := time.Since(began); d > tc.hc.Timeout/2 {
				t.Errorf("took %s to notice the crash, the check's timeout is %s", d, tc.hc.Timeout)
			}
		})
	}
}

// An app over its memory limit is killed (no swap to fall back on) and the
// health check says so, with the limit, rather than reporting exit 137.
func TestHealthCheckOOM(t *testing.T) {
	e := newEnv(t)
	ctx := ctxTimeout(t, time.Minute)
	net, labels := e.network()
	c := e.start(node.ContainerSpec{
		Name: e.name("oom"), Image: shellImage, Port: 8080, Network: net, Labels: labels,
		Cmd:       "sleep 1; tail /dev/zero", // buffers forever, looking for a newline
		Resources: node.Resources{MemoryBytes: 16 << 20},
	})
	err := e.HealthCheck(ctx, c, node.HealthCheck{Timeout: 30 * time.Second, Interval: 200 * time.Millisecond})
	// Kernels that don't report OOM kills to Docker (some CI runners) give
	// the exit-137 wording instead; both name the limit.
	if err == nil || !strings.Contains(err.Error(), "out of memory") || !strings.Contains(err.Error(), "limit 16 MB") {
		t.Fatalf("err = %v", err)
	}
	// A deploy diagnosis reads it back (ADR 0071).
	if f := node.ParseHealthFailure(err.Error()); (f.Kind != node.HealthFailOOM && f.Kind != node.HealthFailKilled) || f.LimitMB != 16 {
		t.Errorf("parsed as %+v", f)
	}
}

// An app's container has no swap, and on systemd hosts its scope unit says
// so too, so a `systemctl daemon-reload` can't hand it unlimited swap.
func TestNoSwap(t *testing.T) {
	e := newEnv(t)
	ctx := ctxTimeout(t, time.Minute)
	c := e.start(node.ContainerSpec{
		Name: e.name("noswap"), Image: shellImage,
		Cmd:       "cat /sys/fs/cgroup/memory.swap.max; sleep 600",
		Resources: node.Resources{MemoryBytes: 32 << 20},
	})
	var out string
	for deadline := time.Now().Add(10 * time.Second); out == "" && time.Now().Before(deadline); {
		time.Sleep(100 * time.Millisecond)
		lines, err := e.Logs(ctx, c.ID, node.LogOptions{})
		if err != nil {
			t.Fatal(err)
		}
		for l := range lines {
			out = l.Text
		}
	}
	if out != "0" {
		t.Errorf("memory.swap.max = %q, want 0", out)
	}

	unit := "docker-" + c.ID + ".scope"
	prop, err := exec.CommandContext(ctx, "systemctl", "show", unit, "-p", "MemorySwapMax", "--value").Output()
	if err != nil {
		t.Skipf("systemctl show %s: %v (not a systemd host)", unit, err)
	}
	switch got := strings.TrimSpace(string(prop)); got {
	case "", "infinity":
		t.Errorf("%s MemorySwapMax = %q: a daemon-reload would give the container unlimited swap", unit, got)
	}
}

// Containers created with Docker's plain "no swap" are switched to NoSwap.
func TestUpgradeSwapLimits(t *testing.T) {
	e := newEnv(t)
	ctx := ctxTimeout(t, time.Minute)
	const mem = 32 << 20
	opts := createOptions(node.ContainerSpec{
		Name: e.name("oldswap"), Image: shellImage, Cmd: "sleep 600",
		Labels:    node.Labels{Project: "p", Environment: "e", Service: "s", Release: "1"},
		Resources: node.Resources{MemoryBytes: mem},
	}, "", nil)
	opts.HostConfig.MemorySwap = mem
	created, err := e.cli.ContainerCreate(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.cli.ContainerStart(ctx, created.ID, client.ContainerStartOptions{}); err != nil {
		t.Fatal(err)
	}

	if n, err := e.UpgradeSwapLimits(ctx); err != nil || n < 1 {
		t.Fatalf("UpgradeSwapLimits = %d, %v", n, err)
	}
	raw, err := e.cli.ContainerInspect(ctx, created.ID, client.ContainerInspectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if h := raw.Container.HostConfig; h.Memory != mem || h.MemorySwap != NoSwap(mem) {
		t.Errorf("memory = %d, swap = %d", h.Memory, h.MemorySwap)
	}
}

func TestHealthCheckTCP(t *testing.T) {
	e := newEnv(t)
	ctx := ctxTimeout(t, time.Minute)

	net, labels := e.network()
	up := e.start(node.ContainerSpec{Name: e.name("tcp-up"), Image: httpImage, Port: 80, Network: net, Labels: labels})
	if err := e.HealthCheck(ctx, up, node.HealthCheck{Timeout: 10 * time.Second, Interval: 200 * time.Millisecond}); err != nil {
		t.Fatal(err)
	}

	// docker-proxy accepts on the host port even though nothing listens.
	idle := e.start(node.ContainerSpec{Name: e.name("tcp-idle"), Image: shellImage, Cmd: "sleep 300", Port: 8080, Network: net, Labels: labels})
	err := e.HealthCheck(ctx, idle, node.HealthCheck{Timeout: 2 * time.Second, Interval: 200 * time.Millisecond})
	if err == nil || !strings.Contains(err.Error(), "timed out") || !strings.Contains(err.Error(), "connect to port 8080") {
		t.Fatalf("err = %v", err)
	}
	if f := node.ParseHealthFailure(err.Error()); f.Kind != node.HealthFailNotListening {
		t.Errorf("parsed as %+v", f)
	}
}

// fixedPort is a free host port outside the ranges the kernel (32768 and
// up) and the core package's tests (21000 to 31999) take ports from, so it
// is still free when a container stops and starts again on it.
func fixedPort(t *testing.T) int {
	t.Helper()
	for range 50 {
		port := 12000 + rand.IntN(8000)
		if l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port)); err == nil {
			_ = l.Close()
			return port
		}
	}
	t.Fatal("no free host port")
	return 0
}

// A fixed host port survives restarts, so proxy upstreams stay valid while
// the daemon is down.
func TestFixedHostPortSurvivesRestart(t *testing.T) {
	e := newEnv(t)
	ctx := ctxTimeout(t, time.Minute)
	port := fixedPort(t)
	c := e.start(node.ContainerSpec{Name: e.name("fixed"), Image: httpImage, Port: 80, HostPort: port})
	if c.HostPort != port {
		t.Fatalf("HostPort = %d, want %d", c.HostPort, port)
	}
	if _, err := e.cli.ContainerRestart(ctx, c.ID, client.ContainerRestartOptions{}); err != nil {
		t.Fatal(err)
	}
	after, err := e.Inspect(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.HostPort != port {
		t.Fatalf("HostPort after restart = %d, want %d", after.HostPort, port)
	}
}

// A sleeping environment's container (ADR 0070): Stop keeps it, and
// Resume starts the same container again with its port (pinned, as core
// pins every release's), ready for the deploy's health check. Resuming a
// running one changes nothing.
func TestResumeKeepsContainerAndPort(t *testing.T) {
	e := newEnv(t)
	ctx := ctxTimeout(t, time.Minute)
	port := fixedPort(t)
	c := e.start(node.ContainerSpec{Name: e.name("nap"), Image: httpImage, Port: 80, HostPort: port})
	if err := e.Stop(ctx, c.ID, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if err := e.Resume(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	after, err := e.Inspect(ctx, c.ID)
	if err != nil || after.State != node.StateRunning || after.HostPort != c.HostPort {
		t.Fatalf("after Resume: %+v, %v; want running on port %d", after, err, c.HostPort)
	}
	if err := e.HealthCheck(ctx, after, node.HealthCheck{Path: "/", Timeout: 20 * time.Second, Interval: 200 * time.Millisecond}); err != nil {
		t.Fatal(err)
	}
	t.Logf("resumed and healthy in %s", time.Since(start))
	if err := e.Resume(ctx, c.ID); err != nil {
		t.Errorf("Resume of a running container: %v", err)
	}
}

func TestHealthCheckGrace(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	c := e.start(node.ContainerSpec{Name: e.name("grace"), Image: shellImage, Cmd: "sleep 300"})
	err := e.HealthCheck(ctxTimeout(t, time.Minute), c, node.HealthCheck{Grace: time.Second, Timeout: 10 * time.Second, Interval: 200 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
}

func TestLogs(t *testing.T) {
	e := newEnv(t)
	ctx := ctxTimeout(t, time.Minute)
	c := e.start(node.ContainerSpec{
		Name:  e.name("logs"),
		Image: shellImage,
		Cmd:   "echo one; echo two >&2; i=0; while true; do i=$((i+1)); echo tick $i; sleep 0.1; done",
	})
	time.Sleep(500 * time.Millisecond)

	lines, err := e.Logs(ctx, c.ID, node.LogOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var backlog []node.LogLine
	for l := range lines { // must close after the backlog
		backlog = append(backlog, l)
	}
	if len(backlog) < 3 {
		t.Fatalf("backlog = %+v", backlog)
	}
	// stdout and stderr are separate pipes, so their relative order isn't
	// guaranteed.
	if !containsLine(backlog, node.LogLine{Stream: "stdout", Text: "one"}) ||
		!containsLine(backlog, node.LogLine{Stream: "stderr", Text: "two"}) {
		t.Errorf("backlog = %+v", backlog)
	}
	for _, l := range backlog {
		if l.Time.IsZero() {
			t.Errorf("line without timestamp: %+v", l)
		}
	}

	tail, err := e.Logs(ctx, c.ID, node.LogOptions{Tail: 1})
	if err != nil {
		t.Fatal(err)
	}
	if n := countLines(tail); n != 1 {
		t.Errorf("Tail: 1 returned %d lines", n)
	}

	future, err := e.Logs(ctx, c.ID, node.LogOptions{Since: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if n := countLines(future); n != 0 {
		t.Errorf("Since future returned %d lines", n)
	}

	fctx, cancel := context.WithCancel(ctx)
	follow, err := e.Logs(fctx, c.ID, node.LogOptions{Follow: true, Since: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		select {
		case l := <-follow:
			if !strings.HasPrefix(l.Text, "tick ") {
				t.Errorf("followed line = %+v", l)
			}
		case <-ctx.Done():
			t.Fatal("no followed lines")
		}
	}
	cancel()
	done := make(chan struct{})
	go func() { countLines(follow); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("follow channel did not close after cancel")
	}
}

// ReleaseContainers finds a release's containers by label, stopped ones
// too, and only those of the asking control plane (or from before the
// control plane label).
func TestReleaseContainers(t *testing.T) {
	e := newEnv(t)
	ctx := ctxTimeout(t, time.Minute)
	rel := time.Now().UnixNano() // unique on a shared Docker host
	want := node.Labels{ControlPlane: "a", Project: "p", Environment: "e", Service: "s", Release: strconv.FormatInt(rel, 10)}
	start := func(name string, l node.Labels) node.Container {
		return e.start(node.ContainerSpec{Name: e.name(name), Image: shellImage, Cmd: "sleep 300", Labels: l})
	}
	legacy, foreign, next := want, want, want
	legacy.ControlPlane, foreign.ControlPlane, next.Release = "", "b", strconv.FormatInt(rel+1, 10)
	mine, old := start("mine", want), start("legacy", legacy)
	start("foreign", foreign)
	start("next", next)
	if err := e.Stop(ctx, mine.ID, 0); err != nil {
		t.Fatal(err)
	}
	ids, err := e.ReleaseContainers(ctx, want)
	slices.Sort(ids)
	wantIDs := []string{mine.ID, old.ID}
	slices.Sort(wantIDs)
	if err != nil || !slices.Equal(ids, wantIDs) {
		t.Fatalf("ReleaseContainers = %v, %v; want %v", ids, err, wantIDs)
	}
}

// ServiceContainers returns just what List has of a service, or of one of
// its releases: stopped containers and ones from before the control plane
// label too, never another control plane's or service's.
func TestServiceContainers(t *testing.T) {
	e := newEnv(t)
	ctx := ctxTimeout(t, time.Minute)
	svc := strconv.FormatInt(time.Now().UnixNano(), 10) // unique on a shared Docker host
	service := node.Labels{ControlPlane: "a", Project: "p", Environment: "e", Service: svc}
	release := service
	release.Release = "1"
	start := func(name string, change func(*node.Labels)) node.Container {
		l := release
		change(&l)
		return e.start(node.ContainerSpec{Name: e.name(name), Image: shellImage, Cmd: "sleep 300", Labels: l})
	}
	mine := start("mine", func(*node.Labels) {})
	start("legacy", func(l *node.Labels) { l.ControlPlane = "" })
	start("next", func(l *node.Labels) { l.Release = "2" })
	start("foreign", func(l *node.Labels) { l.ControlPlane = "b" })
	start("other", func(l *node.Labels) { l.Service += "0" })
	start("moved", func(l *node.Labels) { l.Environment = "e2" })
	if err := e.Stop(ctx, mine.ID, 0); err != nil {
		t.Fatal(err)
	}
	all, err := e.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		want node.Labels
		n    int
	}{{service, 4}, {release, 3}} {
		listed := slices.DeleteFunc(slices.Clone(all), func(c node.Container) bool { return !c.Labels.Matches(tc.want) })
		got, err := e.ServiceContainers(ctx, tc.want)
		if err != nil || len(got) != tc.n || !reflect.DeepEqual(got, listed) {
			t.Errorf("ServiceContainers(%+v) = %+v, %v; List has %+v", tc.want, got, err, listed)
		}
	}
}

func TestUnmanagedIsInvisible(t *testing.T) {
	e := newEnv(t)
	ctx := ctxTimeout(t, time.Minute)

	// Unmanaged containers and platform infrastructure (role label) alike.
	for name, labels := range map[string]map[string]string{
		"foreign": nil,
		"infra":   {node.LabelManaged: "true", node.LabelRole: "test"},
	} {
		assertInvisibleContainer(t, e, ctx, name, labels)
	}

	foreignVol := e.name("foreign-vol")
	if _, err := e.cli.VolumeCreate(ctx, client.VolumeCreateOptions{Name: foreignVol}); err != nil {
		t.Fatal(err)
	}
	if err := e.EnsureVolume(ctx, foreignVol, node.Labels{}); err == nil {
		t.Error("EnsureVolume accepted an unmanaged volume")
	}
	_, err := e.Start(ctx, node.ContainerSpec{
		Name: e.name("mounts-foreign"), Image: shellImage, Cmd: "sleep 300",
		Mounts: []node.Mount{{Volume: foreignVol, Path: "/data"}},
	})
	if err == nil || !strings.Contains(err.Error(), "not managed") {
		t.Errorf("Start with unmanaged volume err = %v", err)
	}
}

// MemoryOwner sorts containers into the memory breakdown's groups by their
// labels, without naming containers Dock didn't create.
func TestMemoryOwner(t *testing.T) {
	e := newEnv(t)
	ctx := ctxTimeout(t, time.Minute)
	create := func(name string, labels map[string]string) string {
		created, err := e.cli.ContainerCreate(ctx, client.ContainerCreateOptions{
			Name:   e.name(name),
			Config: &container.Config{Image: shellImage, Cmd: []string{"sleep", "300"}, Labels: labels},
		})
		if err != nil {
			t.Fatal(err)
		}
		return created.ID
	}
	app := node.Labels{ControlPlane: "a", Project: "1", Environment: "2", Service: "3", Release: "4"}.Map()
	for name, tc := range map[string]struct {
		labels map[string]string
		want   node.MemoryPart
	}{
		"app":      {app, node.MemoryPart{Group: node.MemoryApps, Name: e.name("app"), Service: "3"}},
		"buildkit": {map[string]string{node.LabelManaged: "true", node.LabelRole: node.RoleBuildKit}, node.MemoryPart{Group: node.MemoryPlatform, Name: "BuildKit"}},
		"job":      {map[string]string{node.LabelManaged: "true", node.LabelRole: node.RoleJob}, node.MemoryPart{Group: node.MemoryPlatform, Name: "jobs"}},
		"traces":   {map[string]string{node.LabelManaged: "true", node.LabelRole: node.RoleTraces}, node.MemoryPart{Group: node.MemoryPlatform, Name: "trace store"}},
		"foreign":  {nil, node.MemoryPart{Group: node.MemorySystem, Name: "other containers"}},
	} {
		if got, err := e.MemoryOwner(ctx, create(name, tc.labels)); err != nil || got != tc.want {
			t.Errorf("%s: MemoryOwner = %+v, %v; want %+v", name, got, err, tc.want)
		}
	}
	if _, err := e.MemoryOwner(ctx, "missing"); !cerrdefs.IsNotFound(err) {
		t.Errorf("missing container err = %v", err)
	}
}

func containsID(list []node.Container, id string) bool {
	for _, c := range list {
		if c.ID == id {
			return true
		}
	}
	return false
}

func containsLine(lines []node.LogLine, want node.LogLine) bool {
	for _, l := range lines {
		if l.Stream == want.Stream && l.Text == want.Text {
			return true
		}
	}
	return false
}

func countLines(ch <-chan node.LogLine) int {
	n := 0
	for range ch {
		n++
	}
	return n
}

func assertInvisibleContainer(t *testing.T, e *testEnv, ctx context.Context, name string, labels map[string]string) {
	t.Helper()
	created, err := e.cli.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name:   e.name(name),
		Config: &container.Config{Image: shellImage, Cmd: []string{"sleep", "300"}, Labels: labels},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.cli.ContainerStart(ctx, created.ID, client.ContainerStartOptions{}); err != nil {
		t.Fatal(err)
	}

	list, err := e.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if containsID(list, created.ID) {
		t.Errorf("List includes %s container", name)
	}
	if _, err := e.Inspect(ctx, created.ID); !cerrdefs.IsNotFound(err) {
		t.Errorf("Inspect err = %v", err)
	}
	if err := e.Stop(ctx, created.ID, 0); !cerrdefs.IsNotFound(err) {
		t.Errorf("Stop err = %v", err)
	}
	if err := e.Remove(ctx, created.ID, node.RemoveOptions{}); !cerrdefs.IsNotFound(err) {
		t.Errorf("Remove err = %v", err)
	}
	if _, err := e.Logs(ctx, created.ID, node.LogOptions{}); !cerrdefs.IsNotFound(err) {
		t.Errorf("Logs err = %v", err)
	}
	if st, _ := e.cli.ContainerInspect(ctx, created.ID, client.ContainerInspectOptions{}); !st.Container.State.Running {
		t.Error("unmanaged container was stopped")
	}
}

// importDangling imports a one-file image without a tag and returns its
// ID. built labels it as one the platform built (node.LabelImage).
func (e *testEnv) importDangling(content string, built bool) string {
	e.t.Helper()
	ctx := context.Background()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	_ = tw.WriteHeader(&tar.Header{Name: "x", Mode: 0o644, Size: int64(len(content))})
	_, _ = tw.Write([]byte(content))
	_ = tw.Close()
	var opts client.ImageImportOptions
	if built {
		opts.Changes = []string{"LABEL " + node.LabelImage + "=true"}
	}
	res, err := e.cli.ImageImport(ctx, client.ImageImportSource{Source: &buf, SourceName: "-"}, "", opts)
	if err != nil {
		e.t.Fatal(err)
	}
	out, _ := io.ReadAll(res)
	_ = res.Close()
	var status struct{ Status string }
	if err := json.Unmarshal(bytes.TrimSpace(out), &status); err != nil || !strings.HasPrefix(status.Status, "sha256:") {
		e.t.Fatalf("import: %s (%v)", out, err)
	}
	e.t.Cleanup(func() { _, _ = e.cli.ImageRemove(context.Background(), status.Status, client.ImageRemoveOptions{}) })
	return status.Status
}

// DiskUsage counts an image of the platform's that nothing keeps (what
// PruneImages removes) as reclaimable; platform volumes carry their
// service, and the data dir is measured. Other work on the Docker host
// adds images too, so the image numbers aren't pinned.
func TestDiskUsage(t *testing.T) {
	e := newEnv(t)
	e.PruneGrace = time.Nanosecond
	ctx := ctxTimeout(t, 3*time.Minute)
	e.DataDir = t.TempDir()
	if err := os.WriteFile(filepath.Join(e.DataDir, "dock.db"), make([]byte, 4096), 0o600); err != nil {
		t.Fatal(err)
	}
	gone := e.importDangling(e.prefix+"-du-gone", true)
	vol := e.name("du-vol")
	if err := e.EnsureVolume(ctx, vol, node.Labels{ControlPlane: e.prefix, Service: "42"}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = e.cli.VolumeRemove(context.Background(), vol, client.VolumeRemoveOptions{Force: true}) })
	list, err := e.cli.ImageList(ctx, client.ImageListOptions{Filters: client.Filters{}.Add("dangling", "true")})
	if err != nil {
		t.Fatal(err)
	}
	var keep []string
	for _, img := range list.Items {
		if img.ID != gone {
			keep = append(keep, img.ID)
		}
	}
	req := node.PruneImagesRequest{Keep: keep, Repos: []string{"127.0.0.1:5000/dock/p"}}
	du, err := e.DiskUsage(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if du.ImagesReclaimable <= 0 || du.DataDir != 4096 {
		t.Fatalf("disk usage: %+v", du)
	}
	if !slices.ContainsFunc(du.Volumes, func(v node.VolumeUsage) bool { return v.Name == vol && v.Service == "42" }) {
		t.Errorf("the service's volume is missing: %+v", du.Volumes)
	}
}

// An image a pull handed out stays through prunes for the grace period:
// its release records it only after the pull.
func TestPruneSparesPulledImages(t *testing.T) {
	e := newEnv(t)
	e.PruneGrace = time.Hour
	ctx := ctxTimeout(t, time.Minute)
	id := e.importDangling(e.prefix+"-pulled", true)
	if _, err := e.handOut(ctx, id); err != nil {
		t.Fatal(err)
	}
	img := image.Summary{ID: id}
	if gone, err := e.removeUnlessPulled(ctx, img, true, nil); gone || err != nil {
		t.Fatalf("a prune removed the image a pull just handed out (gone %v, err %v)", gone, err)
	}
	e.PruneGrace = time.Nanosecond
	if gone, err := e.removeUnlessPulled(ctx, img, true, nil); !gone || err != nil {
		t.Fatalf("past the grace period the image stays (gone %v, err %v)", gone, err)
	}
}

// PruneImages removes the platform's images nothing keeps, tagged or not,
// and those the request names as unneeded, but never an image a
// container uses, one it didn't make that other repositories name too,
// nor one it didn't make and wasn't told about: a shared
// host's other work keeps its images. Asked for rollbacks only, it
// removes those and nothing else. Every other image on the host is kept.
// Tests that run at the same time make images too: Removed may count one.
func TestPruneImages(t *testing.T) {
	e := newEnv(t)
	e.PruneGrace = time.Nanosecond
	ctx := ctxTimeout(t, time.Minute)
	gone := e.importDangling(e.prefix+"-gone", true)
	tagged := e.importDangling(e.prefix+"-tagged", true)
	if _, err := e.cli.ImageTag(ctx, client.ImageTagOptions{Source: tagged, Target: node.BuildTagPrefix + "1_e1_s1:" + e.prefix}); err != nil {
		t.Fatal(err)
	}
	used := e.importDangling(e.prefix+"-used", true)
	if _, err := e.cli.ContainerCreate(ctx, client.ContainerCreateOptions{Config: &container.Config{Image: used, Cmd: []string{"x"}}, Name: e.name("user")}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = e.cli.ContainerRemove(context.Background(), e.name("user"), client.ContainerRemoveOptions{Force: true})
	})
	theirs := e.importDangling(e.prefix+"-theirs", false)
	released := e.importDangling(e.prefix+"-released", false)
	// An unneeded image other work named too keeps its names and stays.
	shared := e.importDangling(e.prefix+"-shared", false)
	for _, name := range []string{e.prefix + "-release:1", e.prefix + "-other-work:1"} {
		if _, err := e.cli.ImageTag(ctx, client.ImageTagOptions{Source: shared, Target: name}); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _, _ = e.cli.ImageRemove(context.Background(), shared, client.ImageRemoveOptions{Force: true}) })
	rollback := e.importDangling(e.prefix+"-rollback", true)
	others := func() (keep []string) {
		list, err := e.cli.ImageList(ctx, client.ImageListOptions{All: true})
		if err != nil {
			t.Fatal(err)
		}
		for _, img := range list.Items {
			if !slices.Contains([]string{gone, tagged, used, theirs, released, shared}, img.ID) {
				keep = append(keep, img.ID)
			}
		}
		return keep
	}
	req := node.PruneImagesRequest{Keep: others(), Repos: []string{"127.0.0.1:5000/dock/p"}, Unneeded: []string{released, shared}, Rollbacks: []string{rollback}}

	only := req
	only.OnlyRollbacks = true
	if res, err := e.PruneImages(ctx, only); err != nil || res.Removed != 1 {
		t.Fatalf("PruneImages, rollbacks only = %+v, %v", res, err)
	}
	if _, err := e.cli.ImageInspect(ctx, rollback); !cerrdefs.IsNotFound(err) {
		t.Errorf("the older rollback is still there: %v", err)
	}
	if _, err := e.cli.ImageInspect(ctx, gone); err != nil {
		t.Errorf("a rollbacks-only prune removed another image: %v", err)
	}

	req.Keep = others()
	if res, err := e.PruneImages(ctx, req); err != nil || res.Removed < 3 {
		t.Fatalf("PruneImages = %+v, %v", res, err)
	}
	for name, id := range map[string]string{"dangling": gone, "tagged": tagged, "unneeded": released} {
		if _, err := e.cli.ImageInspect(ctx, id); !cerrdefs.IsNotFound(err) {
			t.Errorf("the %s image is still there: %v", name, err)
		}
	}
	for name, id := range map[string]string{"a container's": used, "an unlabelled": theirs, "another repository's": shared} {
		if _, err := e.cli.ImageInspect(ctx, id); err != nil {
			t.Errorf("%s image was removed: %v", name, err)
		}
	}
}

// An image picked from the listing stays when a container came to use it
// afterwards, even a stopped one: nothing is forced. One of the
// platform's own whose name moved to another image since keeps that
// other image, and one other work named too keeps that name.
func TestRemoveImageAfterTheListing(t *testing.T) {
	e := newEnv(t)
	ctx := ctxTimeout(t, time.Minute)
	id := e.importDangling(e.prefix+"-picked", true)
	name := node.BuildTagPrefix + "2_e2_s2:" + e.prefix
	if _, err := e.cli.ImageTag(ctx, client.ImageTagOptions{Source: id, Target: name}); err != nil {
		t.Fatal(err)
	}
	picked, err := e.cli.ImageInspect(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	summary := image.Summary{ID: picked.ID, RepoTags: picked.RepoTags, RepoDigests: picked.RepoDigests}
	// A container comes to use it after the listing.
	if _, err := e.cli.ContainerCreate(ctx, client.ContainerCreateOptions{Config: &container.Config{Image: id, Cmd: []string{"x"}}, Name: e.name("late")}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = e.cli.ContainerRemove(context.Background(), e.name("late"), client.ContainerRemoveOptions{Force: true})
	})
	if gone, err := e.removeImage(ctx, summary, true, nil); err != nil || gone {
		t.Fatalf("removeImage = %v, %v; want it kept for the stopped container", gone, err)
	}
	if _, err := e.cli.ImageInspect(ctx, id); err != nil {
		t.Fatalf("the stopped container's image was removed: %v", err)
	}

	// Its name moves to a newer image: that one keeps it.
	newer := e.importDangling(e.prefix+"-newer", true)
	if _, err := e.cli.ImageTag(ctx, client.ImageTagOptions{Source: newer, Target: name}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.cli.ContainerRemove(ctx, e.name("late"), client.ContainerRemoveOptions{Force: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.removeImage(ctx, summary, true, nil); err != nil {
		t.Fatal(err)
	}
	if cur, err := e.cli.ImageInspect(ctx, name); err != nil || cur.ID != newer {
		t.Fatalf("the moved name = %v, %v; want it on the newer image %s", cur.ID, err, newer)
	}

	// The platform's image that other work named too loses only its
	// build tag, and stays.
	built := e.importDangling(e.prefix+"-built", true)
	// "dock/postgres" starts like a build tag but is another repository.
	tag, theirs := node.BuildTagPrefix+"3_e3_s3:"+e.prefix, "dock/postgres:"+e.prefix
	for _, n := range []string{tag, theirs} {
		if _, err := e.cli.ImageTag(ctx, client.ImageTagOptions{Source: built, Target: n}); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _, _ = e.cli.ImageRemove(context.Background(), built, client.ImageRemoveOptions{Force: true}) })
	if gone, err := e.removeImage(ctx, image.Summary{ID: built, RepoTags: []string{tag, theirs}}, true, nil); err != nil || gone {
		t.Fatalf("removeImage = %v, %v; want it kept by the other name", gone, err)
	}
	if _, err := e.cli.ImageInspect(ctx, tag); !cerrdefs.IsNotFound(err) {
		t.Errorf("the build tag is still there: %v", err)
	}
	if cur, err := e.cli.ImageInspect(ctx, theirs); err != nil || cur.ID != built {
		t.Errorf("the other name = %v, %v", cur.ID, err)
	}
}

// What cut-off downloads leave beside the vulnerability database is sized
// by a disk reading, removed by a prune of the leftovers (the database
// stays), and the whole volume goes with All.
func TestPruneScanDatabase(t *testing.T) {
	e := newEnv(t)
	e.DataDir = t.TempDir() // its own database volume
	ctx := ctxTimeout(t, 2*time.Minute)
	labels := node.Labels{ControlPlane: e.prefix}
	vol := e.scanDBVolume()
	if err := e.EnsureVolume(ctx, vol, labels); err != nil {
		t.Fatal(err)
	}
	fill := e.start(node.ContainerSpec{
		Name: e.name("fill"), Image: shellImage, Mounts: []node.Mount{{Volume: vol, Path: "/db"}},
		Cmd: "mkdir -p /db/6 /db/grype-db-download123 && head -c 2097152 /dev/zero > /db/grype-db-download123/vulnerability.db && head -c 1024 /dev/zero > /db/6/vulnerability.db && sleep 60",
	})
	rm := func() error {
		_, err := e.cli.ContainerRemove(context.Background(), fill.ID, client.ContainerRemoveOptions{Force: true})
		if cerrdefs.IsNotFound(err) {
			return nil
		}
		return err
	}
	defer func() { _ = rm() }()
	deadline := time.Now().Add(30 * time.Second)
	var du node.DiskUsage
	for du.ScanLeftovers < 2<<20 {
		if time.Now().After(deadline) {
			t.Fatalf("leftovers never sized: %+v", du)
		}
		var err error
		if du, err = e.DiskUsage(ctx, node.PruneImagesRequest{Tool: shellImage}); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.ContainsFunc(du.Volumes, func(v node.VolumeUsage) bool { return v.Name == vol && v.Role == node.VolumeScanDB }) {
		t.Errorf("the database's volume isn't named: %+v", du.Volumes)
	}
	if err := rm(); err != nil {
		t.Fatal(err)
	}

	res, err := e.PruneScanDatabase(ctx, node.ScanDatabasePrune{Tool: shellImage, Labels: labels})
	if err != nil || res.ReclaimedBytes < 2<<20 {
		t.Fatalf("PruneScanDatabase = %+v, %v", res, err)
	}
	if n, err := e.scanLeftovers(ctx, shellImage, labels, false); err != nil || n != 0 {
		t.Fatalf("leftovers after the prune: %d, %v", n, err)
	}
	if _, err := e.cli.VolumeInspect(ctx, vol, client.VolumeInspectOptions{}); err != nil {
		t.Fatalf("the database's volume went with its leftovers: %v", err)
	}

	if _, err := e.PruneScanDatabase(ctx, node.ScanDatabasePrune{All: true, Labels: labels}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.cli.VolumeInspect(ctx, vol, client.VolumeInspectOptions{}); !cerrdefs.IsNotFound(err) {
		t.Fatalf("the database's volume is still there: %v", err)
	}
}

// RemoveVolume removes a managed volume with matching labels and nothing
// else: a volume of another environment stays, and so does one a container
// still uses (it is never forced).
func TestRemoveVolume(t *testing.T) {
	e := newEnv(t)
	ctx := ctxTimeout(t, time.Minute)
	vol := e.name("vol")
	labels := node.Labels{ControlPlane: e.prefix, Project: "p1", Environment: "e1", Service: "s1"}
	if err := e.EnsureVolume(ctx, vol, labels); err != nil {
		t.Fatal(err)
	}
	if err := e.RemoveVolume(ctx, vol, node.Labels{ControlPlane: e.prefix, Project: "p1", Environment: "e2"}); !errors.Is(err, node.ErrNotFound) {
		t.Fatalf("removing as another environment: %v", err)
	}
	c := e.start(node.ContainerSpec{Name: e.name("user"), Image: shellImage, Cmd: "sleep 60", Mounts: []node.Mount{{Volume: vol, Path: "/data"}}})
	if err := e.RemoveVolume(ctx, vol, labels); err == nil || errors.Is(err, node.ErrNotFound) {
		t.Fatalf("removing a volume in use: %v", err)
	}
	if _, err := e.cli.VolumeInspect(ctx, vol, client.VolumeInspectOptions{}); err != nil {
		t.Fatalf("volume was removed: %v", err)
	}
	if err := e.Stop(ctx, c.ID, time.Second); err != nil {
		t.Fatal(err)
	}
	if err := e.Remove(ctx, c.ID, node.RemoveOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := e.RemoveVolume(ctx, vol, node.Labels{ControlPlane: e.prefix, Environment: "e1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.cli.VolumeInspect(ctx, vol, client.VolumeInspectOptions{}); !cerrdefs.IsNotFound(err) {
		t.Fatalf("volume still there: %v", err)
	}
	if err := e.RemoveVolume(ctx, vol, labels); !errors.Is(err, node.ErrNotFound) {
		t.Fatalf("removing again: %v", err)
	}
	if _, err := e.cli.VolumeCreate(ctx, client.VolumeCreateOptions{Name: vol}); err != nil {
		t.Fatal(err)
	}
	if err := e.RemoveVolume(ctx, vol, node.Labels{}); !errors.Is(err, node.ErrNotFound) {
		t.Fatalf("removing an unmanaged volume: %v", err)
	}
}

// RemoveNetwork removes an environment's network (Docker frees its subnet,
// and freeSubnet only skips subnets of networks that exist); a network of
// another environment, or one the platform doesn't manage, is not found.
func TestRemoveNetwork(t *testing.T) {
	e := newEnv(t)
	ctx := ctxTimeout(t, time.Minute)
	name := e.name("net")
	labels := node.Labels{ControlPlane: e.prefix, Project: "p1", Environment: "e1"}
	if err := e.EnsureNetwork(ctx, name, labels); err != nil {
		t.Fatal(err)
	}
	if err := e.RemoveNetwork(ctx, name, node.Labels{ControlPlane: e.prefix, Project: "p1", Environment: "e2"}); !errors.Is(err, node.ErrNotFound) {
		t.Fatalf("removing as another environment: %v", err)
	}
	if err := e.RemoveNetwork(ctx, name, labels); err != nil {
		t.Fatal(err)
	}
	if _, err := e.cli.NetworkInspect(ctx, name, client.NetworkInspectOptions{}); !cerrdefs.IsNotFound(err) {
		t.Fatalf("network still there: %v", err)
	}
	if err := e.RemoveNetwork(ctx, name, labels); !errors.Is(err, node.ErrNotFound) {
		t.Fatalf("removing again: %v", err)
	}
	if _, err := e.cli.NetworkCreate(ctx, name, client.NetworkCreateOptions{Driver: "bridge"}); err != nil {
		t.Fatal(err)
	}
	if err := e.RemoveNetwork(ctx, name, node.Labels{}); !errors.Is(err, node.ErrNotFound) {
		t.Fatalf("removing an unmanaged network: %v", err)
	}
}

// An app that is PID 1 gets no default signal handling, so `sleep` as a
// container's command ignores SIGTERM: under Docker's init it gets the
// signal and stops at once instead of after the whole timeout.
//
// The stop waits for the app's first line: Docker calls a container
// started before its init runs, and a SIGTERM that gets there first is
// dropped by the kernel like any signal PID 1 has no handler for yet (a
// stop right after a start waits its whole timeout, under any init).
func TestStopReachesTheApp(t *testing.T) {
	e := newEnv(t)
	ctx := ctxTimeout(t, time.Minute)
	c := e.start(node.ContainerSpec{Name: e.name("pid1"), Image: shellImage, Cmd: "echo up; exec sleep 600"})
	logs, cancel := context.WithCancel(ctx)
	defer cancel()
	lines, err := e.Logs(logs, c.ID, node.LogOptions{Follow: true})
	if err != nil {
		t.Fatal(err)
	}
	if l, ok := <-lines; !ok || l.Text != "up" {
		t.Fatalf("the app's first line = %q, %v", l.Text, ok)
	}
	cancel()
	began := time.Now()
	if err := e.Stop(ctx, c.ID, 20*time.Second); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(began); d > 5*time.Second {
		t.Errorf("stop took %s: SIGTERM never reached the app", d)
	}
}
