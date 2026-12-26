//go:build integration

package core

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/netip"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/volume"
	"github.com/moby/moby/client"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/config"
	"github.com/NordTempo/tempoDock/internal/core/jobrun"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/node/docker"
	"github.com/NordTempo/tempoDock/internal/node/fake"
	"github.com/NordTempo/tempoDock/internal/restic"
	"github.com/NordTempo/tempoDock/internal/secrets"
	"github.com/NordTempo/tempoDock/internal/store"
)

// A container without a port is healthy once it stayed up this long; a
// second proves the same as production's five.
func init() { healthGrace = time.Second }

// Core against a real Docker Engine. Routing is a no-op (no Caddy needed)
// and builds are unsupported; image deploys only.

type noProxy struct{}

func (noProxy) ApplyRoutes(context.Context, []node.Route, []node.Certificate) error { return nil }
func (noProxy) CheckDomain(context.Context, string, string) (node.DomainCheck, error) {
	return node.DomainCheck{}, nil
}
func (noProxy) Forward(context.Context, int) (net.Listener, error) {
	return nil, errors.New("no forwarding in this test")
}
func (noProxy) EnsureTunnel(context.Context, *node.TunnelSpec) error { return nil }
func (noProxy) OpenRequests(context.Context, []string) (int, error)  { return 0, nil }

// noStats keeps the minute statistics tick from sampling (and from calling
// a nil Stats) during these tests.
type noStats struct{}

func (noStats) HostStats(context.Context) (node.HostStats, error) {
	return node.HostStats{}, errors.New("no stats in this test")
}

func (noStats) ContainerStats(context.Context, []string) ([]node.ContainerStats, error) {
	return nil, nil
}

func (noStats) DrainTraffic(context.Context) ([]node.HostTraffic, error) { return nil, nil }

type noBuilder struct{}

func (noBuilder) Build(context.Context, node.BuildRequest) (node.Built, error) {
	return node.Built{}, errors.New("no builds in this test")
}

func (noBuilder) PruneBuildCache(context.Context, int64) (node.PruneResult, error) {
	return node.PruneResult{}, nil
}

func (noBuilder) WarmBuilder(context.Context) error                            { return nil }
func (noBuilder) ConfigureBuilder(context.Context, node.BuilderSettings) error { return nil }
func (noBuilder) BuilderStatus(context.Context) (node.BuilderStatus, error) {
	return node.BuilderStatus{}, nil
}

// dockerHarness starts Core on the local Docker Engine with a temp data
// dir. DB IDs start at a random high number, so container labels and names
// (dock_p<id>_...) can't match those of another daemon on the same Docker
// host, and host ports and network subnets come from ranges of their own,
// so the tests using it run in parallel. Containers get no ongoing health
// check (dockerHarnessWithProbe gives them one).
func dockerHarness(t *testing.T) *Core {
	t.Helper()
	return dockerHarnessWithProbe(t, "")
}

// dockerHarnessWithProbe is dockerHarness with probe (a dock-probe binary
// on this host) as the runtime's probe, so containers get their ongoing
// health check (ADR 0041).
func dockerHarnessWithProbe(t *testing.T, probe string) *Core {
	t.Helper()
	return dockerHarnessWithTools(t, probe, "")
}

