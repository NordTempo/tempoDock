package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/cli/output"
)

func newServiceMoveCmd(g *globals) *cobra.Command {
	var f targetFlags
	var to string
	var renames []string
	var anyway, dryRun, status, detach, yes bool
	cmd := &cobra.Command{
		Use:   "move <service>... --to <project>/<environment> | --status",
		Short: "Move services to another project",
		Long: `Move services to another project, with their data, variables, domains,
releases, logs, backups and jobs. Both environments have to be on the same
server and of the same kind: production moves to production.

A service with a volume, like a database, stops for a few seconds, and the
services that use it wait along: their requests are held, not refused. The
others start in the new project before their old container goes. If one of
them doesn't start there, all of them stay as they were.

Move what belongs together in one go. When a service that moves uses one that
stays, or the other way around, neither reaches the other afterwards, and the
move is refused with their names unless you pass --break. So is one with an
old address typed by hand in a variable: make it a reference first.

Variables keep their values. What came from the old project's shared
variables becomes the service's own.`,
		Example: `  dock service move web db mailer -p tickets -e production --to club/production --dry-run
  dock service move web db mailer -p tickets -e production --to club/production --rename web=tickets-web --rename db=tickets-db
  dock service move -p tickets -e production --status`,
		ValidArgsFunction: completeServiceArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			project, environment, ok := strings.Cut(to, "/")
			if status == (len(args) > 0) || !status && (!ok || project == "" || environment == "") {
				return usageError("name the services and where they go (--to <project>/<environment>), or pass --status to see the latest move", "List projects with `dock project list`.")
			}
			s, t, err := g.open(f, needEnvironment)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			path := t.envPath() + "/service-move"
			if status {
				m, err := get[apitypes.ServiceMove](ctx, s, path)
				if err != nil {
					return err
				}
				return g.io.Print(m, func() error { return g.printServiceMove(m) })
			}
			req := apitypes.MoveServicesRequest{Project: project, Environment: environment, DryRun: true}
			for _, name := range args {
				req.Services = append(req.Services, apitypes.ServiceToMove{Service: name})
			}
			for _, r := range renames {
				from, name, ok := strings.Cut(r, "=")
				i := slices.IndexFunc(req.Services, func(s apitypes.ServiceToMove) bool { return s.Service == from })
				if !ok || i < 0 || name == "" {
					return usageError(fmt.Sprintf("--rename %s isn't <service>=<new name> of a service that moves", r), "Write it as `--rename web=tickets-web`.")
				}
				req.Services[i].Name = name
			}
			plan, err := send[apitypes.MoveServicesResult](ctx, s, http.MethodPost, path, req)
			if err != nil {
				return err
			}
			var refused error
			switch {
			case len(plan.Blocks) > 0:
				refused = &output.Error{Exit: output.ExitError, Message: "nothing moved: settle what the plan says first"}
			case len(plan.Breaks) > 0 && !anyway && !dryRun:
				refused = &output.Error{Exit: output.ExitError, Message: "nothing moved: services would lose each other", Hint: "Move both, or pass --break to move anyway."}
			}
			if dryRun || refused != nil {
				if err := g.io.Print(plan, func() error { g.printServicePlan(plan, t, to); return nil }); err != nil {
					return err
				}
				return refused
			}
			g.printServicePlan(plan, t, to)
			if !yes {
				if err := g.io.Confirm(fmt.Sprintf("Move %s to %s?", strings.Join(args, ", "), to), "yes"); err != nil {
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
			req.DryRun = false
			for _, b := range plan.Breaks {
				req.Break = append(req.Break, apitypes.ServiceUse{Service: b.Service, Uses: b.Uses})
			}
			res, err := send[apitypes.MoveServicesResult](ctx, s, http.MethodPost, path, req)
			if err != nil {
				return err
			}
			m := *res.Move
			follow := fmt.Sprintf("Check on it with `dock service move -p %s -e %s --status`.", t.Project, t.Environment)
			if detach {
				return g.io.Print(m, func() error {
					g.io.Successf("Moving %s to %s", strings.Join(args, ", "), to)
					g.io.Progressf("%s", follow)
					return nil
				})
			}
			if m, err = w.followServiceMove(ctx, t, path, m); errors.Is(err, context.Canceled) {
				return &output.Error{Exit: output.ExitError, Message: "stopped following; the move continues on the server", Hint: follow}
			} else if err != nil {
				return err
			}
			if err := g.io.Print(m, func() error {
				if m.Status != apitypes.MoveFailed {
					waited := ""
					if m.HeldFrom != nil {
						waited = "; requests waited " + heldWords(m.HeldFrom, m.HeldTo)
					}
					g.io.Successf("Moved %s to %s%s", strings.Join(args, ", "), to, waited)
				}
				return nil
			}); err != nil {
				return err
			}
			if m.Status == apitypes.MoveFailed {
				return &output.Error{Exit: output.ExitError, Message: "the move failed: " + m.Error, Hint: fmt.Sprintf("Everything is back in %s/%s as it was.", t.Project, t.Environment)}
			}
			return nil
		},
	}
	f.add(cmd, needEnvironment)
	cmd.Flags().StringVar(&to, "to", "", "where they go, as project/environment")
	cmd.Flags().StringArrayVar(&renames, "rename", nil, "a service's name there, as old=new (repeatable)")
	cmd.Flags().BoolVar(&anyway, "break", false, "move even when services lose each other")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "only say what the move would do")
	cmd.Flags().BoolVar(&status, "status", false, "show the running or latest move instead of starting one")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "don't ask for confirmation")
	addDetachFlag(cmd, &detach)
	return cmd
}

