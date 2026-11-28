package cli

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/cli/output"
)

// newUptimeCmd is `dock uptime`: a service's uptime checks, and with
// --outside the organization's checks of sites outside Dock (ADR 0055).
func newUptimeCmd(g *globals) *cobra.Command {
	cmd := group(&cobra.Command{Use: "uptime", Short: "Check a service's URLs, or sites outside Dock, from another server"})
	cmd.AddCommand(newUptimeListCmd(g), newUptimeAddCmd(g), newUptimeDomainsCmd(g), newUptimeUpdateCmd(g), newUptimeRemoveCmd(g))
	return cmd
}

// uptimeOpen connects for an uptime command: to the service's checks, or
// with outside to the organization's outside checks. It returns the
// checks' API path and what they belong to, for messages.
func uptimeOpen(g *globals, f targetFlags, outside bool) (*session, string, string, error) {
	if outside {
		s, err := g.connect()
		return s, apiPrefix + "/outside-uptime-checks", "the organization's outside checks", err
	}
	s, t, err := g.open(f, needService)
	return s, t.servicePath() + "/uptime-checks", t.String(), err
}

// addOutsideFlag adds --outside to an uptime command.
func addOutsideFlag(cmd *cobra.Command, outside *bool) {
	cmd.Flags().BoolVar(outside, "outside", false, "the organization's checks of sites outside Dock, for status pages, instead of a service's")
}

func newUptimeListCmd(g *globals) *cobra.Command {
	var f targetFlags
	var outside bool
	cmd := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List uptime checks with their state and uptime",
		Long: `List the service's uptime checks: state, the share of probes that were up
over 24 hours, 7 and 30 days, the last probe and the server that probes.
With --outside, the organization's checks of sites outside Dock and the
status page components that show them.`,
		Example: `  dock uptime list -s web
  dock uptime list --outside`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, path, where, err := uptimeOpen(g, f, outside)
			if err != nil {
				return err
			}
			checks, err := get[[]apitypes.UptimeCheck](cmd.Context(), s, path)
			if err != nil {
				return err
			}
			return g.io.Print(checks, func() error {
				if len(checks) == 0 {
					add := "dock uptime add <url>"
					if outside {
						where, add = "The organization", "dock uptime add <url> --outside"
					}
					g.io.Successf("%s has no uptime checks. Add one with `%s`.", where, add)
					return nil
				}
				cols := []string{"id", "url", "state", "24h", "7d", "30d", "last probe", "from", "every"}
				if outside {
					cols = append(cols, "used by")
				}
				tb := g.io.Table(cols...)
				for _, c := range checks {
					url := c.URL
					if c.Auto {
						url += " (auto)"
					}
					row := []string{strconv.FormatInt(c.ID, 10), url, string(c.State), pct(c.Uptime24h), pct(c.Uptime7d), pct(c.Uptime30d),
						lastProbe(c.LastProbe), c.Server, (time.Duration(c.IntervalSeconds) * time.Second).String()}
					if outside {
						row = append(row, usedBy(c.UsedBy))
					}
					tb.Row(row...)
				}
				if err := tb.Flush(); err != nil {
					return err
				}
				for _, c := range checks {
					for _, in := range c.Incidents {
						if in.ResolvedAt == nil {
							_, _ = fmt.Fprintf(g.io.Out, "\n%s is down since %s: %s\n", c.URL, ago(in.OpenedAt), in.Message)
						}
					}
				}
				printUptimeHistory(g, checks)
				return nil
			})
		},
	}
	f.add(cmd, needService)
	addOutsideFlag(cmd, &outside)
	return cmd
}

// printUptimeHistory prints the newest blips and probe problems of
// checks, at most five: failures that never counted as down.
func printUptimeHistory(g *globals, checks []apitypes.UptimeCheck) {
	type line struct {
		at   time.Time
		text string
	}
	var lines []line
	for _, c := range checks {
		for _, e := range c.History {
			if e.Kind == apitypes.UptimeDownEvent || e.EndedAt == nil {
				continue // downs are incidents, above
			}
			what := "blip"
			if e.Kind == apitypes.UptimeProbeProblem {
				what = "probe problem from " + e.Server + " (" + e.Other + " reached it)"
			}
			if e.Count > 1 {
				what += fmt.Sprintf(", %d times", e.Count)
			}
			if e.Error != "" {
				what += ": " + e.Error
			}
			lines = append(lines, line{*e.EndedAt, fmt.Sprintf("  %s  %s  %s", ago(*e.EndedAt), c.URL, what)})
		}
	}
	if len(lines) == 0 {
		return
	}
	slices.SortFunc(lines, func(a, b line) int { return b.at.Compare(a.at) })
	_, _ = fmt.Fprintln(g.io.Out, "\nNot counted as down:")
	for _, l := range lines[:min(len(lines), 5)] {
		_, _ = fmt.Fprintln(g.io.Out, l.text)
	}
}

