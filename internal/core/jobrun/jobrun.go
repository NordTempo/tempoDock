// Package jobrun runs Dock's own one-off job containers on a server:
// backups, restores and checks with restic (and rclone for SFTP and
// WebDAV storage), and the images other jobs need. It installs each tool
// once per server into a volume the jobs mount read-only, and tells the
// alerts when backup storage stops or starts answering.
package jobrun

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/core/oneline"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/restic"
	"github.com/NordTempo/tempoDock/internal/store"
)

// MemoryMB is the memory a job container gets.
const MemoryMB = 768

// Host is what a Runner needs from the rest of Dock.
type Host interface {
	// NodeErr is err from a server's runtime as Dock reports it: offline
	// when the server went away.
	NodeErr(serverID int64, err error) error
	// ConnectionFailed raises the connection alert key for conn;
	// ConnectionWorks resolves it.
	ConnectionFailed(ctx context.Context, key, conn, title, msg, command string)
	ConnectionWorks(ctx context.Context, key string)
}

// Deps is what New needs.
type Deps struct {
	Store *store.Store
	Host  Host
	// Install is this control plane's install ID, which names its job
	// network, local repository volume and tool volumes.
	Install string
	// ResticImage and RcloneImage are the images the tools are copied
	// out of.
	ResticImage, RcloneImage string
}

// Runner runs job containers.
type Runner struct {
	d     Deps
	mu    sync.Mutex
	tools map[toolVolume]bool
	locks map[any]chan struct{}
}

// New returns a Runner.
func New(d Deps) *Runner {
	return &Runner{d: d, tools: map[toolVolume]bool{}, locks: map[any]chan struct{}{}}
}

// Restic runs spec on the server with restic (and rclone when its
// storage needs it) mounted, the local repository's volume when repo is
// local, and a job network unless spec names one. It answers what the
// job printed, its secrets unmasked (Mask); a job that couldn't reach the
// storage raises its connection alert, and one that ran resolves it.
func (r *Runner) Restic(ctx context.Context, serverID int64, rt node.Runtime, repo restic.Repo, spec node.JobSpec) (string, error) {
	tools := []jobTool{r.resticTool()}
	if restic.UsesRclone(spec.Env) {
		tools = append(tools, r.rcloneTool())
	}
	for _, t := range tools {
		m, err := r.ensureTool(ctx, serverID, rt, t)
		if err != nil {
			return "", err
		}
		spec.Mounts = append(spec.Mounts, m)
	}
	if repo.Local() {
		vol := r.LocalRepoVolume()
		if err := rt.EnsureVolume(ctx, vol, node.Labels{ControlPlane: r.d.Install}); err != nil {
			return "", fmt.Errorf("create the local backup volume: %w", r.d.Host.NodeErr(serverID, err))
		}
		spec.Mounts = append(spec.Mounts, node.Mount{Volume: vol, Path: restic.LocalPath})
	}

	netLabels := node.Labels{ControlPlane: r.d.Install, Project: spec.Labels.Project, Environment: spec.Labels.Environment}
	if spec.Network == "" {
		spec.Network, netLabels = r.network(), node.Labels{ControlPlane: r.d.Install}
	}
	if err := rt.EnsureNetwork(ctx, spec.Network, netLabels); err != nil {
		return "", r.d.Host.NodeErr(serverID, err)
	}
	if err := r.EnsureImage(ctx, serverID, rt, spec.Image); err != nil {
		return "", err
	}
	spec.Resources = node.Resources{MemoryBytes: MemoryMB << 20, NanoCPUs: 1e9}
	res, err := rt.RunJob(ctx, spec)
	if err != nil {
		return res.Output, r.d.Host.NodeErr(serverID, err)
	}
	storage, said := "storage:"+repo.URL, Mask(spec.Env, res.Output)
	if res.ExitCode == restic.UnreachableExit {
		if text := Output(said); text != "" {
			err := errors.New(strings.TrimPrefix(text, "dock: "))
			if !repo.Local() {
				where := "a server"
				if srv, gerr := r.d.Store.GetServer(ctx, serverID); gerr == nil {
					where = "server " + srv.Name
				}
				r.d.Host.ConnectionFailed(ctx, storage, storage, "Backup storage "+repo.URL+" can't be reached",
					fmt.Sprintf("A backup job on %s got no answer from it: %v. Backups and restores there fail until it answers; check the storage and its credentials with `dock storage`.", where, err), "dock storage")
			}
			return res.Output, err
		}
	}
	if res.ExitCode != 0 {
		return res.Output, fmt.Errorf("exit code %d%s", res.ExitCode, WithOutput(said))
	}
	if !repo.Local() {
		r.d.Host.ConnectionWorks(ctx, storage)
	}
	return res.Output, nil
}

// Backup runs spec, a job that backs up to repo, as Restic does, first
// creating the repository if it doesn't exist. Backups that start at the
// same moment create it once.
func (r *Runner) Backup(ctx context.Context, serverID int64, rt node.Runtime, repo restic.Repo, spec node.JobSpec) (string, error) {
	out, err := r.setUp(ctx, serverID, rt, repo, spec, restic.FindScript)
	if err == nil && strings.Contains(out, restic.RepoMissing) {
		out, err = r.createRepo(ctx, serverID, rt, repo, spec)
	}
	if err != nil {
		return out, err
	}
	return r.Restic(ctx, serverID, rt, repo, spec)
}

// repoKey is one repository: a local one is its server's own.
type repoKey struct {
	server int64
	url    string
}