// followServiceMove follows a move of services, whose events carry nothing,
// until it ends.
func (w *watcher) followServiceMove(ctx context.Context, t target, path string, m apitypes.ServiceMove) (apitypes.ServiceMove, error) {
	step, status, left, lost := apitypes.MoveStep(""), map[string]string{}, "", 0
	for {
		if m.Step != step {
			step = m.Step
			if line := serviceStepWords(step); line != "" {
				w.g.io.Progressf("%s: %s", step, line)
			}
		}
		for _, s := range m.Services {
			if s.Status == status[s.Service] || s.Status == "waiting" {
				continue
			}
			status[s.Service] = s.Status
			if s.Error != "" {
				w.g.io.Failf("%s: %s", s.Service, s.Error)
			} else {
				w.g.io.Progressf("%s: %s", s.Service, s.Status)
			}
		}
		if moveEnded(m.Status) {
			return m, nil
		}
		if m.Step == apitypes.MoveCleanup && m.Error != left {
			if left = m.Error; left != "" {
				w.g.io.Progressf("they run in the other project; trying the cleanup again: %s", left)
			}
		}
		select {
		case <-ctx.Done():
			return m, ctx.Err()
		case ev, ok := <-w.events:
			if !ok {
				// The switch changes who sees what, which ends open streams.
				next, err := w.g.watch(ctx, w.s, target{Project: t.Project, Environment: t.Environment})
				if err != nil || lost == 3 {
					return m, &output.Error{Exit: output.ExitUnreachable, Message: "lost the live event stream; the move continues on the server"}
				}
				lost++
				w.cancel()
				w.events, w.cancel = next.events, next.cancel
				ev.Type = apitypes.EventLagged
			}
			if ev.Type != apitypes.EventServiceMove && ev.Type != apitypes.EventLagged {
				continue
			}
			got, err := get[apitypes.ServiceMove](ctx, w.s, path)
			if err != nil {
				return m, err
			}
			if got.ID != m.ID {
				return m, &output.Error{Exit: output.ExitError, Message: "this move ended and another one began before its end was seen", Hint: fmt.Sprintf("See how it ended with `dock audit -p %s -e %s`.", t.Project, t.Environment)}
			}
			m = got
		}
	}
}