// downRule says when a check is down: "down after 3 failures 20s apart,
// confirmed from the control plane".
func downRule(c apitypes.UptimeCheck) string {
	s := fmt.Sprintf("down after %d failures %ds apart", c.FailuresBeforeDown, c.RetrySeconds)
	if c.SlowMs > 0 {
		s += fmt.Sprintf(", slower than %d ms fails", c.SlowMs)
	}
	switch {
	case c.ConfirmFrom != "":
		s += ", confirmed from " + c.ConfirmFrom
	case c.ConfirmElsewhere && c.ConfirmUnavailable != "":
		s += ", not confirmed elsewhere: " + c.ConfirmUnavailable
	}
	return s
}

// usedBy lists the components an outside check feeds as page/component,
// "-" for none.
func usedBy(uses []apitypes.UptimeCheckUse) string {
	if len(uses) == 0 {
		return "-"
	}
	out := make([]string, len(uses))
	for i, u := range uses {
		out[i] = u.Page + "/" + u.Component
	}
	return strings.Join(out, ", ")
}

// pct formats an uptime percentage, "-" without probes.
func pct(p *float64) string {
	if p == nil {
		return "-"
	}
	return uptimePercent(*p)
}

// uptimePercent shows 100% only for a perfect record and otherwise at
// most 99.99%, so a single failed probe never rounds away.
func uptimePercent(p float64) string {
	if p >= 100 {
		return "100%"
	}
	return strconv.FormatFloat(min(p, 99.99), 'f', 2, 64) + "%"
}

// lastProbe is a probe as "200 in 41 ms, 20s ago" or "502: <error>, 20s ago".
func lastProbe(p *apitypes.UptimeProbe) string {
	if p == nil {
		return "-"
	}
	s := fmt.Sprintf("%d in %d ms", p.Status, p.LatencyMS)
	if !p.Up {
		s = p.Error
	}
	return s + ", " + ago(p.At)
}

// downFlags are an uptime command's flags for when a check is down
// (ADR 0055, "Confirmed downtime").
type downFlags struct {
	failures    int
	retry, slow time.Duration
	confirm     bool
}

// add adds the flags to cmd.
func (d *downFlags) add(cmd *cobra.Command) {
	cmd.Flags().IntVar(&d.failures, "failures", 3, "failed probes in a row before the check is down, 1 to 10")
	cmd.Flags().DurationVar(&d.retry, "retry", 20*time.Second, "how soon to probe again after a failure, 10s to 60s")
	cmd.Flags().DurationVar(&d.slow, "slow", 0, "fail answers slower than this (below --timeout); 0 counts slow answers as up")
	cmd.Flags().BoolVar(&d.confirm, "confirm", true, "repeat a failing probe from another server before the check is down")
}

// settings is what of d the command line set, or with all every flag.
func (d *downFlags) settings(cmd *cobra.Command, all bool) (apitypes.CheckSettings, error) {
	var s apitypes.CheckSettings
	set := func(name string) bool { return all || cmd.Flags().Changed(name) }
	if d.retry%time.Second != 0 || d.slow%time.Millisecond != 0 {
		return s, &output.Error{Exit: output.ExitUsage, Message: "--retry is whole seconds and --slow whole milliseconds", Hint: "For example --retry 30s --slow 800ms."}
	}
	// The API reads 0 as "the default" or "unchanged": a 0 given here
	// would be taken silently, so it is refused like any other bad value.
	if set("failures") {
		if d.failures < 1 || d.failures > 10 {
			return s, &output.Error{Exit: output.ExitUsage, Message: fmt.Sprintf("--failures must be 1 to 10, not %d", d.failures), Hint: "For example --failures 3."}
		}
		s.FailuresBeforeDown = d.failures
	}
	if set("retry") {
		if d.retry < 10*time.Second || d.retry > time.Minute {
			return s, &output.Error{Exit: output.ExitUsage, Message: fmt.Sprintf("--retry must be 10s to 60s, not %s", d.retry), Hint: "For example --retry 20s."}
		}
		s.RetrySeconds = int(d.retry / time.Second)
	}
	if set("slow") {
		s.SlowMs = new(int(d.slow / time.Millisecond))
	}
	if set("confirm") {
		s.ConfirmElsewhere = new(d.confirm)
	}
	return s, nil
}

