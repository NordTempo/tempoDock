package cli

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/spf13/cobra"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/cli/output"
)

// Error issues (ADR 0062, "One place for errors"): the org's errors from
// its services' logs, browsers and 5xx spikes, grouped by fingerprint.

func newErrorsCmd(g *globals) *cobra.Command {
	var f targetFlags
	var state string
	var limit int
	cmd := &cobra.Command{
		Use:   "errors [-p P [-e E [-s S]]] [--state open|resolved|all]",
		Short: "Errors of the organization's services: from their logs, browsers and 5xx spikes, grouped",
		Long: `List the organization's error issues: errors grouped by fingerprint (their
type, their message without numbers and IDs, and their top stack frames)
per service. They come from the services' containers' logs (a stated
error level, a stack trace, a panic), from the frontend errors Dock
Analytics collects, and from minutes with many 5xx answers.

New issues come first (first seen in the last 24 hours), then regressed
ones (seen again after being resolved), then ongoing ones; an ongoing
issue shows as spiking while its last hour has 10 times its usual
errors per hour, and at least 20. --project,
--environment and --service narrow the list; --service takes the linked
project and environment.
Issues resolve by themselves after 7 days without an error. Ignored
issues are resolved until their ignore ends (see dock errors ignore):
--state resolved or all shows them.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			q := url.Values{"state": {state}, "limit": {strconv.Itoa(limit)}}
			t := target{Project: f.project, Environment: f.environment}
			var s *session
			var err error
			if f.service != "" {
				s, t, err = g.open(f, needService)
				q.Set("service", t.Service)
			} else {
				s, err = g.connect()
			}
			if err != nil {
				return err
			}
			if t.Project != "" {
				q.Set("project", t.Project)
			}
			if t.Environment != "" {
				q.Set("environment", t.Environment)
			}
			if !g.io.JSON {
				q.Set("facets", "false")
			}
			list, err := get[apitypes.ErrorList](cmd.Context(), s, apiPrefix+"/errors?"+q.Encode())
			if err != nil {
				return err
			}
			return g.io.Print(list, func() error {
				if len(list.Issues) == 0 {
					if state == "all" {
						g.io.Successf("No errors")
					} else {
						g.io.Successf("No %s errors", state)
					}
					return nil
				}
				tb := g.io.Table("id", "state", "service", "errors", "last seen", "error")
				for _, i := range list.Issues {
					tb.Row(itoa(i.ID), errorStateText(i), i.Project+"/"+i.Environment+"/"+i.Service, itoa(i.Count), ago(i.LastSeen), i.Title)
				}
				if err := tb.Flush(); err != nil {
					return err
				}
				if list.Truncated {
					g.io.Detail(fmt.Sprintf("Only the %d most recently seen; narrow with --project, --environment or --service.", len(list.Issues)))
				}
				return nil
			})
		},
	}

	cmd.Flags().StringVarP(&f.project, "project", "p", "", "only this project's errors")
	cmd.Flags().StringVarP(&f.environment, "environment", "e", "", "only this environment's errors (of every project, without --project)")
	cmd.Flags().StringVarP(&f.service, "service", "s", "", "only this service's errors (in the linked project and environment by default)")
	cmd.Flags().StringVar(&state, "state", "open", "open, resolved or all")
	cmd.Flags().IntVar(&limit, "limit", 200, "how many at most (500 at most)")
	cmd.AddCommand(newErrorShowCmd(g), newErrorResolveCmd(g), newErrorReopenCmd(g), newErrorIgnoreCmd(g), newErrorUnignoreCmd(g))
	return cmd
}

func errorID(arg string) (int64, error) {
	id, err := strconv.ParseInt(arg, 10, 64)
	if err != nil {
		return 0, usageError(fmt.Sprintf("%q is not an error ID", arg), "Run `dock errors` to see the issues' IDs.")
	}
	return id, nil
}

func newErrorShowCmd(g *globals) *cobra.Command {
	return &cobra.Command{
		Use:   "show <id>",
		Short: "One error issue: where, how often, since which release, and its latest sample",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := errorID(args[0])
			if err != nil {
				return err
			}
			s, err := g.connect()
			if err != nil {
				return err
			}
			d, err := get[apitypes.ErrorIssueDetail](cmd.Context(), s, apiPrefix+"/errors/"+itoa(id))
			if err != nil {
				return err
			}
			return g.io.Print(d, func() error {
				var day int64
				for _, n := range d.Trend {
					day += n
				}
				resolved := "-"
				if d.ResolvedAt != nil {
					resolved = ago(*d.ResolvedAt) + " by " + dash(d.ResolvedBy)
					if d.ResolvedBy == "" {
						resolved = ago(*d.ResolvedAt) + ", by itself after 7 days without one"
					}
				}
				if d.State == apitypes.ErrorIgnored && d.IgnoredAt != nil {
					resolved = "ignored " + ignoreSpan(d.ErrorIssue) + ", " + ago(*d.IgnoredAt) + " by " + dash(d.IgnoredBy)
				}
				err := g.io.Fields(
					"error", d.Title,
					"state", errorStateText(d.ErrorIssue),
					"service", d.Project+"/"+d.Environment+"/"+d.Service,
					"source", string(d.Source),
					"culprit", dash(d.Culprit),
					"errors", fmt.Sprintf("%s, %s in the last 24 hours", itoa(d.Count), itoa(day)),
					"first seen", ago(d.FirstSeen)+releaseNote(d.FirstRelease),
					"last seen", ago(d.LastSeen)+releaseNote(d.LastRelease),
					"resolved", resolved,
					"latest trace", latestTrace(d),
				)
				if err != nil || d.Sample == "" {
					return err
				}
				_, err = io.WriteString(g.io.Out, "\n"+d.Sample+"\n")
				return err
			})
		},
	}
}

// errorStateText is an issue's state, or "spiking ×N" while it spikes.
func errorStateText(i apitypes.ErrorIssue) string {
	if i.Spike == nil {
		return string(i.State)
	}
	last := i.Trend[len(i.Trend)-1]
	if len(i.Trend) > 1 {
		last = max(last, i.Trend[len(i.Trend)-2])
	}
	return fmt.Sprintf("spiking ×%.0f", float64(last)/max(i.Spike.Usual, 1))
}

func releaseNote(n int64) string {
	if n == 0 {
		return ""
	}
	return " (release " + itoa(n) + ")"
}

func newErrorResolveCmd(g *globals) *cobra.Command {
	return &cobra.Command{
		Use:   "resolve <id>",
		Short: "Mark an error issue resolved (deploy); seen again, it regresses and alerts",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := errorID(args[0])
			if err != nil {
				return err
			}
			s, err := g.connect()
			if err != nil {
				return err
			}
			i, err := send[apitypes.ErrorIssue](cmd.Context(), s, http.MethodPost, apiPrefix+"/errors/"+itoa(id)+"/resolve", nil)
			if err != nil {
				return err
			}
			return g.io.Print(i, func() error {
				g.io.Successf("Resolved: %s", i.Title)
				return nil
			})
		},
	}
}

func newErrorReopenCmd(g *globals) *cobra.Command {
	return &cobra.Command{
		Use:   "reopen <id>",
		Short: "Open a resolved or ignored error issue again (deploy)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := errorID(args[0])
			if err != nil {
				return err
			}
			s, err := g.connect()
			if err != nil {
				return err
			}
			i, err := send[apitypes.ErrorIssue](cmd.Context(), s, http.MethodDelete, apiPrefix+"/errors/"+itoa(id)+"/resolve", nil)
			if err != nil {
				return err
			}
			return g.io.Print(i, func() error {
				g.io.Successf("Reopened: %s", i.Title)
				return nil
			})
		},
	}
}

func newErrorIgnoreCmd(g *globals) *cobra.Command {
	var until string
	var more int64
	cmd := &cobra.Command{
		Use:   "ignore <id> [--until spike|DURATION|TIME | --more N]",
		Short: "Ignore an error issue (deploy): for good, until a time, for N more errors, or until it spikes",
		Long: `Ignore an error issue: it is resolved, and seen again it neither regresses
nor alerts. With no flag that lasts for good. --until spike keeps it quiet
until it spikes (an hour with 20 errors and 10 times its usual rate): for
errors that are expected. --until 24h, 7d or a time, and --more N, end the
ignore after that time or after N more errors; seen again after that, the
issue comes back as regressed and alerts.`,
		Example: `  dock errors ignore 42 --until spike
  dock errors ignore 42 --until 7d
  dock errors ignore 42 --until 2026-12-25T09:00Z
  dock errors ignore 42 --more 100`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := errorID(args[0])
			if err != nil {
				return err
			}
			req, err := ignoreRequest(until, more)
			if err != nil {
				return err
			}
			s, err := g.connect()
			if err != nil {
				return err
			}
			i, err := send[apitypes.ErrorIssue](cmd.Context(), s, http.MethodPost, apiPrefix+"/errors/"+itoa(id)+"/ignore", req)
			if err != nil {
				return err
			}
			return g.io.Print(i, func() error {
				g.io.Successf("Ignored %s: %s", ignoreSpan(i), i.Title)
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&until, "until", "", "spike, a duration (24h, 7d) or a time (2026-12-25T09:00Z)")
	cmd.Flags().Int64Var(&more, "more", 0, "ignore for this many more errors")
	cmd.MarkFlagsMutuallyExclusive("until", "more")
	return cmd
}

func ignoreRequest(until string, more int64) (*apitypes.IgnoreErrorRequest, error) {
	req := &apitypes.IgnoreErrorRequest{More: more}
	switch until {
	case "":
	case "spike":
		req.Spike = true
	default:
		if d, err := parseLifetime(until); err == nil && d > 0 {
			t := time.Now().UTC().Add(d)
			req.Until = &t
			break
		}
		t, err := parseWhen("until", until)
		if err != nil || until == "now" {
			return nil, &output.Error{Exit: output.ExitUsage, Message: fmt.Sprintf("--until %q isn't spike, a duration or a time", until),
				Hint: "Use spike, 24h, 7d or 2026-12-25T09:00Z (UTC)."}
		}
		req.Until = &t
	}
	return req, nil
}

// ignoreSpan is how long an ignored issue stays ignored, as text.
func ignoreSpan(i apitypes.ErrorIssue) string {
	switch {
	case i.IgnoredUntilSpike:
		return "until it spikes"
	case i.IgnoredUntil != nil:
		return "until " + i.IgnoredUntil.UTC().Format("2006-01-02 15:04 UTC")
	case i.IgnoredUntilCount > 0:
		return fmt.Sprintf("for %s more errors", itoa(max(i.IgnoredUntilCount-i.Count, 0)))
	}
	return "for good"
}

func newErrorUnignoreCmd(g *globals) *cobra.Command {
	return &cobra.Command{
		Use:   "unignore <id>",
		Short: "Stop ignoring an error issue (deploy); it stays resolved until seen again",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := errorID(args[0])
			if err != nil {
				return err
			}
			s, err := g.connect()
			if err != nil {
				return err
			}
			i, err := send[apitypes.ErrorIssue](cmd.Context(), s, http.MethodDelete, apiPrefix+"/errors/"+itoa(id)+"/ignore", nil)
			if err != nil {
				return err
			}
			return g.io.Print(i, func() error {
				g.io.Successf("No longer ignored: %s", i.Title)
				return nil
			})
		},
	}
}

func latestTrace(d apitypes.ErrorIssueDetail) string {
	t := d.LatestTrace
	if t == nil {
		return ""
	}
	return "dock traces show " + t.ID + " --at " + t.At.Format(time.RFC3339Nano) + " -p " + d.Project + " -e " + d.Environment + " -s " + d.Service
}
