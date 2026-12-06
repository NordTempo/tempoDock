package build

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	bkclient "github.com/moby/buildkit/client"
	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/client"

	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/node/docker"
)

const (
	// ContainerName is the BuildKit container on a builder server, running
	// while there is building to do (idle.go).
	ContainerName = "dock-buildkit"
	// CacheVolume holds BuildKit's state and build cache across restarts.
	CacheVolume = node.BuildCacheVolume

	labelConfig = "dock.buildkit.config"

	roleBuildKit = node.RoleBuildKit

	cpuShares = 256
)

func (b *Builder) ensureDaemon(ctx context.Context, logs io.Writer) (*bkclient.Client, error) {
	select {
	case b.daemon <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-b.daemon }()
	c := b.capsNow()
	want := fmt.Sprintf("%s mem=%dMB cpus=%g", b.cfg.Image, c.memoryMB, c.cpuCap())
	if b.Network != "" {
		want += " net=" + b.Network
	}
	if b.Owner != "" {

		want += " owner=" + b.Owner
	}
	if b.Probe != "" && b.RelayDir != "" {
		want += " relay"
	}
	mem := int64(c.memoryMB) << 20

	inspect, err := b.docker.ContainerInspect(ctx, b.name, client.ContainerInspectOptions{})
	switch {
	case cerrdefs.IsNotFound(err):
		if err := b.createDaemon(ctx, want, c, logs); err != nil {
			return nil, err
		}
	case err != nil:
		return nil, fmt.Errorf("inspect %s: %w", b.name, err)
	default:
		ctr := inspect.Container
		if err := b.checkOwner(ctr.Config.Labels); err != nil {
			return nil, err
		}
		var problem string
		switch h := ctr.HostConfig; {
		case ctr.Config.Labels[labelConfig] != want:
			problem = "settings changed to " + want
		case h == nil || h.Memory != mem || h.MemorySwap != docker.NoSwap(mem):
			problem = "its memory limit or swap was changed"
		case ctr.State.Running:
			problem = cgroupProblem(b.readCgroupLimits(ctx), mem)
		}
		if problem == "" && ctr.State.Running {
			return b.connect(ctx)
		}
		if problem != "" {
			_, _ = fmt.Fprintf(logs, "recreating %s: %s\n", b.name, problem)

			if _, err := b.docker.ContainerRemove(ctx, b.name, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true}); err != nil {
				return nil, fmt.Errorf("remove %s: %w", b.name, err)
			}
			if err := b.createDaemon(ctx, want, c, logs); err != nil {
				return nil, err
			}
		}
	}

	if err := b.relayDir(); err != nil {
		return nil, err
	}
	if _, err := b.docker.ContainerStart(ctx, b.name, client.ContainerStartOptions{}); err != nil {
		return nil, fmt.Errorf("start %s: %w", b.name, err)
	}
	return b.connect(ctx)
}

func (b *Builder) checkOwner(labels map[string]string) error {
	if labels[node.LabelManaged] != "true" || labels[node.LabelRole] != roleBuildKit {
		return fmt.Errorf("a container named %s exists that dock didn't create; dock runs BuildKit under that name, so rename or remove that container", b.name)
	}
	if owner := labels[node.LabelOwner]; owner != "" && owner != b.Owner {
		return fmt.Errorf("the BuildKit container %s on this Docker host belongs to another dock runtime (data dir %s); "+
			"run one dock runtime per Docker host, or if that one is gone for good, remove its container with `docker rm -f %s`", b.name, owner, b.name)
	}
	return nil
}