func newUptimeAddCmd(g *globals) *cobra.Command {
	var f targetFlags
	var status string
	var interval, timeout time.Duration
	var outside bool
	var down downFlags
	cmd := &cobra.Command{
		Use:   "add <url>",
		Short: "Probe a URL on one of the service's domains, or outside Dock",
		Long: `Add an uptime check: Dock sends GET to the URL every --interval from another
server (the control plane when there is no other) and expects --status
within --timeout. Redirects aren't followed. After a failure it probes again
every --retry; --failures in a row (the last one repeated from a second
server with --confirm, when there is one) open an uptime_down alert, and the
next success resolves it. Failures that stop sooner are a blip, and one the
second server doesn't share a probe problem: in the check's history, never
in its uptime or on status pages. --slow fails answers slower than that.
The URL's host must be one of the service's domains. Project admins only;
at most 10 per service.

With --outside the check is the organization's, of a public site outside
Dock (ports 80 and 443, every 60s or more), for status page components:
its alerts go to the organization's channels whether or not a page shows
it. Organization admins only. An organization has at most 50 checks.`,
		Example: `  dock uptime add https://shop.example.com/health -s web
  dock uptime add https://shop.example.com/ --status 3xx --interval 5m
  dock uptime add https://shop.example.com/ --failures 5 --slow 2s
  dock uptime add https://api.stripe.com/healthcheck --outside`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, path, _, err := uptimeOpen(g, f, outside)
			if err != nil {
				return err
			}
			if interval%time.Second != 0 || timeout%time.Second != 0 {
				return &output.Error{Exit: output.ExitUsage, Message: "--interval and --timeout are whole seconds", Hint: "For example --interval 90s --timeout 5s."}
			}
			settings, err := down.settings(cmd, true)
			if err != nil {
				return err
			}
			req := apitypes.AddUptimeCheckRequest{
				URL: args[0], ExpectStatus: status,
				IntervalSeconds: int(interval / time.Second), TimeoutSeconds: int(timeout / time.Second),
				CheckSettings: settings,
			}
			c, err := send[apitypes.UptimeCheck](cmd.Context(), s, "POST", path, req)
			if err != nil {
				return err
			}
			return g.io.Print(c, func() error {
				g.io.Successf("Added uptime check %d: %s every %ds from %s, expecting %s, %s", c.ID, c.URL, c.IntervalSeconds, c.Server, c.ExpectStatus, downRule(c))
				return nil
			})
		},
	}
	f.add(cmd, needService)
	cmd.Flags().StringVar(&status, "status", "200", "the status that means up: a code, 2xx or 3xx")
	cmd.Flags().DurationVar(&interval, "interval", time.Minute, "how often to probe, 30s (60s outside) to 1h")
	cmd.Flags().DurationVar(&timeout, "timeout", 10*time.Second, "how long a probe may take, 1s to 30s and below the interval")
	down.add(cmd)
	addOutsideFlag(cmd, &outside)
	return cmd
}

