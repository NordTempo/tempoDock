package docker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/events"
	"github.com/moby/moby/client"

	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/node/pgready"
)

const (
	defaultInterval = time.Second
	probeTimeout    = 5 * time.Second

	tcpSettle = 50 * time.Millisecond
)

var probeBackoff = [...]time.Duration{50 * time.Millisecond, 100 * time.Millisecond, 200 * time.Millisecond, 400 * time.Millisecond}

func probeDelay(n int, interval time.Duration) time.Duration {
	if n < len(probeBackoff) {
		return min(probeBackoff[n], interval)
	}
	return interval
}

// HealthCheck waits until c passes hc (see node.HealthCheck). It probes at
// once, then backs off from 50 ms to hc.Interval (probeBackoff). It fails fast
// if the container exits or restarts while being checked, a probe still
// waiting for its answer included; c.RestartCount is the baseline for
// detecting restarts. The container's state is checked
// before anything else, so an app that exits right away is reported as
// exited, not as missing a port (an exited container publishes none).
func (r *Runtime) HealthCheck(ctx context.Context, c node.Container, hc node.HealthCheck) error {
	parent := ctx
	if hc.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, hc.Timeout)
		defer cancel()
	}
	interval := hc.Interval
	if interval <= 0 {
		interval = defaultInterval
	}

	checking, stop := context.WithCancel(ctx)
	defer stop()
	var since string
	if !c.StartedAt.IsZero() {
		since = fmt.Sprintf("%d.%09d", c.StartedAt.Unix(), c.StartedAt.Nanosecond())
	}
	sub := r.cli.Events(checking, client.EventsListOptions{Since: since, Filters: client.Filters{}.
		Add("type", "container").
		Add("container", c.ID).
		Add("event", "die", "oom")})
	evs, evErrs := sub.Messages, sub.Err
	oom := false

	timer := time.NewTimer(interval)
	timer.Stop()
	defer timer.Stop()

	var lastErr error
	for attempt := 0; ; attempt++ {
		var probed chan error
		st, err := r.inspect(ctx, c.ID)
		if err != nil {
			if ctx.Err() == nil {
				return err
			}
		} else {
			if err := crashed(st, c.RestartCount, oom); err != nil {

				if errors.Is(err, errRestarted) && evs != nil {
					if code, died, oom := awaitDie(ctx, evs, oom); died || oom {
						return node.ExitedError(code, oom, memoryLimit(st))
					}
				}
				return err
			}
			cur := toContainer(st)
			if hc.Path != "" && cur.HostPort == 0 {
				return errors.New("health check path is set but the container publishes no port")
			}
			probed = make(chan error, 1)
			go func() {
				if hc.Path == "" && hc.Port != 0 {
					probed <- r.probeNetwork(checking, st, hc.Port, hc.Kind)
				} else {
					probed <- probe(checking, cur, hc)
				}
			}()
		}

		for next := false; !next; {
			select {
			case lastErr = <-probed:
				if lastErr == nil {
					return nil
				}
				probed = nil
				timer.Reset(probeDelay(attempt, interval))
			case <-timer.C:
				next = true
			case <-ctx.Done():
				if parent.Err() != nil {
					return parent.Err()
				}
				if probed != nil {
					if lastErr = <-probed; lastErr == nil {
						return nil
					}
				}
				if lastErr != nil {
					return fmt.Errorf("health check timed out after %s: %w", hc.Timeout, lastErr)
				}
				return fmt.Errorf("health check timed out after %s", hc.Timeout)
			case ev := <-evs:
				if ev.Action == "oom" {
					oom = true
					continue
				}
				code, _ := strconv.Atoi(ev.Actor.Attributes["exitCode"])
				st, err := r.inspect(ctx, c.ID)
				oom = oom || err == nil && st.State != nil && st.State.OOMKilled
				if !oom && code == oomExitCode {

					oom = awaitOOM(ctx, evs)
				}
				return node.ExitedError(code, oom, memoryLimit(st))
			case err := <-evErrs:

				if ctx.Err() == nil {
					slog.Debug("health check event stream failed", "container", c.ID, "err", err)
				}
				evs, evErrs = nil, nil
			}
		}
	}
}

const oomExitCode = 137

