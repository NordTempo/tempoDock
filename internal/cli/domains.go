package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/cli/output"
)

func newDomainCmd(g *globals) *cobra.Command {
	cmd := group(&cobra.Command{Use: "domain", Short: "Manage a service's public hostnames"})
	cmd.AddCommand(newDomainListCmd(g), newDomainAddCmd(g), newDomainGenerateCmd(g), newDomainCheckCmd(g), newDomainRemoveCmd(g))
	return cmd
}

func newDomainListCmd(g *globals) *cobra.Command {
	var f targetFlags
	var wide bool
	cmd := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List domains with their status and the DNS records to create",
		Long: `List the service's domains with their status and the DNS record to create:
the TXT record that proves you control a custom hostname first, while it
isn't verified. Under each domain are its paths that go to other services;
paths of other services' domains that go to this one come last. --wide adds
each domain's URL, when the server last checked its DNS, and what the
hostname resolved to then. --json lists the service's own domains, each with
its paths.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, t, err := g.open(f, needService)
			if err != nil {
				return err
			}
			domains, err := get[[]apitypes.Domain](cmd.Context(), s, t.servicePath()+"/domains")
			if err != nil {
				return err
			}
			var paths []apitypes.DomainPath
			if !g.io.JSON {
				if paths, err = pathsTo(cmd.Context(), s, t); err != nil {
					return err
				}
			}
			return g.io.Print(domains, func() error {
				if len(domains)+len(paths) == 0 {
					g.io.Successf("%s has no domains. Add one with `dock domain add <host>` or `dock domain generate`.", t)
					return nil
				}
				headers := []string{"hostname", "status", "redirect", "dns"}
				if wide {
					headers = append(headers, "url", "checked", "resolves to")
				}
				tb := g.io.Table(headers...)
				pathRow := func(name, words string, p apitypes.DomainPath) {
					row := []string{name, words, "-", "-"}
					if wide {
						row = append(row, p.URL, "-", "-")
					}
					tb.Row(row...)
				}
				for _, d := range domains {
					dns := "-"
					switch {
					case d.Verification != nil:
						r := d.Verification
						dns = r.Type + " " + r.Name + " → " + r.Value
					case d.DNS != nil:
						dns = dnsWords(d.DNS)
					case d.Status != apitypes.DomainActive && !d.Private && len(d.DNSRecords) > 0:
						r := d.DNSRecords[0]
						dns = r.Type + " " + r.Name + " → " + r.Value
					}
					status := string(d.Status)
					if d.HomeOnly() {
						status = domainWords(d)
					}
					if d.StatusReason != "" {
						status += ": " + d.StatusReason
					}
					row := []string{d.Hostname, status, dash(d.RedirectTo), dns}
					if wide {
						row = append(row, d.URL, agoPtr(d.CheckedAt), dash(strings.Join(d.ResolvedIPs, ", ")))
					}
					tb.Row(row...)
					for _, p := range d.Paths {
						pathRow("  "+p.Path, pathWords("goes to "+p.To(), p), p)
					}
				}
				for _, p := range paths {
					pathRow(p.Hostname+p.Path, pathWords("path of the domain of "+p.Of(), p), p)
				}
				return tb.Flush()
			})
		},
	}
	f.add(cmd, needService)
	cmd.Flags().BoolVarP(&wide, "wide", "w", false, "also show the URL, the last DNS check and what the hostname resolved to")
	return cmd
}

// domainFlags are the options shared by `domain add` and `domain generate`.
type domainFlags struct {
	targetFlags
	detach  bool
	timeout time.Duration
}

func (f *domainFlags) add(cmd *cobra.Command) {
	f.targetFlags.add(cmd, needService)
	cmd.Flags().BoolVarP(&f.detach, "detach", "d", false, "don't wait for DNS and the certificate")
	cmd.Flags().DurationVar(&f.timeout, "timeout", 5*time.Minute, "how long to wait for DNS and the certificate")
}

func newDomainAddCmd(g *globals) *cobra.Command {
	var f domainFlags
	var redirect string
	var fromCloudflare, fromDNS, strip, move bool
	cmd := &cobra.Command{
		Use:   "add <hostname>[/path] [--dns | --cloudflare]",
		Short: "Add a hostname, or a path of one, and wait for DNS and its certificate",
		Long: `Add any hostname to the service. The exact DNS record to create is printed;
DNS can be set up before or after. Unless --detach, waits (up to --timeout)
while the server checks DNS and issues the certificate. Still waiting after
that is not an error: the server keeps checking. With --json, a hostname
waiting for its TXT record returns at once with the records to create.

A custom hostname is routed only once a TXT record proves your organization
controls it; the record to create is printed first, and ` + "`dock domain check`" + `
looks for it at once. Hostnames under the server's base domain, from a
connected zone, or added by an operator need none. A hostname another
organization has proved is refused.

--cloudflare adds a hostname in a zone connected to Dock (` + "`dock cloudflare zones`" + `)
and has Dock set up all it needs: it routes the hostname through the
server's Cloudflare tunnel (creating or adopting one) and creates its
proxied CNAME. On a direct server, the tunnel runs next to the public IP and
serves only such domains. A record Dock didn't make at that name is refused.

--dns adds a hostname from any connected zone (` + "`dock dns zones`" + `): a Cloudflare
zone's as --cloudflare does, another provider's (Hetzner, Route 53,
DigitalOcean, OVH, Porkbun) with an A record per IPv4 and an AAAA per IPv6
address of the server, kept up to date when the server or its addresses
change. A record at that name that points elsewhere is refused.

A wildcard, *.<zone>, serves every subdomain of a connected zone that no
other domain names. It is always added from Cloudflare: one proxied
wildcard CNAME to the tunnel. Quote it so the shell leaves the * alone.

With a path, that path of another service's domain goes to this service,
with everything under it: /api takes /api/users too. The domain is in the
same environment, or in another project on the same server where you can
deploy too.
The domain's own service keeps the rest, and the longest path that fits
wins. --strip-prefix gives the service the URL without the path in front;
--move takes a path that goes to another service already.`,
		Example: `  dock domain add shop.example.com -s web
  dock domain add shop.tempo.run -s web --cloudflare
  dock domain add shop.example.org -s web --dns
  dock domain add '*.tempo.run' -s web
  dock domain add shop.example.com/api -s api`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if host, path, ok := cutPath(args[0]); ok {
				if redirect != "" || fromCloudflare || fromDNS {
					return usageError("--redirect-to, --cloudflare and --dns are for a whole hostname, not a path", "Add "+host+" with them first, then the path to the service that gets it.")
				}
				return g.addPath(cmd.Context(), f, apitypes.SetPathRequest{Hostname: host, Path: path, StripPrefix: strip, Move: move})
			}
			if strip || move {
				return usageError("--strip-prefix and --move are for a path", "Name one: `dock domain add "+args[0]+"/api`.")
			}
			return g.addDomain(cmd.Context(), f, "/domains", apitypes.AddDomainRequest{Hostname: args[0], RedirectTo: redirect, Cloudflare: fromCloudflare, DNS: fromDNS})
		},
	}
	f.add(cmd)
	cmd.Flags().StringVar(&redirect, "redirect-to", "", "permanently redirect to this hostname instead of serving the service")
	cmd.Flags().BoolVar(&fromCloudflare, "cloudflare", false, "add it from a connected Cloudflare zone: Dock routes it through the server's tunnel")
	cmd.Flags().BoolVar(&fromDNS, "dns", false, "add it from any connected zone: Dock creates its records")
	cmd.Flags().BoolVar(&strip, "strip-prefix", false, "with a path: give the service the URL without the path in front")
	cmd.Flags().BoolVar(&move, "move", false, "with a path: take it from the service it goes to")
	cmd.MarkFlagsMutuallyExclusive("cloudflare", "dns")
	return cmd
}

func newDomainGenerateCmd(g *globals) *cobra.Command {
	var f domainFlags
	cmd := &cobra.Command{
		Use:   "generate",
		Short: "Give the service a hostname under the server's base domain",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return g.addDomain(cmd.Context(), f, "/domains/generate", nil)
		},
	}
	f.add(cmd)
	return cmd
}

// addDomain adds (or generates) a domain, prints the DNS record to create
// and waits for it to go live, like this:
//
//	Added shop.example.com → web (production)
//	Prove control:  TXT  _dock-challenge.shop.example.com  →  dock-verify=…
//	Point DNS:  A  shop.example.com  →  203.0.113.10
//	Waiting for the TXT record... ok. Waiting for DNS... ok. Issuing certificate... ok.
//	https://shop.example.com is live.
//
// When the service had to be redeployed to publish its port, that release
// is followed first, and its failure is the command's.
func (g *globals) addDomain(ctx context.Context, f domainFlags, path string, body any) error {
	s, t, err := g.open(f.targetFlags, needService)
	if err != nil {
		return err
	}
	var w *watcher
	if !f.detach {
		if w, err = g.watch(ctx, s, t); err != nil {
			return err
		}
		defer w.close()
	}
	dc, err := send[apitypes.DomainChange](ctx, s, http.MethodPost, t.servicePath()+path, body)
	if err != nil {
		return err
	}
	d := dc.Domain
	if !g.io.JSON {
		target := d.Service
		if d.RedirectTo != "" {
			target = "redirect to " + d.RedirectTo
		}
		_, _ = fmt.Fprintf(g.io.Out, "Added %s → %s (%s)\n", d.Hostname, target, d.Environment)
		if r := d.Verification; r != nil {
			_, _ = fmt.Fprintf(g.io.Out, "Prove control:  %s  %s  →  %s\n", r.Type, r.Name, r.Value)
		}
		viaTunnel := d.DNS != nil && (d.DNS.Provider == "" || d.DNS.Provider == "cloudflare")
		switch {
		case viaTunnel:
			_, _ = fmt.Fprintf(g.io.Out, "DNS: Dock routes it through the server's Cloudflare tunnel (zone %s)\n", d.DNS.Zone)
		case d.DNS != nil:
			for _, r := range d.DNSRecords {
				_, _ = fmt.Fprintf(g.io.Out, "DNS: Dock adds  %s  %s  →  %s  at %s (zone %s)\n", r.Type, r.Name, r.Value, providerTitle(d.DNS.Provider), d.DNS.Zone)
			}
		}
		for i, r := range d.DNSRecords {
			if d.DNS != nil {
				break
			}
			label := "Point DNS:"
			if i > 0 {
				label = "       or:"
			}
			_, _ = fmt.Fprintf(g.io.Out, "%s  %s  %s  →  %s\n", label, r.Type, r.Name, r.Value)
		}
	}

	if dc.Release != nil {
		if err := g.followPublish(ctx, s, w, d.Service, *dc.Release); err != nil {
			return err
		}
	}

	if w != nil && (!g.io.JSON || d.Verification == nil) {
		if dc.Domain, err = g.waitForDomain(ctx, w, t, d, f.timeout); err != nil {
			return err
		}
	}
	stale := g.staleUses(ctx, s, t)
	out := struct {
		apitypes.DomainChange
		// NeedsRedeploy are the variables that still have the service's
		// old address in a running release.
		NeedsRedeploy []apitypes.AddressUse `json:"needs_redeploy,omitempty"`
	}{dc, stale}
	return g.io.Print(out, func() error {
		defer g.warnStale(t, stale)
		switch dc.Domain.Status {
		case apitypes.DomainActive:
			live := " is live."
			if dc.Domain.Private {
				live = " is live on your network."
			}
			if _, err := fmt.Fprintln(g.io.Out, dc.Domain.URL+live); err != nil {
				return err
			}
			return g.printHome(dc.Domain)
		case apitypes.DomainError:
			return g.printHome(dc.Domain)
		default:
			if !f.detach {
				g.io.Warnf("Still %s after %s: %s", strings.ReplaceAll(string(dc.Domain.Status), "_", " "), f.timeout, dash(dc.Domain.StatusReason))
			}
			g.io.Progressf("The server keeps checking. See progress with `dock domain list`.")
			return nil
		}
	})
}

func domainWords(d apitypes.Domain) string {
	switch {
	case d.HomeOnly() && d.Status == apitypes.DomainError:
		return "needs a certificate, only on your network"
	case d.HomeOnly():
		return strings.ReplaceAll(string(d.Status), "_", " ") + ", only on your network"
	case d.Private && d.Status == apitypes.DomainWaitingForDNS:
		return "wrong address"
	}
	return strings.ReplaceAll(string(d.Status), "_", " ")
}

func (g *globals) printHome(d apitypes.Domain) error {
	if !d.HomeOnly() {
		return nil
	}
	if d.StatusReason != "" {
		g.io.Warnf("%s", d.StatusReason)
	}
	_, err := fmt.Fprintf(g.io.Out, "It points at %s, this server on your network. Only people there can open it.\n", strings.Join(d.ResolvedIPs, ", "))
	if err != nil || len(d.DNSRecords) == 0 || slices.Contains(d.ResolvedIPs, d.DNSRecords[0].Value) {
		return err
	}
	_, err = fmt.Fprintf(g.io.Out, "For everyone, point it at %s instead.\n", d.DNSRecords[0].Value)
	return err
}

// waitForDomain prints DNS and certificate progress from domain events
// until the domain is active, fails, or timeout passes. Timing out returns
// the domain as it was, without an error. The domain is also fetched again
// now and then, in case an event was missed.
func (g *globals) waitForDomain(ctx context.Context, w *watcher, t target, d apitypes.Domain, timeout time.Duration) (apitypes.Domain, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	refetch := func() {
		domains, err := get[[]apitypes.Domain](ctx, w.s, t.servicePath()+"/domains")
		if err != nil {
			return
		}
		for _, x := range domains {
			if x.Hostname == d.Hostname {
				d = x
			}
		}
	}

	refetch()
	const issuing = "Issuing certificate"
	open := ""
	step := func(name string) {
		if open == name || g.io.JSON {
			return
		}
		if open != "" {
			_, _ = fmt.Fprint(g.io.Err, " ok. ")
		}
		_, _ = fmt.Fprint(g.io.Err, name+"...")
		open = name
	}
	finish := func(word string) {
		if open != "" && !g.io.JSON {
			_, _ = fmt.Fprintln(g.io.Err, " "+word)
		}
		open = ""
	}
	for {
		switch d.Status {
		case apitypes.DomainActive:
			finish("ok.")
			return d, nil
		case apitypes.DomainError:
			if d.Private {
				word := "ok."
				if open == issuing {
					word = "failed."
				}
				finish(word)
				return d, nil
			}
			finish("failed.")
			return d, &output.Error{
				Exit:    output.ExitError,
				Message: fmt.Sprintf("%s: %s", d.Hostname, d.StatusReason),
				Hint:    "Fix the cause; the server keeps checking. See `dock domain list`.",
			}
		case apitypes.DomainIssuingCertificate:
			step(issuing)
		default:
			if d.Verified {
				step("Waiting for DNS")
			} else {
				step("Waiting for the TXT record")
			}
		}
		select {
		case <-ctx.Done():
			finish("")
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return d, nil
			}
			return d, ctx.Err()
		case <-tick.C:
			refetch()
		case ev, ok := <-w.events:
			if !ok {
				finish("")
				g.io.Warnf("Lost the live event stream.")
				return d, nil
			}
			if ev.Type == apitypes.EventDomain && ev.Domain.Hostname == d.Hostname && ev.Message != "removed" {
				d = *ev.Domain
			}
		}
	}
}

func newDomainCheckCmd(g *globals) *cobra.Command {
	var f targetFlags
	cmd := &cobra.Command{
		Use:   "check <hostname>",
		Short: "Check a domain's TXT record, DNS and certificate now",
		Long: `Check a domain now instead of at the server's next retry: its TXT record
while it isn't verified, then its DNS and certificate. Prints its status and
the record still to create.`,
		Example: `  dock domain check shop.example.com -s web`,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, t, err := g.open(f, needService)
			if err != nil {
				return err
			}
			d, err := send[apitypes.Domain](cmd.Context(), s, http.MethodPost, t.servicePath()+"/domains/"+url.PathEscape(args[0])+"/check", nil)
			if err != nil {
				return err
			}
			return g.io.Print(d, func() error {
				status := domainWords(d)
				if d.StatusReason != "" {
					status += ": " + d.StatusReason
				}
				_, err := fmt.Fprintf(g.io.Out, "%s: %s\n", d.Hostname, status)
				if r := d.Verification; err == nil && r != nil {
					_, err = fmt.Fprintf(g.io.Out, "Prove control:  %s  %s  →  %s\n", r.Type, r.Name, r.Value)
				}
				return err
			})
		},
	}
	f.add(cmd, needService)
	return cmd
}

func newDomainRemoveCmd(g *globals) *cobra.Command {
	var f targetFlags
	var yes bool
	cmd := &cobra.Command{
		Use:     "remove <hostname>[/path]",
		Aliases: []string{"rm"},
		Short:   "Remove a hostname, or a path of one; it stops routing right away",
		Long: `Remove a hostname from the service, with all its paths, or with a path stop
sending that path to the service, which is the one that gets it or the
domain's own: a shorter path's service gets it, or the
domain's own.`,
		Example: `  dock domain remove shop.example.com -s web
  dock domain remove shop.example.com/api -s api`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if host, path, ok := cutPath(args[0]); ok {
				return g.removePath(cmd.Context(), f, host, path, yes)
			}
			s, t, err := g.open(f, needService)
			if err != nil {
				return err
			}
			host := args[0]
			domains, err := get[[]apitypes.Domain](cmd.Context(), s, t.servicePath()+"/domains")
			if err != nil {
				return err
			}
			if !yes {
				if err := g.io.Confirm(fmt.Sprintf("Remove %s from %s? It stops serving traffic immediately%s.", host, t, withItsPaths(domains, host)), "yes"); err != nil {
					return err
				}
			}
			left := redirectsTo(domains, host)
			if err := del(cmd.Context(), s, t.servicePath()+"/domains/"+url.PathEscape(host)); err != nil {
				return err
			}
			stale := g.staleUses(cmd.Context(), s, t)
			v := struct {
				Hostname string `json:"hostname"`
				Removed  bool   `json:"removed"`
				// RedirectsLeft are the service's hostnames that still
				// redirect to the removed one.
				RedirectsLeft []string `json:"redirects_left,omitempty"`
				// NeedsRedeploy are the variables that still have the
				// service's old address in a running release.
				NeedsRedeploy []apitypes.AddressUse `json:"needs_redeploy,omitempty"`
			}{host, true, left, stale}
			return g.io.Print(v, func() error {
				g.io.Successf("Removed %s from %s", host, t)
				for _, from := range left {
					g.io.Warnf("%s still redirects to %s, which no longer serves. Remove it too: `dock domain remove %s %s`", from, host, from, t.flags())
				}
				g.warnStale(t, stale)
				return nil
			})
		},
	}
	f.add(cmd, needService)
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "don't ask for confirmation")
	return cmd
}

