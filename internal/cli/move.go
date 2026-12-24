package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/spf13/cobra"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/cli/output"
)

// Moving an environment to another server (ADRs 0053 and 0063): `dock
// environment move`, also registered under `dock env`.

func newEnvironmentMoveCmd(g *globals) *cobra.Command {
	var f targetFlags
	var to string
	var hold int
	var status, detach, yes, overMemory, together bool
	cmd := &cobra.Command{
		Use:   "move [<environment>] --to <server> [--detach] [--yes] | --status",
		Short: "Move an environment to another server",
		Long: `Move an environment, with its services, volumes' data and domains, to
another server. Everything is checked first (the organization runs the
environment on that server, the server accepts its kind, both servers are online, memory, disk, images and
Cloudflare tunnels) and a move that can't work is refused before anything
changes.

Volumes copy while their services keep serving, in passes that each send
only what changed. Then requests are held for a few seconds (--max-hold,
default 30) while every service stops on the old server, the last changes
copy and are checked, and the new server starts: no write is lost, and
callers see a slow answer rather than an error. A move whose data keeps
changing too fast for that fails before anything stops. A failure before
the switch rolls back and leaves the environment where it was.

Memory is counted by the most each service used in the past week, or by
its limit until it has a week behind it, and a fifth of the new server's
stays free. --over-memory moves past that check; if the services do fill
the server, the kernel stops some of them.

Environments that share a database move together: without --together such a
move is refused and names them. Then all of them go in one move: the
database stops last and starts first, and if one fails all stay.

Domains Dock routes through Cloudflare follow by themselves; the old server
forwards the rest while it is there, and the move lists the DNS records to
change. Snapshots move along. The old volumes stay on the old server until
you remove them, as a last copy.

Waits for the move, printing each step (--detach returns once it started).
--status shows the running or latest move. Operators only, and the
environment's lock applies.`,
		Example: `  dock env move staging --to homelab
  dock env move production --to hetzner-2 --yes --detach
  dock env move staging -p docs --to homelab --together
  dock env move production --status`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if status == (to != "") {
				return usageError("pass --to <server> to move, or --status to see the latest move", "List servers with `dock server list`.")
			}
			t, s, err := lockTarget(g, f, args)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			path := t.envPath() + "/move"
			if status {
				m, err := get[apitypes.EnvironmentMove](ctx, s, path)
				if err != nil {
					return err
				}
				return g.io.Print(m, func() error { return g.printMove(m) })
			}
			if !yes {
				q := fmt.Sprintf("Move %s/%s to %s? Requests are held for a few seconds while it switches; domains not routed through Cloudflare need their DNS changed after.", t.Project, t.Environment, to)
				if err := g.io.Confirm(q, "yes"); err != nil {
					return err
				}
			}
			var w *watcher
			if !detach {
				if w, err = g.watch(ctx, s, target{Project: t.Project, Environment: t.Environment}); err != nil {
					return err
				}
				defer w.close()
			}
			m, err := send[apitypes.EnvironmentMove](ctx, s, http.MethodPost, path, apitypes.MoveEnvironmentRequest{To: to, MaxHold: hold, OverMemory: overMemory, Together: together})
			if err != nil {
				return err
			}
			if detach {
				return g.io.Print(m, func() error {
					g.io.Successf("Moving %s/%s from %s to %s", m.Project, m.Environment, m.From, m.To)
					g.io.Progressf("Follow it with `dock env move %s --status`.", m.Environment)
					return nil
				})
			}
			g.io.Progressf("Moving %s/%s from %s to %s", m.Project, m.Environment, m.From, m.To)
			if m, err = w.followMove(ctx, m); err != nil {
				if errors.Is(err, context.Canceled) {
					return &output.Error{
						Exit: output.ExitError, Message: "stopped following; the move continues on the server",
						Hint: fmt.Sprintf("Check on it with `dock env move %s --status`.", m.Environment),
					}
				}
				return err
			}
			if err := g.io.Print(m, func() error { return g.printMoveEnd(m) }); err != nil {
				return err
			}
			return moveFailure(m)
		},
	}
	f.add(cmd, needEnvironment)
	cmd.Flags().StringVar(&to, "to", "", "the server to move to (see dock server list)")
	cmd.Flags().IntVar(&hold, "max-hold", 0, "longest the move may hold requests, in seconds (default 30)")
	cmd.Flags().BoolVar(&overMemory, "over-memory", false, "move even when less than a fifth of the server's memory would stay free")
	cmd.Flags().BoolVar(&together, "together", false, "move the environments that share a database with it too")
	cmd.Flags().BoolVar(&status, "status", false, "show the running or latest move instead of starting one")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "don't ask for confirmation")
	addDetachFlag(cmd, &detach)
	return cmd
}

func moveEnded(s apitypes.MoveStatus) bool {
	return s == apitypes.MoveSucceeded || s == apitypes.MoveFailed
}

func (w *watcher) followMove(ctx context.Context, m apitypes.EnvironmentMove) (apitypes.EnvironmentMove, error) {
	p := moveProgress{io: w.g.io, step: m.Step, status: map[string]string{}}
	p.show(m)
	for !moveEnded(m.Status) {
		select {
		case <-ctx.Done():
			return m, ctx.Err()
		case ev, ok := <-w.events:
			if !ok {
				return m, &output.Error{
					Exit: output.ExitUnreachable, Message: "lost the live event stream; the move continues on the server",
					Hint: fmt.Sprintf("Check on it with `dock env move %s --status`.", m.Environment),
				}
			}
			switch ev.Type {
			case apitypes.EventEnvironmentMove:
				if ev.Move != nil && ev.Move.ID == m.ID {
					m = *ev.Move
					p.show(m)
				}
			case apitypes.EventLagged:
				t := target{Project: m.Project, Environment: m.Environment}
				if got, err := get[apitypes.EnvironmentMove](ctx, w.s, t.envPath()+"/move"); err == nil && got.ID == m.ID {
					m = got
					p.show(m)
				}
			default:
			}
		}
	}
	return m, nil
}