func awaitOOM(ctx context.Context, evs <-chan events.Message) bool {
	t := time.NewTimer(500 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case ev := <-evs:
			if ev.Action == "oom" {
				return true
			}
		case <-t.C:
			return false
		case <-ctx.Done():
			return false
		}
	}
}

func awaitDie(ctx context.Context, evs <-chan events.Message, oom bool) (code int, died, oomSeen bool) {
	t := time.NewTimer(500 * time.Millisecond)
	defer t.Stop()

	for !died || (!oom && code == oomExitCode) {
		select {
		case ev := <-evs:
			switch ev.Action {
			case "oom":
				oom = true
			case "die":
				code, _ = strconv.Atoi(ev.Actor.Attributes["exitCode"])
				died = true
			default:
			}
		case <-t.C:
			return code, died, oom
		case <-ctx.Done():
			return code, died, oom
		}
	}
	return code, died, oom
}

func memoryLimit(st container.InspectResponse) int64 {
	if st.HostConfig == nil {
		return 0
	}
	return st.HostConfig.Memory
}

func crashed(st container.InspectResponse, baseRestarts int, oom bool) error {
	s := st.State
	if s == nil {
		return nil
	}
	switch s.Status {
	case container.StateExited, container.StateDead, container.StateRestarting:
		return node.ExitedError(s.ExitCode, oom || s.OOMKilled, memoryLimit(st))
	case container.StateRemoving:
		return errors.New("container was removed during health check")
	default:
	}
	if st.RestartCount > baseRestarts {
		if oom {
			return node.ExitedError(oomExitCode, true, memoryLimit(st))
		}
		return errRestarted
	}
	return nil
}

func probe(ctx context.Context, c node.Container, hc node.HealthCheck) error {
	switch {
	case hc.Path != "":
		return probeHTTP(ctx, fmt.Sprintf("http://127.0.0.1:%d%s", c.HostPort, hc.Path))
	case c.HostPort != 0:
		return probeTCP(ctx, c.HostPort)
	default:
		if c.State != node.StateRunning {
			return fmt.Errorf("container is %s", c.State)
		}
		if up := time.Since(c.StartedAt); up < hc.Grace {
			return fmt.Errorf("container has been running for %s, needs %s", up.Round(time.Second), hc.Grace)
		}
		return nil
	}
}

var healthClient = &http.Client{
	Timeout: probeTimeout,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

func probeHTTP(ctx context.Context, target string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return err
	}
	resp, err := healthClient.Do(req)
	if err != nil {
		return fmt.Errorf("GET %s: %w", target, unwrapURLError(err))
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 400 {
		return fmt.Errorf("GET %s returned %s", target, resp.Status)
	}
	return nil
}

func (r *Runtime) probeNetwork(ctx context.Context, st container.InspectResponse, port int, kind node.HealthKind) error {
	addr, err := r.envAddr(ctx, st, node.LabelsFrom(st.Config.Labels))
	if err != nil {
		return err
	}
	target := netip.AddrPortFrom(addr, uint16(port)).String()
	d := net.Dialer{Timeout: probeTimeout}
	conn, err := d.DialContext(ctx, "tcp", target)
	if err != nil {
		return fmt.Errorf("connect to port %d: %w", port, err)
	}
	defer func() { _ = conn.Close() }()
	if kind != node.HealthPostgres {
		return nil
	}
	_ = conn.SetDeadline(time.Now().Add(probeTimeout))
	if err := pgready.Check(conn); err != nil {
		return fmt.Errorf("PostgreSQL on port %d: %w", port, err)
	}
	return nil
}

func probeTCP(ctx context.Context, port int) error {
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	d := net.Dialer{Timeout: probeTimeout}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return fmt.Errorf("connect to %s: %w", addr, err)
	}
	defer func() { _ = conn.Close() }()

	_ = conn.SetReadDeadline(time.Now().Add(tcpSettle))
	if _, err := conn.Read(make([]byte, 1)); err != nil && !errors.Is(err, os.ErrDeadlineExceeded) {
		return fmt.Errorf("connect to %s: connection closed, is the app listening on the container port?", addr)
	}
	return nil
}

func unwrapURLError(err error) error {
	if ue, ok := errors.AsType[*url.Error](err); ok {
		return ue.Err
	}
	return err
}