// redirectsTo lists the hostnames among domains that redirect to host,
// compared the way Dock stores hostnames (lower case, no trailing dot).
func redirectsTo(domains []apitypes.Domain, host string) []string {
	host = storedHost(host)
	var out []string
	for _, d := range domains {
		if d.RedirectTo == host && d.Hostname != host {
			out = append(out, d.Hostname)
		}
	}
	return out
}

// withItsPaths names the paths that stop when host is removed, for the
// question that asks: ", and so do its paths: /api (api), /docs (docs)".
func withItsPaths(domains []apitypes.Domain, host string) string {
	i := slices.IndexFunc(domains, func(d apitypes.Domain) bool { return d.Hostname == storedHost(host) })
	if i < 0 || len(domains[i].Paths) == 0 {
		return ""
	}
	names := make([]string, len(domains[i].Paths))
	for j, p := range domains[i].Paths {
		names[j] = p.Path + " (" + p.To() + ")"
	}
	return ", and so do its paths: " + strings.Join(names, ", ")
}

// storedHost is host the way Dock stores hostnames.
func storedHost(host string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
}

// dnsWords describes how Dock routes a domain through its tunnel, for
// `domain list`.
func dnsWords(d *apitypes.DomainDNS) string {
	who := providerTitle(d.Provider)
	if d.Reason != "" && d.Status == apitypes.DNSError {
		return who + " error: " + d.Reason
	}
	return who + " " + string(d.Status)
}

// providerTitle is a DNS provider's name as people write it.
func providerTitle(p string) string {
	if p == "" || p == "cloudflare" {
		return "Cloudflare"
	}
	return apitypes.DNSProvider(p).Title()
}