type moveProgress struct {
	io          *output.IO
	step        apitypes.MoveStep
	status      map[string]string
	rollingBack bool
}

func (p *moveProgress) show(m apitypes.EnvironmentMove) {
	if m.Step != p.step {
		p.step = m.Step
		if line := moveStepWords(m); line != "" {
			p.io.Progressf("%s: %s", m.Step, line)
		}
	}
	for _, sv := range m.Services {
		seen := sv.Status
		if sv.Status == "syncing" {
			seen += itoa(int64(sv.Passes))
		}
		if p.status[sv.Service] == seen {
			continue
		}
		p.status[sv.Service] = seen
		switch sv.Status {
		case "waiting":
		case "failed":
			p.io.Failf("%s: %s failed: %s", m.Step, sv.Service, sv.Error)
		case "copied":
			p.io.Progressf("%s: %s %s", m.Step, sv.Service, bytesize(sv.CopiedBytes))
		case "syncing":
			p.io.Progressf("%s: %s pass %d took %s, %s so far", m.Step, sv.Service, sv.Passes, time.Duration(sv.LastPassMS)*time.Millisecond, bytesize(sv.CopiedBytes))
		default:
			p.io.Progressf("%s: %s %s", m.Step, sv.Service, sv.Status)
		}
	}
	if m.Status == apitypes.MoveRollingBack && !p.rollingBack {
		p.rollingBack = true
		p.io.Warnf("Rolling back: %s", m.Error)
	}
}

func moveStepWords(m apitypes.EnvironmentMove) string {
	switch m.Step {
	case apitypes.MovePrepare:
		return "images, network and volumes on " + m.To
	case apitypes.MoveSync:
		return "volumes copy to " + m.To + " while " + m.From + " serves"
	case apitypes.MoveStop:
		return "requests are held, and services stop on " + m.From
	case apitypes.MoveCopy:
		return "the last changes copy to " + m.To + " and are checked"
	case apitypes.MoveStart:
		return "services start on " + m.To
	case apitypes.MoveSwitch:
		return "routes, domains and placement point at " + m.To + "; " + m.From + " forwards the rest"
	case apitypes.MoveCleanup:
		return "old containers go from " + m.From
	default:
		return ""
	}
}

func downtimeWords(m apitypes.EnvironmentMove) string {
	switch {
	case m.DowntimeFrom == nil:
		return "none"
	case m.DowntimeTo == nil:
		return "since " + m.DowntimeFrom.Local().Format(time.TimeOnly)
	}
	d := m.DowntimeTo.Sub(*m.DowntimeFrom)
	if d < 10*time.Second {
		return d.Round(100 * time.Millisecond).String()
	}
	return d.Round(time.Second).String()
}

func (g *globals) printMoveEnd(m apitypes.EnvironmentMove) error {
	if m.Status != apitypes.MoveSucceeded {
		return nil
	}
	g.io.Successf("Moved %s/%s from %s to %s; requests held %s", m.Project, m.Environment, m.From, m.To, downtimeWords(m))
	g.printMoveNotes(m)
	return nil
}

func (g *globals) printMove(m apitypes.EnvironmentMove) error {
	if err := g.io.Fields(
		"move", itoa(m.ID),
		"environment", m.Project+"/"+m.Environment,
		"from", dash(m.From),
		"to", dash(m.To),
		"status", string(m.Status),
		"step", string(m.Step),
		"held", downtimeWords(m),
		"started", ago(m.StartedAt)+" by "+m.CreatedBy,
		"finished", agoPtr(m.FinishedAt),
		"error", m.Error,
	); err != nil {
		return err
	}
	if len(m.Services) > 0 {
		_, _ = fmt.Fprintln(g.io.Out)
		t := g.io.Table("service", "stateful", "status", "copied", "passes", "error")
		for _, sv := range m.Services {
			stateful, copied, passes := "no", "-", "-"
			if sv.Stateful {
				stateful, copied, passes = "yes", bytesize(sv.CopiedBytes), itoa(int64(sv.Passes))
			}
			t.Row(sv.Service, stateful, sv.Status, copied, passes, sv.Error)
		}
		if err := t.Flush(); err != nil {
			return err
		}
	}
	g.printMoveNotes(m)
	return nil
}

func (g *globals) printMoveNotes(m apitypes.EnvironmentMove) {
	if len(m.Notes) == 0 {
		return
	}
	_, _ = fmt.Fprintln(g.io.Out, "\nLeft to do:")
	for _, n := range m.Notes {
		_, _ = fmt.Fprintln(g.io.Out, "  - "+n)
	}
}

func moveFailure(m apitypes.EnvironmentMove) error {
	if m.Status != apitypes.MoveFailed {
		return nil
	}
	return &output.Error{
		Exit:    output.ExitError,
		Message: fmt.Sprintf("moving %s/%s to %s failed: %s", m.Project, m.Environment, m.To, m.Error),
		Hint:    fmt.Sprintf("It was rolled back: %s/%s is still on %s. See `dock env move %s --status`.", m.Project, m.Environment, m.From, m.Environment),
	}
}