// dockerHarnessWithTools is dockerHarnessWithProbe with self (a dock
// binary on this host) for the sidecars and jobs that run it.
func dockerHarnessWithTools(t *testing.T, probe, self string) *Core {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	st := openTestStore(t, filepath.Join(dir, "dock.db"))
	// No image scans: the Local below has no Scanner, and a scan would
	// start once a test had been quiet for a minute (ADR 0074).
	if err := st.SetScanning(ctx, store.SetScanningParams{Scanning: 0, UpdatedBy: "test", UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	// Test databases are copies of one migrated image, so they share its
	// install ID; parallel harnesses need their own (it names the restic
	// and local backup volumes and labels everything they create).
	if _, err := st.DB.ExecContext(ctx, `UPDATE install SET install_id = lower(hex(randomblob(8)))`); err != nil {
		t.Fatal(err)
	}
	box, err := secrets.New(bytes.Repeat([]byte{7}, secrets.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	slot := harnesses.Add(1)
	rt, err := docker.New(networkPool(t))
	if err != nil {
		t.Fatal(err)
	}
	rt.Probe, rt.Self = probe, self
	cfg := config.Default()
	cfg.DataDir = dir
	// Alerts resolve the moment their condition clears, as in the unit
	// harness (newHarness, ADR 0097).
	cfg.Alerts.SettleMinutes = 0
	base := freePortRange(t, slot)
	cfg.HostPorts = config.PortRange{Min: base, Max: base + 99}
	// Other tests on this Docker host use these images too: an archive's
	// prune of a test's release must leave them (ADR 0035 amendment 2).
	cfg.Retention.KeepImages = []string{"alpine:latest", "busybox:latest", "postgres:17-alpine", "traefik/whoami:latest"}
	c, err := New(ctx, Options{Config: cfg, Store: st, Secrets: box, Runtime: node.Local{Containers: rt, Builder: noBuilder{}, Proxy: noProxy{}, Stats: noStats{}, Traffic: noStats{}, Outgoing: fake.New(), Tunnel: noProxy{}, Analytics: fake.New(), Prober: fake.New(), Scanner: fake.New(), HostChecker: fake.New()}, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	id := 1_000_000 + rand.Int64N(1_000_000)*10
	for _, q := range []string{
		fmt.Sprintf(`INSERT INTO projects (id, org_id, name) VALUES (%d, 1, 'seed')`, id),
		fmt.Sprintf(`INSERT INTO environments (id, project_id, name, server_id) VALUES (%d, %d, 'seed', %d)`, id, id, c.localID),
		fmt.Sprintf(`INSERT INTO services (id, environment_id, name) VALUES (%d, %d, 'seed')`, id, id),
		fmt.Sprintf(`INSERT INTO releases (id, service_id, number, status, source, config, created_by) VALUES (%d, %d, 1, 'failed', 'image', x'00', 'seed')`, id, id),
	} {
		if _, err := st.DB.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	// No scheduled backup or drill runs beside the test's own, whatever
	// the time is. Opening the repository makes the settings row.
	set, err := c.backupSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.repoOf(ctx, set); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.ExecContext(ctx, `UPDATE backup_settings SET hour = ?`, time.Now().Add(12*time.Hour).Hour()); err != nil {
		t.Fatal(err)
	}
	if err := c.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		waitDeploys(c)
		c.Close()
		removeInstall(t, c.install)
		_ = st.Close()
		_ = rt.Close()
	})
	return c
}

// waitDeploys waits up to 15 seconds for c's deploys to end. Docker finishes
// creating a container whose caller was cancelled, so a deploy cut off by
// Close can leave one that appears after removeInstall is done.
func waitDeploys(c *Core) {
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		c.deploys.mu.Lock()
		running := len(c.deploys.runs)
		c.deploys.mu.Unlock()
		if running == 0 {
			return
		}
	}
}

// removeInstall removes every container, network and volume labelled with
// install, a test harness's own install ID, and fails the test when one
// stays behind. A container can still appear after the first list (see
// waitDeploys), so each try at a network or volume removes the containers
// there are by then.
func removeInstall(t *testing.T, install string) {
	t.Helper()
	cli, err := client.New(client.FromEnv)
	if err != nil {
		t.Errorf("clean up install %s: %v", install, err)
		return
	}
	defer func() { _ = cli.Close() }()
	ctx := context.Background()
	mine := client.Filters{}.Add("label", node.LabelControlPlane+"="+install)
	removeContainers := func() {
		ctrs, err := cli.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: mine})
		if err != nil {
			t.Errorf("list containers of install %s: %v", install, err)
		}
		for _, ct := range ctrs.Items {
			removeResource(t, "container "+ct.ID, func() error {
				_, err := cli.ContainerRemove(ctx, ct.ID, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true})
				return err
			})
		}
	}
	removeContainers()
	nets, err := cli.NetworkList(ctx, client.NetworkListOptions{Filters: mine})
	if err != nil {
		t.Errorf("list networks of install %s: %v", install, err)
	}
	for _, n := range nets.Items {
		removeResource(t, "network "+n.Name, func() error {
			removeContainers()
			_, err := cli.NetworkRemove(ctx, n.ID, client.NetworkRemoveOptions{})
			return err
		})
	}
	vols, err := cli.VolumeList(ctx, client.VolumeListOptions{Filters: mine})
	if err != nil {
		t.Errorf("list volumes of install %s: %v", install, err)
	}
	for _, v := range vols.Items {
		removeResource(t, "volume "+v.Name, func() error {
			removeContainers()
			_, err := cli.VolumeRemove(ctx, v.Name, client.VolumeRemoveOptions{Force: true})
			return err
		})
	}
}

// removeResource calls remove until what is gone, and fails the test if
// it isn't within ten seconds: Docker stops listing a container before it
// lets go of the container's networks and volumes.
func removeResource(t *testing.T, what string, remove func() error) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		err := remove()
		if err == nil || cerrdefs.IsNotFound(err) {
			return
		}
		if time.Now().After(deadline) {
			t.Errorf("%s is left behind: %v", what, err)
			return
		}
	}
}