// newUptimeDomainsCmd adds a check of each verified domain that has none
// (ADR 0059): what Dock does by itself for domains verified from now on.
func newUptimeDomainsCmd(g *globals) *cobra.Command {
	var f targetFlags
	cmd := &cobra.Command{
		Use:   "domains",
		Short: "Check every verified domain that has no uptime check",
		Long: `Add an uptime check of https://<domain>/ for each of the service's verified
domains that has none. Dock adds these by itself when a domain is verified
and removes them with the domain; this catches up domains from before.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, t, err := g.open(f, needService)
			if err != nil {
				return err
			}
			checks, err := send[[]apitypes.UptimeCheck](cmd.Context(), s, http.MethodPost, t.servicePath()+"/uptime-checks/domains", nil)
			if err != nil {
				return err
			}
			return g.io.Print(checks, func() error {
				g.io.Successf("%s has %s; `dock uptime list` shows them", t, plural(len(checks), "uptime check"))
				return nil
			})
		},
	}
	f.add(cmd, needService)
	return cmd
}

// newUptimeUpdateCmd is `dock uptime update`: a check's settings,
// changed in place with its history kept.
func newUptimeUpdateCmd(g *globals) *cobra.Command {
	var f targetFlags
	var status string
	var interval, timeout time.Duration
	var outside bool
	var down downFlags
	cmd := &cobra.Command{
		Use:   "update <id> [--interval 5m] [--status 2xx] [--failures 5] ...",
		Short: "Change an uptime check's settings",
		Long: `Change a check in place: its history stays and the new settings apply at
once. Only the flags given change. Project admins only; organization admins
for --outside checks.`,
		Example: `  dock uptime update 3 --interval 5m
  dock uptime update 3 --status 3xx -s web
  dock uptime update 3 --failures 5 --retry 30s --slow 1500ms
  dock uptime update 3 --confirm=false
  dock uptime update 7 --outside --interval 5m`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := strconv.ParseInt(strings.TrimSpace(args[0]), 10, 64)
			if err != nil {
				return &output.Error{Exit: output.ExitUsage, Message: fmt.Sprintf("%q is not a check ID", args[0]), Hint: "`dock uptime list` shows the IDs."}
			}
			var req apitypes.UpdateUptimeCheckRequest
			if cmd.Flags().Changed("interval") {
				if interval%time.Second != 0 {
					return &output.Error{Exit: output.ExitUsage, Message: "--interval is whole seconds", Hint: "For example --interval 90s."}
				}
				secs := int(interval / time.Second)
				req.IntervalSeconds = &secs
			}
			if cmd.Flags().Changed("status") {
				req.ExpectStatus = &status
			}
			if cmd.Flags().Changed("timeout") {
				if timeout%time.Second != 0 {
					return &output.Error{Exit: output.ExitUsage, Message: "--timeout is whole seconds", Hint: "For example --timeout 5s."}
				}
				req.TimeoutSeconds = new(int(timeout / time.Second))
			}
			if req.CheckSettings, err = down.settings(cmd, false); err != nil {
				return err
			}
			if req == (apitypes.UpdateUptimeCheckRequest{}) {
				return &output.Error{Exit: output.ExitUsage, Message: "nothing to change", Hint: "Give --interval, --status, --timeout, --failures, --retry, --slow or --confirm."}
			}
			s, path, _, err := uptimeOpen(g, f, outside)
			if err != nil {
				return err
			}
			c, err := send[apitypes.UptimeCheck](cmd.Context(), s, http.MethodPatch, path+"/"+strconv.FormatInt(id, 10), req)
			if err != nil {
				return err
			}
			return g.io.Print(c, func() error {
				g.io.Successf("Uptime check %d: %s every %ds, expecting %s, %s", c.ID, c.URL, c.IntervalSeconds, c.ExpectStatus, downRule(c))
				return nil
			})
		},
	}
	f.add(cmd, needService)
	cmd.Flags().StringVar(&status, "status", "", "the status that means up: a code, 2xx or 3xx")
	cmd.Flags().DurationVar(&interval, "interval", 0, "how often to probe, 30s (60s outside) to 1h")
	cmd.Flags().DurationVar(&timeout, "timeout", 0, "how long a probe may take, 1s to 30s and below the interval")
	down.add(cmd)
	addOutsideFlag(cmd, &outside)
	return cmd
}

func newUptimeRemoveCmd(g *globals) *cobra.Command {
	var f targetFlags
	var outside bool
	cmd := &cobra.Command{
		Use:     "remove <id>",
		Aliases: []string{"rm"},
		Short:   "Remove an uptime check and its history",
		Long: `Remove an uptime check and its history; its open alert resolves. With
--outside, an organization's outside check: the status page components
that show it lose it as a source (` + "`dock uptime list --outside`" + ` names them).`,
		Example: `  dock uptime remove 3 -s web
  dock uptime remove 7 --outside`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := strconv.ParseInt(strings.TrimSpace(args[0]), 10, 64)
			if err != nil {
				return &output.Error{Exit: output.ExitUsage, Message: fmt.Sprintf("%q is not a check ID", args[0]), Hint: "`dock uptime list` shows the IDs."}
			}
			s, path, where, err := uptimeOpen(g, f, outside)
			if err != nil {
				return err
			}
			if err := del(cmd.Context(), s, path+"/"+strconv.FormatInt(id, 10)); err != nil {
				return err
			}
			v := struct {
				ID      int64 `json:"id"`
				Removed bool  `json:"removed"`
			}{id, true}
			return g.io.Print(v, func() error {
				g.io.Successf("Removed uptime check %d from %s", id, where)
				return nil
			})
		},
	}
	f.add(cmd, needService)
	addOutsideFlag(cmd, &outside)
	return cmd
}
