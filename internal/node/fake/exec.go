package fake

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"

	"github.com/NordTempo/tempoDock/internal/node"
)

// Exec implements node.Containers, recorded as "exec <id> <cmd...>". Like
// the real runtime it only runs in a running app container whose labels
// match. With Stdin it is `cat` (the input comes back as output, until its
// end or ctx's); without, it prints "<cmd...>" and exits 0. A command
// "exit N" exits N.
func (r *Runtime) Exec(ctx context.Context, req node.ExecRequest) (int, error) {
	r.mu.Lock()
	c, ok := r.containers[req.ContainerID]
	var labels node.Labels
	var state node.ContainerState
	if ok {
		labels, state = c.Labels, c.State
	}
	r.op("exec %s %s", req.ContainerID, strings.Join(req.Cmd, " "))
	r.mu.Unlock()
	switch {
	case !ok || labels.Service == "" || !labels.Matches(req.Labels):
		return 0, fmt.Errorf("container %s: %w", req.ContainerID, node.ErrNotFound)
	case state != node.StateRunning:
		return 0, fmt.Errorf("container %s: %w", req.ContainerID, node.ErrNotRunning)
	case req.Stream == nil || req.Stream.Stdout == nil:
		return 0, errors.New("fake: exec needs a stream")
	}
	st := req.Stream
	if len(req.Cmd) == 2 && req.Cmd[0] == "exit" {
		n, _ := strconv.Atoi(req.Cmd[1])
		return n, nil
	}
	if st.Stdin == nil {
		_, err := fmt.Fprintln(st.Stdout, strings.Join(req.Cmd, " "))
		return 0, err
	}
	return echo(ctx, st)
}

// HostShell implements node.Containers, recorded as "host-shell
// <image>". With Stdin it is `cat`, as Exec is; without, it prints
// "root shell" and exits 0.
func (r *Runtime) HostShell(ctx context.Context, req node.HostShellRequest) (int, error) {
	r.mu.Lock()
	r.op("host-shell %s", req.Image)
	r.mu.Unlock()
	if req.Stream == nil || req.Stream.Stdout == nil || req.Session == "" {
		return 0, errors.New("fake: a host shell needs a session and a stream")
	}
	if req.Stream.Stdin == nil {
		_, err := fmt.Fprintln(req.Stream.Stdout, "root shell")
		return 0, err
	}
	return echo(ctx, req.Stream)
}

// echo copies st's input to its output until the input ends or ctx does.
// ctx ending while an output write blocks returns only once that write
// does, as over the node link.
func echo(ctx context.Context, st *node.JobStream) (int, error) {
	var mu sync.Mutex
	writing, ended := false, false
	done := make(chan error, 1)
	go func() {
		buf := make([]byte, 32<<10)
		for {
			n, err := st.Stdin.Read(buf)
			if n > 0 {
				mu.Lock()
				if ended {
					mu.Unlock()
					done <- nil
					return
				}
				writing = true
				mu.Unlock()
				_, werr := st.Stdout.Write(buf[:n])
				mu.Lock()
				writing = false
				stop := ended
				mu.Unlock()
				if werr != nil {
					done <- werr
					return
				}
				if stop {
					done <- nil
					return
				}
			}
			if err != nil {
				if errors.Is(err, io.EOF) {
					err = nil
				}
				done <- err
				return
			}
		}
	}()
	select {
	case err := <-done:
		return 0, err
	case <-ctx.Done():
		mu.Lock()
		ended = true
		wait := writing
		mu.Unlock()
		if wait {
			if err := <-done; err != nil {
				return 0, errors.Join(ctx.Err(), err)
			}
		}
		return 0, ctx.Err()
	}
}