func (b *Builder) createDaemon(ctx context.Context, configLabel string, c caps, logs io.Writer) error {
	if _, err := b.docker.ImageInspect(ctx, b.cfg.Image); cerrdefs.IsNotFound(err) {
		_, _ = fmt.Fprintf(logs, "pulling %s\n", b.cfg.Image)
		pull, err := b.docker.ImagePull(ctx, b.cfg.Image, client.ImagePullOptions{})
		if err != nil {
			return fmt.Errorf("pull %s: %w", b.cfg.Image, err)
		}
		if err := pull.Wait(ctx); err != nil {
			return fmt.Errorf("pull %s: %w", b.cfg.Image, err)
		}
	}

	labels := map[string]string{
		node.LabelManaged: "true",
		node.LabelRole:    roleBuildKit,
	}
	if err := b.relayDir(); err != nil {
		return err
	}
	if _, err := b.docker.VolumeCreate(ctx, client.VolumeCreateOptions{Name: b.cacheVolume, Labels: labels}); err != nil {
		return fmt.Errorf("create volume %s: %w", b.cacheVolume, err)
	}
	labels[labelConfig] = configLabel
	if b.Owner != "" {
		labels[node.LabelOwner] = b.Owner
	}

	mem := int64(c.memoryMB) << 20
	_, err := b.docker.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name: b.name,
		Config: &container.Config{
			Image:  b.cfg.Image,
			Labels: labels,
		},
		HostConfig: &container.HostConfig{

			Privileged:    true,
			NetworkMode:   container.NetworkMode(b.Network),
			RestartPolicy: container.RestartPolicy{Name: container.RestartPolicyUnlessStopped},
			LogConfig: container.LogConfig{
				Type:   "local",
				Config: map[string]string{"max-size": "10m", "max-file": "3"},
			},
			Mounts: b.mounts(),
			Resources: container.Resources{
				Memory:     mem,
				MemorySwap: docker.NoSwap(mem),
				NanoCPUs:   int64(c.cpuCap() * 1e9),
				CPUShares:  cpuShares,
			},
		},
	})
	if err != nil {
		return fmt.Errorf("create %s: %w", b.name, err)
	}
	return nil
}

func (b *Builder) mounts() []mount.Mount {
	m := []mount.Mount{{Type: mount.TypeVolume, Source: b.cacheVolume, Target: "/var/lib/buildkit"}}
	if b.Probe != "" && b.RelayDir != "" {
		m = append(m,
			mount.Mount{Type: mount.TypeBind, Source: filepath.Dir(b.Probe), Target: relayProbeDir, ReadOnly: true},
			mount.Mount{Type: mount.TypeBind, Source: b.RelayDir, Target: relaySockDir})
	}
	return m
}

func (b *Builder) relayDir() error {
	if b.Probe == "" || b.RelayDir == "" {
		return nil
	}
	if err := os.MkdirAll(b.RelayDir, 0o700); err != nil {
		return fmt.Errorf("create the registry relay's directory: %w", err)
	}
	return nil
}

// PruneBuildCache implements node.Builder with BuildKit's prune API: cache
// records go, least recently used first, until the cache is down to
// keepBytes (MaxUsedSpace) and never below it (ReservedSpace). Records a
// running build uses stay. BuildKit is usually stopped between builds
// (idle.go), so a stopped container is started for the prune, and the idle
// stop ends it again; unless this runtime pruned since its last build,
// when there is nothing to remove.
//
// Only this runtime's own BuildKit is pruned (checkOwner): the prune runs
// over `buildctl dial-stdio` in that one container, so other BuildKit
// daemons on the host (buildx builders, Docker's own builder) and their
// caches are out of its reach.
func (b *Builder) PruneBuildCache(ctx context.Context, keepBytes int64) (node.PruneResult, error) {
	defer b.idle.hold(true)()
	mark, covered := b.idle.pruneStart()
	inspect, err := b.docker.ContainerInspect(ctx, b.name, client.ContainerInspectOptions{})
	if cerrdefs.IsNotFound(err) {
		return node.PruneResult{}, nil
	}
	if err != nil {
		return node.PruneResult{}, fmt.Errorf("inspect %s: %w", b.name, err)
	}
	if err := b.checkOwner(inspect.Container.Config.Labels); err != nil {
		return node.PruneResult{}, err
	}
	if !inspect.Container.State.Running {
		if covered {
			return node.PruneResult{}, nil
		}
		if err := b.relayDir(); err != nil {
			return node.PruneResult{}, err
		}
		if _, err := b.docker.ContainerStart(ctx, b.name, client.ContainerStartOptions{}); err != nil {
			return node.PruneResult{}, fmt.Errorf("start %s: %w", b.name, err)
		}
	}
	bk, err := b.connect(ctx)
	if err != nil {
		return node.PruneResult{}, err
	}
	defer func() { _ = bk.Close() }()
	var out node.PruneResult
	ch := make(chan bkclient.UsageInfo)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for u := range ch {
			out.Removed++
			out.ReclaimedBytes += u.Size
		}
	}()
	err = bk.Prune(ctx, ch, bkclient.WithKeepOpt(0, keepBytes, keepBytes, 0))
	close(ch)
	<-done
	if err != nil {
		return out, fmt.Errorf("prune build cache: %w", err)
	}
	b.idle.prunedAt(mark)
	return out, nil
}