func waitRelease(t *testing.T, c *Core, ref ServiceRef, number int64) apitypes.Release {
	t.Helper()
	deadline := time.Now().Add(3 * time.Minute)
	for {
		rel, err := c.GetRelease(context.Background(), testSystem, ref, number)
		if err != nil {
			t.Fatal(err)
		}
		if rel.Status.Done() {
			if rel.Diagnosis != nil {
				logContainer(t, c, ref, rel.Diagnosis.ID)
			}
			return rel
		}
		if time.Now().After(deadline) {
			t.Fatalf("release %d of %s stuck in %s", number, ref, rel.Status)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// logContainer adds the last lines of a failed release's container to the
// test's log, which go test prints when the test fails.
func logContainer(t *testing.T, c *Core, ref ServiceRef, diagnosis int64) {
	t.Helper()
	d, err := c.GetDiagnosis(context.Background(), testSystem, ref, diagnosis)
	if err != nil {
		t.Logf("diagnosis of %s: %v", ref, err)
		return
	}
	for _, l := range d.ContainerTail {
		t.Logf("%s: %s", ref, l.Text)
	}
}

// Docker's die and destroy events for containers the daemon stops itself
// (stateful recreate, archive) are not drift.
func TestIntegrationOwnRemovalsAreNotDrift(t *testing.T) {
	t.Parallel()
	c := dockerHarness(t)
	ctx := context.Background()
	project := fmt.Sprintf("it-%d", time.Now().UnixNano()%1_000_000)
	if _, err := c.CreateProject(ctx, testSystem, apitypes.CreateProjectRequest{Name: project}); err != nil {
		t.Fatal(err)
	}
	db := ServiceRef{project, "production", "db"}
	if _, err := c.CreateService(ctx, testSystem, db.Env(), apitypes.CreateServiceRequest{Name: "db", StartCommand: "trap 'exit 0' TERM; while true; do sleep 1; done", HealthCheckTimeoutSeconds: 20}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.AddVolume(ctx, testSystem, db, apitypes.AddVolumeRequest{Name: "data", MountPath: "/data"}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		rel, err := c.DeployImage(ctx, testSystem, db, apitypes.DeployImageRequest{Image: "alpine:latest"})
		if err != nil {
			t.Fatal(err)
		}
		if r := waitRelease(t, c, db, rel.Number); r.Status != apitypes.ReleaseActive {
			t.Fatalf("release %d: %s %s", r.Number, r.Status, r.Error)
		}
	}
	if svc, _ := c.GetService(ctx, testSystem, db); svc.Status.State != apitypes.ServiceRunning {
		t.Fatalf("status after recreate = %+v", svc.Status)
	}
	if _, err := c.ArchiveService(ctx, testSystem, db); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Minute)
	for {
		c.statusMu.Lock()
		n := len(c.removing)
		c.statusMu.Unlock()
		if n == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("removed containers' events never arrived")
		}
		time.Sleep(100 * time.Millisecond)
	}
	evs, err := c.ListAudit(ctx, testSystem, AuditFilter{Project: project, Action: "reconcile.drift"})
	if err != nil || len(evs) > 0 {
		t.Fatalf("drift: %+v %v", evs, err)
	}
	// The volume is kept.
	cli, err := client.New(client.FromEnv)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cli.Close() }()
	ss, _ := c.loadService(ctx, 1, db)
	vols, _ := c.store.ListVolumes(ctx, ss.svc.ID)
	if _, err := cli.VolumeInspect(ctx, vols[0].DockerName, client.VolumeInspectOptions{}); err != nil {
		t.Fatalf("volume gone: %v", err)
	}
}

// Per-run state of dockerHarness: harnesses counts them (each gets its own
// port range), portStart is this run's first port range, and networkPools
// holds the /20s of 10.213.0.0/16 no running test has.
var (
	harnesses    atomic.Int64
	portStart    = rand.Int64N(110)
	networkPools = func() chan netip.Prefix {
		pools := make(chan netip.Prefix, 16)
		for i := range byte(16) {
			pools <- netip.PrefixFrom(netip.AddrFrom4([4]byte{10, 213, i * 16, 0}), 20)
		}
		return pools
	}()
)

// networkPool is a range for t's runtime to make networks in, which no
// other test has until t's cleanups have run. It waits while all are taken,
// so call it once per test, and not in a parent whose parallel subtests
// call it too. Call it before registering the cleanup that removes the
// networks: cleanups run last first.
func networkPool(t *testing.T) netip.Prefix {
	t.Helper()
	pool := <-networkPools
	t.Cleanup(func() { networkPools <- pool })
	return pool
}

// freePortRange picks 100 host ports below Linux's ephemeral range (32768+),
// where outgoing connections can't take them, and checks the first ones are
// free right now.
func freePortRange(t *testing.T, slot int64) int {
	t.Helper()
	for i := range 50 {
		// Harnesses in one run take different ranges (their tests run in
		// parallel), retrying 16 ranges on, past the other harnesses'.
		base := 21000 + int((portStart+slot+int64(i)*16)%110)*100
		free := true
		for p := base; p < base+20 && free; p++ {
			l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p))
			if err != nil {
				free = false
				continue
			}
			_ = l.Close()
		}
		if free {
			return base
		}
	}
	t.Fatal("no free host port range")
	return 0
}