func serviceStepWords(s apitypes.MoveStep) string {
	switch s {
	case apitypes.MovePrepare:
		return "what needs no stop starts in the new project"
	case apitypes.MoveStop:
		return "requests wait, and the rest stops"
	case apitypes.MoveStart:
		return "the rest starts in the new project"
	case apitypes.MoveSwitch:
		return "they belong to the new project"
	case apitypes.MoveCleanup:
		return "the old containers go"
	default:
		return ""
	}
}

func (g *globals) printServicePlan(p apitypes.MoveServicesResult, t target, to string) {
	hows := map[apitypes.ServiceMoveHow]string{
		apitypes.MovesStopped: "stops for a few seconds", apitypes.MovesWaiting: "waits along, its requests are held",
		apitypes.MovesBeside: "keeps running", apitypes.MovesIdle: "isn't running",
	}
	for _, s := range p.Services {
		name := s.Service
		if s.Name != s.Service {
			name += " (" + s.Name + " there)"
		}
		g.io.Progressf("%s %s.", name, hows[s.How])
	}
	if len(p.Copies) > 0 {
		g.io.Progressf("Shared variables of %s become their own: %s.", t.Project, strings.Join(p.Copies, ", "))
	}
	if len(p.Gains) > 0 {
		g.io.Progressf("They get the shared variables of %s: %s.", to, strings.Join(p.Gains, ", "))
	}
	if len(p.Paths) > 0 {
		g.io.Progressf("Paths that keep going between the two projects: %s. Both environments stay on this server while they do.", strings.Join(p.Paths, ", "))
	}
	if p.ComposeFile != "" {
		g.io.Warnf("Take them out of %s: its next sync makes them again in %s otherwise.", p.ComposeFile, t.Project)
	}
	if who := slices.Concat(p.LoseSight, p.Tokens); len(who) > 0 {
		g.io.Warnf("Only see %s, so they lose access: %s.", t.Project, strings.Join(who, ", "))
	}
	if p.Previews > 0 {
		g.io.Progressf("Open previews that close: %d. The next push opens them there.", p.Previews)
	}
	for _, b := range p.Breaks {
		line := fmt.Sprintf("%s uses %s (%s), and only one of them moves.", b.Service, b.Uses, strings.Join(b.Variables, ", "))
		if b.Service == "shared" {
			line = fmt.Sprintf("The shared variables %s use %s, and only some of their services move with it.", strings.Join(b.Variables, ", "), b.Uses)
		}
		if b.Namesake {
			line += fmt.Sprintf(" %s has another %s, which it would reach instead.", to, b.Uses)
		}
		g.io.Warnf("%s", line)
	}
	for _, b := range p.Blocks {
		g.io.Failf("%s.", strings.TrimSuffix(b.Message, "."))
	}
}

func (g *globals) printServiceMove(m apitypes.ServiceMove) error {
	if err := g.io.Fields(
		"from", dash(strings.Trim(m.Project+"/"+m.Environment, "/")),
		"to", dash(strings.Trim(m.ToProject+"/"+m.ToEnvironment, "/")),
		"status", string(m.Status),
		"step", string(m.Step),
		"held", heldWords(m.HeldFrom, m.HeldTo),
		"started", ago(m.StartedAt)+" by "+m.CreatedBy,
		"finished", agoPtr(m.FinishedAt),
		"error", m.Error,
	); err != nil {
		return err
	}
	_, _ = fmt.Fprintln(g.io.Out)
	t := g.io.Table("service", "name there", "how", "status", "error")
	for _, s := range m.Services {
		t.Row(s.Service, s.Name, string(s.How), s.Status, s.Error)
	}
	return t.Flush()
}

func heldWords(from, to *time.Time) string {
	return downtimeWords(apitypes.EnvironmentMove{DowntimeFrom: from, DowntimeTo: to})
}