const cgroupLimitsScript = `for f in memory.max memory.swap.max; do cat /sys/fs/cgroup/$f 2>/dev/null || echo unknown; done`

func (b *Builder) readCgroupLimits(ctx context.Context) string {
	conn, err := b.exec(ctx, "sh", "-c", cgroupLimitsScript)
	if err != nil {
		return ""
	}
	defer func() { _ = conn.Close() }()
	out, _ := io.ReadAll(io.LimitReader(conn, 1<<10))
	return string(out)
}

func cgroupProblem(out string, mem int64) string {
	f := strings.Fields(out)
	if len(f) != 2 || mem == 0 {
		return ""
	}
	if f[0] != "unknown" && f[0] != strconv.FormatInt(mem, 10) {
		return fmt.Sprintf("its cgroup memory.max is %s, want %d", f[0], mem)
	}
	if f[1] != "unknown" && f[1] != "0" {
		return fmt.Sprintf("its cgroup memory.swap.max is %s, want 0 (no swap)", f[1])
	}
	return ""
}

func (b *Builder) connect(ctx context.Context) (*bkclient.Client, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for {
		c, err := bkclient.New(ctx, "", bkclient.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return b.exec(ctx, "buildctl", "dial-stdio")
		}))
		if err == nil {
			if _, err = c.ListWorkers(ctx); err == nil {
				return c, nil
			}
			_ = c.Close()
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("buildkit in %s is not answering: %w", b.name, err)
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func (b *Builder) exec(ctx context.Context, cmd ...string) (net.Conn, error) {
	created, err := b.docker.ExecCreate(ctx, b.name, client.ExecCreateOptions{
		Cmd:          cmd,
		AttachStdin:  true,
		AttachStdout: true,
		AttachStderr: true,
	})
	if err != nil {
		return nil, err
	}
	attached, err := b.docker.ExecAttach(ctx, created.ID, client.ExecAttachOptions{})
	if err != nil {
		return nil, err
	}
	hr := attached.HijackedResponse
	if mt, _ := hr.MediaType(); mt == "application/vnd.docker.raw-stream" {
		return &execConn{Conn: hr.Conn, r: hr.Reader, hr: hr}, nil
	}

	pr, pw := io.Pipe()
	c := &execConn{Conn: hr.Conn, r: pr, hr: hr}
	go func() {
		_, err := stdcopy.StdCopy(pw, &c.stderr, hr.Reader)
		if err == nil && c.stderr.Len() > 0 {
			err = fmt.Errorf("%s: %s", cmd[0], strings.TrimSpace(c.stderr.String()))
		}
		pw.CloseWithError(err)
	}()
	return c, nil
}

type execConn struct {
	net.Conn
	r      io.Reader
	hr     client.HijackedResponse
	stderr bytes.Buffer
}

func (c *execConn) Read(p []byte) (int, error) { return c.r.Read(p) }

// CloseWrite closes the process's stdin.
func (c *execConn) CloseWrite() error { return c.hr.CloseWrite() }