// lockBeforeDumps has each restic dump of c's jobs find the repository
// locked, as a check or a prune locks it, and wait for it: changing the
// password takes the same lock and holds it until its new password is
// written, which here is none, so it refuses and changes nothing. No other
// job may use the repository.
func lockBeforeDumps(t *testing.T, c *Core) {
	t.Helper()
	beforeRestic(t, c, `case " $* " in *" dump "*)
  pw="$(mktemp -u)"
  mkfifo "$pw"
  { "$real" key passwd --new-password-file "$pw"; cat "$pw"; } >/dev/null 2>&1 &
  exec 3>"$pw"
  [ -n "$("$real" --no-lock list locks)" ] || { echo "the test couldn't lock the repository" >&2; exit 1; }
  sleep 3 >/dev/null 2>&1 &
  exec 3>&- ;;
esac`)
}

// beforeRestic has c's jobs run script, in sh, before each restic call: "$@"
// is the call and $real the restic it then goes to. Another call replaces
// the script. Call it once a backup has installed restic.
func beforeRestic(t *testing.T, c *Core, script string) {
	t.Helper()
	cli, err := client.New(client.FromEnv)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cli.Close() }()
	ctx := context.Background()
	vols, err := cli.VolumeList(ctx, client.VolumeListOptions{Filters: client.Filters{}.Add("label", node.LabelControlPlane+"="+c.install)})
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(vols.Items, func(v volume.Volume) bool { return jobrun.ToolVolume(v.Name) })
	if i < 0 {
		t.Fatal("no backup has installed restic yet")
	}
	res, err := c.rt.RunJob(ctx, node.JobSpec{
		Name: fmt.Sprintf("dock_it_restic_%d", time.Now().UnixNano()), Image: c.cfg.Backup.ResticImage,
		Labels: node.Labels{ControlPlane: c.install}, Mounts: []node.Mount{{Volume: vols.Items[i].Name, Path: restic.BinDir}},
		Script: `set -eu
cd ` + restic.BinDir + `
[ -f restic.real ] || mv restic restic.real
cat >restic <<'EOF'
#!/bin/sh
real="$0.real"
` + script + `
exec "$real" "$@"
EOF
chmod 755 restic`,
	})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("wrap restic: %v %+v", err, res)
	}
}
