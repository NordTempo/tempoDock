package cli

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/cli/output"
)

func newStatusCmd(g *globals) *cobra.Command {
	var f targetFlags
	var all bool
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show a service's status, or an environment overview",
		Long: `With a service (linked or --service): its state, active and in-flight
releases, domains and staged changes. Without one, or with --all: every
service in the environment.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, t, err := g.open(f, needEnvironment)
			if err != nil {
				return err
			}
			o, err := get[apitypes.ProjectOverview](cmd.Context(), s, t.projectPath()+"/overview")
			if err != nil {
				return err
			}
			var env *apitypes.EnvironmentOverview
			for i := range o.Environments {
				if o.Environments[i].Environment.Name == t.Environment {
					env = &o.Environments[i]
				}
			}
			if env == nil {
				return &output.Error{Exit: output.ExitNotFound, Message: fmt.Sprintf("environment %q not found in project %s", t.Environment, t.Project), Hint: "See `dock environment list`."}
			}
			if t.Service == "" || all {
				return g.io.Print(env, func() error { return printEnvironment(g, *env) })
			}
			for _, so := range env.Services {
				if so.Service.Name == t.Service {
					return g.io.Print(so, func() error {
						if l := lockWords(env.Environment.Lock); l != "" {
							_, _ = fmt.Fprintf(g.io.Out, "%s/%s is %s\n", t.Project, t.Environment, l)
						}
						return printServiceStatus(g, so)
					})
				}
			}
			return &output.Error{Exit: output.ExitNotFound, Message: fmt.Sprintf("service %q not found in %s/%s", t.Service, t.Project, t.Environment), Hint: "See `dock service list`."}
		},
	}
	f.add(cmd, needService)
	cmd.Flags().BoolVarP(&all, "all", "a", false, "show every service in the environment, even with a service linked")
	return cmd
}

func serviceState(svc apitypes.Service) string {
	if svc.ArchivedAt != nil {
		return "archived"
	}
	return knownState(svc.Status)
}

func knownState(s apitypes.ServiceStatus) string {
	switch {
	case s.ServerOffline && s.UpdatedAt == nil:
		return "unknown"
	case s.ServerOffline:
		return runState(s) + " (last known)"
	}
	return runState(s)
}

func runState(s apitypes.ServiceStatus) string {
	if s.State == apitypes.ServiceRunning && (s.Health == apitypes.HealthUnhealthy || s.Health == apitypes.HealthStarting) {
		return string(s.Health)
	}
	return string(s.State)
}

func restartsNote(s apitypes.ServiceStatus) string {
	var parts []string
	if s.RestartCount > 0 {
		parts = append(parts, plural(s.RestartCount, "restart"))
	}
	if s.HealthRestarts > 0 {
		parts = append(parts, plural(s.HealthRestarts, "health restart"))
	}
	if len(parts) == 0 {
		return ""
	}
	return " (" + strings.Join(parts, ", ") + ")"
}

func serverNote(svc apitypes.Service) string {
	s := svc.Status
	if !s.ServerOffline || svc.ArchivedAt != nil {
		return ""
	}
	if s.UpdatedAt == nil {
		return fmt.Sprintf("%s is %s: its state is unknown until it reconnects", serverWords(s.Server), linkWords(s))
	}
	return fmt.Sprintf("%s is %s: last known %s", serverWords(s.Server), linkWords(s), runState(s))
}

func linkWords(s apitypes.ServiceStatus) string {
	if s.ServerUpdating {
		return "updating"
	}
	return string(s.ServerStatus)
}

func serverWords(name string) string {
	if name == "" {
		return "the server"
	}
	return "server " + name
}

func onServer(name string) string {
	if name == "" {
		return ""
	}
	return " on " + name
}

// stoppedNote says who stopped a service and when (ADR 0050): "stopped
// 3m ago by alice". Empty for a service that isn't stopped.
func stoppedNote(svc apitypes.Service) string {
	if svc.StoppedAt == nil || svc.ArchivedAt != nil {
		return ""
	}
	return "stopped " + ago(*svc.StoppedAt) + " by " + cmp.Or(svc.StoppedBy, "unknown") + " (start it with `dock service start " + target{svc.Project, svc.Environment, svc.Name}.flags() + "`)"
}

func oomNote(s apitypes.ServiceStatus) string {
	switch {
	case !s.OOMKilled:
		return ""
	case s.MemoryLimitMB > 0:
		return fmt.Sprintf(", ran out of memory (limit %d MB)", s.MemoryLimitMB)
	default:
		return ", ran out of memory"
	}
}

func printEnvironment(g *globals, env apitypes.EnvironmentOverview) error {
	e := env.Environment
	header := e.Project + "/" + e.Name + onServer(e.Server)
	if l := lockWords(e.Lock); l != "" {
		header += ", " + l
	}
	if s := sleepWords(e.Sleep); s != "" {
		header += ", " + s
	}
	if env.PendingChanges > 0 {
		header += fmt.Sprintf(", %s (see `dock changes`)", plural(env.PendingChanges, "staged change"))
	}
	if i := slices.IndexFunc(env.Services, func(so apitypes.ServiceOverview) bool { return so.Service.Status.ServerOffline }); i >= 0 {
		s := env.Services[i].Service.Status
		header += fmt.Sprintf("; %s is %s, states are the last known", serverWords(s.Server), linkWords(s))
	}
	_, _ = fmt.Fprintln(g.io.Out, header)
	if len(env.Services) == 0 {
		_, _ = fmt.Fprintln(g.io.Out, "No services yet. Deploy one with `dock deploy -s <name>`.")
		return nil
	}
	t := g.io.Table("service", "state", "release", "deploying", "domain", "uptime", "pending")
	for _, so := range env.Services {
		if so.Service.ArchivedAt != nil {
			continue
		}
		release, deploying, domain := "-", "-", "-"
		if so.ActiveRelease != nil {
			release = itoa(so.ActiveRelease.Number)
		}
		if so.Deploying != nil {
			deploying = fmt.Sprintf("%d %s", so.Deploying.Number, so.Deploying.Status)
		}
		if len(so.Domains) > 0 {
			domain = so.Domains[0].Hostname
			if len(so.Domains) > 1 {
				domain += fmt.Sprintf(" +%d", len(so.Domains)-1)
			}
		}
		t.Row(so.Service.Name, serviceState(so.Service), release, deploying, domain, dash(uptimeSummary(so.Uptime)), strconv.Itoa(so.Service.PendingChanges))
	}
	if err := t.Flush(); err != nil {
		return err
	}
	for _, so := range env.Services {
		if old := staleWords(target{e.Project, e.Name, so.Service.Name}, so.AddressUses); old != "" {
			_, _ = fmt.Fprintf(g.io.Out, "%s: %s\n", so.Service.Name, old)
		}
	}
	return nil
}

func printServiceStatus(g *globals, so apitypes.ServiceOverview) error {
	svc := so.Service
	state := cmp.Or(stoppedNote(svc), serverNote(svc), serviceState(svc))
	state += restartsNote(svc.Status)
	state += oomNote(svc.Status)
	summary := func(r *apitypes.ReleaseSummary) string {
		if r == nil {
			return ""
		}
		return fmt.Sprintf("%d  %s  %s  by %s, %s", r.Number, r.Status, r.ImageRef, r.CreatedBy, ago(r.CreatedAt))
	}
	domains := make([]string, 0, len(so.Domains))
	for _, d := range so.Domains {
		s := d.Hostname + " (" + strings.ReplaceAll(string(d.Status), "_", " ") + ")"
		if d.RedirectTo != "" {
			s += " → " + d.RedirectTo
		}
		domains = append(domains, s)
	}
	pending := ""
	if svc.PendingChanges > 0 {
		pending = plural(svc.PendingChanges, "staged change") + " (see `dock changes`)"
	}
	active := summary(so.ActiveRelease)
	if active == "" {
		active = "none (deploy with `dock deploy`)"
	}
	return g.io.Fields(
		"service", svc.Project+"/"+svc.Environment+"/"+svc.Name,
		"state", state,
		"release", active,
		"deploying", summary(so.Deploying),
		"domains", strings.Join(domains, ", "),
		"address", staleWords(target{svc.Project, svc.Environment, svc.Name}, so.AddressUses),
		"uptime", uptimeSummary(so.Uptime),
		"pending", pending,
	)
}

// uptimeSummary is a service's uptime checks as "up, 99.98% over 24h"
// (ADR 0055), or empty without checks.
func uptimeSummary(u *apitypes.ServiceUptime) string {
	if u == nil {
		return ""
	}
	s := string(u.State)
	if u.Uptime24h != nil {
		s += ", " + uptimePercent(*u.Uptime24h) + " over 24h"
	}
	return s
}
