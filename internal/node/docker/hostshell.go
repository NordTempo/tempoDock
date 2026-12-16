package docker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"github.com/NordTempo/tempoDock/internal/node"
)

const hostShellScript = `cd /root 2>/dev/null || cd /; command -v bash >/dev/null 2>&1 && exec bash -l; exec sh -l`

// HostShell implements node.Containers: a privileged container in the
// host's PID, network, IPC and UTS namespaces whose nsenter joins PID 1's
// mount namespace too and runs the host's own shell there. With the
// host's PID namespace, containerd kills every process in the
// container's cgroup when it stops, so the force-remove at the end takes
// the session's processes with it. Its output isn't logged (log driver
// none): a root shell shows secrets.
func (r *Runtime) HostShell(ctx context.Context, req node.HostShellRequest) (int, error) {
	st := req.Stream
	if st == nil || st.Stdout == nil || req.Image == "" || req.Session == "" {
		return 0, errors.New("a host shell needs an image, a session and a stream")
	}
	labels := req.Labels.Map()
	labels[node.LabelRole] = node.RoleJob
	if owner := r.owner(); owner != "" {
		labels[node.LabelOwner] = owner
	}
	name := "dock-host-shell-" + strings.ToLower(req.Session)
	cfg := &container.Config{
		Image:       req.Image,
		Labels:      labels,
		Env:         []string{"TERM=xterm-256color", "HOME=/root"},
		Entrypoint:  []string{"nsenter", "-t", "1", "-m", "-u", "-i", "-n", "-p", "--"},
		Cmd:         []string{"/bin/sh", "-c", hostShellScript},
		Healthcheck: noHealthcheck(),
		Tty:         st.TTY, AttachStdout: true, AttachStderr: true,
		OpenStdin: st.Stdin != nil, StdinOnce: st.Stdin != nil, AttachStdin: st.Stdin != nil,
	}
	host := &container.HostConfig{
		Privileged: true, PidMode: "host", NetworkMode: "host", IpcMode: "host", UTSMode: "host",
		RestartPolicy: container.RestartPolicy{Name: container.RestartPolicyDisabled},
		LogConfig:     container.LogConfig{Type: "none"},
	}
	if st.TTY && st.Size.Cols > 0 && st.Size.Rows > 0 {
		host.ConsoleSize = [2]uint{uint(st.Size.Rows), uint(st.Size.Cols)}
	}
	created, err := r.cli.ContainerCreate(ctx, client.ContainerCreateOptions{Name: name, Config: cfg, HostConfig: host})
	if err != nil {
		return 0, fmt.Errorf("create the host shell: %w", err)
	}
	defer func() {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if _, err := r.cli.ContainerRemove(cctx, created.ID, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true}); err != nil {
			slog.Error("remove a host shell's container; it and what it started run until dock starts again", "container", created.ID, "err", err)
		}
	}()
	res, err := r.streamJob(ctx, created.ID, name, st)
	return res.ExitCode, err
}
