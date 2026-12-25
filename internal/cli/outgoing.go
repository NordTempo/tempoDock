package cli

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// newOutgoingCmd is `dock outgoing`: the requests a service makes to other
// sites (ADR 2026-12-23-outgoing-requests).
func newOutgoingCmd(g *globals) *cobra.Command {
	var f targetFlags
	var r, host string
	cmd := &cobra.Command{
		Use:   "outgoing",
		Short: "The other sites the service calls: how often, and what they refuse",
		Long: `The HTTP requests the service makes to other sites, by host: how many, the
peak a minute (averaged over five minutes, past 24h over an hour), how many the site refused (403 or 429) and how many failed
(5xx, or no answer). --host shows what one site answered and the paths
asked for.

Dock counts them from the traces the service's OpenTelemetry SDK sends, all
of them, also those it doesn't keep a trace of. Query strings are never
kept, and IDs in paths are :id.`,
		Example: "dock outgoing -s api\ndock outgoing -s api --range 7d --host api.stripe.com",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, t, err := g.open(f, needService)
			if err != nil {
				return err
			}
			o, err := get[apitypes.ServiceOutgoing](cmd.Context(), s, t.servicePath()+"/outgoing?"+url.Values{"range": {r}, "host": {host}}.Encode())
			if err != nil {
				return err
			}
			return g.io.Print(o, func() error {
				if o.Totals.Requests == 0 {
					g.io.Successf("%s", outgoingNone(t.String(), o))
					return nil
				}
				if host == "" {
					tb := g.io.Table("host", "requests", "peak", "refused", "failed", "p95")
					for _, h := range o.Hosts {
						tb.Row(h.Host, itoa(h.Requests), fmt.Sprintf("%.0f/min", h.PeakPerMinute), itoa(h.Refused), itoa(h.Failed), latency(h.P95MS))
					}
					if h := o.OtherHosts; h != nil {
						tb.Row("other hosts", itoa(h.Requests), "", itoa(h.Refused), itoa(h.Failed), latency(h.P95MS))
					}
					return tb.Flush()
				}
				tot := o.Totals
				err := g.io.Fields(
					"range", fmt.Sprintf("last %s, since %s", o.Range, o.Since.Local().Format("Jan 2 15:04")),
					"requests", itoa(tot.Requests),
					"refused", itoa(tot.Refused),
					"failed", itoa(tot.Failed),
					"p95", latency(tot.P95MS),
				)
				if err != nil {
					return err
				}
				_, _ = io.WriteString(g.io.Out, "\n")
				tb := g.io.Table("answer", "requests")
				for _, a := range o.Answers {
					tb.Row(answerName(a.Status), itoa(a.Requests))
				}
				if err := tb.Flush(); err != nil || len(o.Paths) == 0 {
					return err
				}
				_, _ = io.WriteString(g.io.Out, "\n")
				tb = g.io.Table("method", "path", "requests", "refused")
				for _, p := range o.Paths {
					tb.Row(p.Method, p.Path, itoa(p.Requests), itoa(p.Refused))
				}
				return tb.Flush()
			})
		},
	}
	f.add(cmd, needService)
	cmd.Flags().StringVar(&r, "range", "24h", "24h, 7d or 30d")
	cmd.Flags().StringVar(&host, "host", "", "one host, as the list shows it")
	return cmd
}

func outgoingNone(service string, o apitypes.ServiceOutgoing) string {
	switch o.Tracing {
	case apitypes.OutgoingTracingOff:
		return "Tracing is off, so Dock can't see what " + service + " calls; an operator turns it on with `dock tracing on`."
	case apitypes.OutgoingElsewhere:
		return service + " sets " + o.ExportsElsewhere + ", so it sends its traces there and Dock can't see what it calls."
	case apitypes.OutgoingUnreachable:
		return "Apps on the server of " + service + " can't send Dock traces, so it can't see what it calls."
	case apitypes.OutgoingOldServer:
		return "The server of " + service + " runs an older Dock that doesn't count this; an operator updates it with `dock update apply`."
	case apitypes.OutgoingSilent:
		return "The app in " + service + " doesn't report the requests it makes, so Dock can't see them. Add an OpenTelemetry SDK (docs/guide/tracing.md), or deploy again if it has one."
	case apitypes.OutgoingTraced:
	}
	if o.Host != "" {
		return fmt.Sprintf("%s made no requests to %s in the last %s.", service, o.Host, o.Range)
	}
	return fmt.Sprintf("%s made no requests to other sites in the last %s.", service, o.Range)
}

func answerName(status int) string {
	if status == 0 {
		return "no answer"
	}
	return strconv.Itoa(status) + " " + http.StatusText(status)
}