func (r *Runner) createRepo(ctx context.Context, serverID int64, rt node.Runtime, repo restic.Repo, spec node.JobSpec) (string, error) {
	key := repoKey{url: repo.URL}
	if repo.Local() {
		key.server = serverID
	}
	release, err := r.hold(ctx, key)
	if err != nil {
		return "", err
	}
	defer release()
	return r.setUp(ctx, serverID, rt, repo, spec, restic.CreateScript)
}

func (r *Runner) setUp(ctx context.Context, serverID int64, rt node.Runtime, repo restic.Repo, spec node.JobSpec, script string) (string, error) {
	return r.Restic(ctx, serverID, rt, repo, node.JobSpec{
		Name: fmt.Sprintf("dock_restic_repo_%d", time.Now().UnixNano()), Image: r.d.ResticImage, Labels: spec.Labels, Network: spec.Network,
		Env: repo.Env(), Script: script,
	})
}

// hold waits until nothing else holds key, a repoKey or toolVolume, and
// answers its release; an error says ctx ended first.
func (r *Runner) hold(ctx context.Context, key any) (release func(), err error) {
	r.mu.Lock()
	lock := r.locks[key]
	if lock == nil {
		lock = make(chan struct{}, 1)
		r.locks[key] = lock
	}
	r.mu.Unlock()
	select {
	case lock <- struct{}{}:
		return func() { <-lock }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// EnsureImage pulls image onto the server unless it has it.
func (r *Runner) EnsureImage(ctx context.Context, serverID int64, rt node.Runtime, image string) error {
	ok, err := rt.HasImage(ctx, image)
	if err != nil || ok {
		return r.d.Host.NodeErr(serverID, err)
	}
	if _, err := rt.Pull(ctx, image, io.Discard); err != nil {
		return fmt.Errorf("pull %s: %w", image, r.d.Host.NodeErr(serverID, err))
	}
	return nil
}

// LocalRepoVolume is the volume a local backup repository lives in on
// each server.
func (r *Runner) LocalRepoVolume() string {
	sum := sha256.Sum256([]byte(r.d.Install))
	return restic.LocalVolumePrefix + hex.EncodeToString(sum[:4])
}

func (r *Runner) network() string {
	sum := sha256.Sum256([]byte(r.d.Install))
	return "dock_jobs_" + hex.EncodeToString(sum[:4])
}

// Output is the line of a job's output worth showing: its error, cut
// to fit.
func Output(out string) string { return oneline.Clean(restic.ErrorText(out), 2048) }

// WithOutput is Output after a colon, to end a sentence with; empty when
// the job said nothing worth showing.
func WithOutput(out string) string {
	if text := Output(out); text != "" {
		return ": " + text
	}
	return ""
}

const (
	resticVolumePrefix = "dock_restic_"
	rcloneVolumePrefix = "dock_rclone_"
)

// ToolVolume reports whether a volume named name holds a job tool.
func ToolVolume(name string) bool {
	return strings.HasPrefix(name, resticVolumePrefix) || strings.HasPrefix(name, rcloneVolumePrefix)
}

// A job tool: a binary copied out of its image into a per-server volume
// once, and mounted read-only into the jobs that need it (restic in
// every backup job, rclone in those reaching SFTP or WebDAV).
type jobTool struct {
	name, image, volumePrefix, dir, install string
}

func (r *Runner) resticTool() jobTool {
	return jobTool{"restic", r.d.ResticImage, resticVolumePrefix, restic.BinDir, restic.InstallScript}
}

func (r *Runner) rcloneTool() jobTool {
	return jobTool{"rclone", r.d.RcloneImage, rcloneVolumePrefix, restic.RcloneDir, restic.RcloneInstallScript}
}

type toolVolume struct {
	server int64
	volume string
}

// ensureTool installs t on the server if this daemon hasn't yet and
// answers the mount for it.
func (r *Runner) ensureTool(ctx context.Context, serverID int64, rt node.Runtime, t jobTool) (node.Mount, error) {
	sum := sha256.Sum256([]byte(r.d.Install + "\x00" + t.image))
	vol := t.volumePrefix + hex.EncodeToString(sum[:6])
	mount := node.Mount{Volume: vol, Path: t.dir, ReadOnly: true}
	key := toolVolume{serverID, vol}
	release, err := r.hold(ctx, key)
	if err != nil {
		return mount, err
	}
	defer release()
	r.mu.Lock()
	ready := r.tools[key]
	r.mu.Unlock()
	if ready {
		return mount, nil
	}
	labels := node.Labels{ControlPlane: r.d.Install}
	if err := rt.EnsureVolume(ctx, vol, labels); err != nil {
		return mount, fmt.Errorf("create the %s volume: %w", t.name, r.d.Host.NodeErr(serverID, err))
	}
	if err := r.EnsureImage(ctx, serverID, rt, t.image); err != nil {
		return mount, err
	}
	res, err := rt.RunJob(ctx, node.JobSpec{
		Name: fmt.Sprintf("dock_%s_install_%d", t.name, time.Now().UnixNano()), Image: t.image, Labels: labels,
		Script: t.install, Mounts: []node.Mount{{Volume: vol, Path: t.dir}},
	})
	if err != nil {
		return mount, fmt.Errorf("install %s: %w", t.name, r.d.Host.NodeErr(serverID, err))
	}
	if res.ExitCode != 0 {
		return mount, fmt.Errorf("install %s: exit code %d%s", t.name, res.ExitCode, WithOutput(res.Output))
	}
	r.mu.Lock()
	r.tools[key] = true
	r.mu.Unlock()
	return mount, nil
}
