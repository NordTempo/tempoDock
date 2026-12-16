package cli

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/spf13/cobra"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// DNS connections besides Cloudflare (ADR 2026-12-16-dns-providers):
// credentials with which Dock adds the records of domains from a
// provider's zones and of wildcard certificates. The org's own by
// default; --platform for the platform's.

const dnsCredentialsHelp = `Credentials come on stdin, one value per line, in this order:
  hetzner        an API token with Read & Write (Hetzner Console › Security › API tokens)
  digitalocean   a personal access token with domain read and write
  route53        access key ID, secret access key (IAM: route53:ListHostedZones,
                 route53:ListResourceRecordSets, route53:ChangeResourceRecordSets)
  ovh            application key, application secret, consumer key (rights:
                 GET /domain/zone/*, POST and DELETE /domain/zone/*/record*,
                 POST /domain/zone/*/refresh); --endpoint ovh-ca or ovh-us outside Europe
  porkbun        API key, secret API key (turn on API access for each domain)
Dock only removes values it added, and never changes a record that points
somewhere else.`

func newDNSCmd(g *globals) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "dns",
		Short: "DNS connections: domains from Hetzner, Route 53, DigitalOcean, OVH, Porkbun (admin; --platform: operators)",
		Long: `List the organization's connections to DNS providers besides Cloudflare
(` + "`dock cloudflare`" + `). With one, ` + "`dock domain add <host> --dns`" + ` adds a hostname
from its zones and Dock points it at the server's public addresses (A and
AAAA records), keeping them right when the server or its addresses change.
A platform connection's zone that holds a server's base domain gets that
base domain a wildcard certificate. Credentials are never shown.

--platform lists the platform's connections instead, for operators; a
shared one's zones are open to every organization's domains.

` + dnsCredentialsHelp,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, err := g.connect()
			if err != nil {
				return err
			}
			list, err := get[[]apitypes.DNSConnection](cmd.Context(), s, withPlatform(cmd, apiPrefix+"/dns"))
			if err != nil {
				return err
			}
			platform, _ := cmd.Flags().GetBool("platform")
			return g.io.Print(list, func() error {
				if len(list) == 0 {
					g.io.Detail("No DNS connections. Add one with `dock dns add <name> --provider hetzner --credentials-stdin`" + platformFlag(platform) + ".")
					return nil
				}
				cols := []string{"name", "provider", "zones", "domains", "status", "changed"}
				if platform {
					cols = append(cols, "shared")
				}
				t := g.io.Table(cols...)
				for _, d := range list {
					status := string(d.Status)
					if d.StatusReason != "" {
						status += ": " + d.StatusReason
					}
					row := []string{d.Name, d.Provider.Title(), orDash(strings.Join(d.Zones, ", ")), fmt.Sprint(d.Records), status, ago(d.UpdatedAt) + " by " + d.UpdatedBy}
					if platform {
						row = append(row, yesNo(d.Shared))
					}
					t.Row(row...)
				}
				return t.Flush()
			})
		},
	}
	cmd.PersistentFlags().Bool("platform", false, "the platform's connections instead of the organization's (operators)")
	cmd.AddCommand(newDNSAddCmd(g), newDNSSetCmd(g), newDNSRefreshCmd(g), newDNSRemoveCmd(g), newDNSZonesCmd(g), newDNSRetryCmd(g))
	return cmd
}

// readCredentials reads a provider's values from stdin, one per line.
func readCredentials(g *globals, kind apitypes.DNSProvider, endpoint, cmdline string) (apitypes.DNSCredentials, error) {
	b, err := io.ReadAll(io.LimitReader(g.io.In, maxSecretInput))
	if err != nil {
		return apitypes.DNSCredentials{}, err
	}
	var vals []string
	for _, l := range strings.Split(string(b), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			vals = append(vals, l)
		}
	}
	at := func(i int) string {
		if i < len(vals) {
			return vals[i]
		}
		return ""
	}
	var cr apitypes.DNSCredentials
	switch kind {
	case apitypes.DNSHetzner, apitypes.DNSDigitalOcean:
		cr.Token = at(0)
	case apitypes.DNSOVH:
		cr.KeyID, cr.Secret, cr.ConsumerKey, cr.Endpoint = at(0), at(1), at(2), endpoint
	default:
		cr.KeyID, cr.Secret = at(0), at(1)
	}
	if err := cr.Check(kind); err != nil {
		return cr, usageError("--credentials-stdin: "+err.Error(), fmt.Sprintf("Pipe the values in, one per line: `printf '%%s\\n' \"$KEY\" ... | %s`.\n\n%s", cmdline, dnsCredentialsHelp))
	}
	return cr, nil
}

func printDNS(g *globals, cmd *cobra.Command, d apitypes.DNSConnection, verb string) error {
	platform, _ := cmd.Flags().GetBool("platform")
	return g.io.Print(d, func() error {
		g.io.Successf("%s %s connection %s", verb, d.Provider.Title(), d.Name)
		if len(d.ZonesAdded) > 0 {
			g.io.Detail("Zones added: " + strings.Join(d.ZonesAdded, ", ") + ".")
		}
		if len(d.ZonesDropped) > 0 {
			g.io.Detail("Zones dropped: " + strings.Join(d.ZonesDropped, ", ") + ". Their domains move to another connection that has the zone, where there is one.")
		}
		if len(d.DomainsFailed) > 0 {
			g.io.Detail("No other connection may use the zone of " + strings.Join(d.DomainsFailed, ", ") + ", so Dock no longer keeps their records: give a connection the zone, then `dock dns refresh <name>`.")
		}
		switch {
		case len(d.Zones) == 0:
			g.io.Detail("No domains can be added from it yet: give the credentials access to some zones, then `dock dns refresh " + d.Name + platformFlag(platform) + "`.")
		case platform && !d.Shared:
			g.io.Detail("Its zones are the platform's own: " + strings.Join(d.Zones, ", ") + ". A server's base domain in them gets a wildcard certificate. Share them with organizations with `dock dns set " + d.Name + " --platform --shared`.")
		case platform:
			g.io.Detail("Every organization's domains can be added from " + strings.Join(d.Zones, ", ") + " (`dock domain add <host> --dns`).")
		default:
			g.io.Detail("This organization's domains can be added from " + strings.Join(d.Zones, ", ") + " (`dock domain add <host> --dns`).")
		}
		return nil
	})
}

func newDNSAddCmd(g *globals) *cobra.Command {
	var provider, endpoint string
	var credsStdin, shared bool
	cmd := &cobra.Command{
		Use:   "add <name> --provider <provider> --credentials-stdin [--endpoint <region>] [--platform [--shared]]",
		Short: "Add a DNS connection (admin; --platform: operators)",
		Long: `Add a connection to a DNS provider for the organization (with --platform,
for the platform). Dock signs in and lists the zones before saving it;
zones whose records it can't read are left out. --shared (with --platform)
lets every organization's domains use its zones.

` + dnsCredentialsHelp,
		Example: `  printf %s "$HCLOUD_TOKEN" | dock dns add hetzner --provider hetzner --credentials-stdin
  printf '%s\n' "$AWS_ACCESS_KEY_ID" "$AWS_SECRET_ACCESS_KEY" | dock dns add aws --provider route53 --credentials-stdin --platform`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			kind := apitypes.DNSProvider(provider)
			if !kind.Known() {
				return usageError(apitypes.UnknownDNSProvider(kind).Error(), "Name it with --provider.")
			}
			if !credsStdin {
				return usageError("the credentials are required", "Pipe them in with --credentials-stdin; they never go in an argument.\n\n"+dnsCredentialsHelp)
			}
			cr, err := readCredentials(g, kind, endpoint, "dock dns add "+args[0]+" --provider "+provider+" --credentials-stdin")
			if err != nil {
				return err
			}
			s, err := g.connect()
			if err != nil {
				return err
			}
			req := apitypes.CreateDNSConnectionRequest{Name: args[0], Provider: kind, Credentials: cr, Shared: shared}
			d, err := send[apitypes.DNSConnection](cmd.Context(), s, http.MethodPost, withPlatform(cmd, apiPrefix+"/dns"), req)
			if err != nil {
				return err
			}
			return printDNS(g, cmd, d, "Added")
		},
	}
	cmd.Flags().StringVar(&provider, "provider", "", "hetzner, route53, digitalocean, ovh or porkbun")
	cmd.Flags().BoolVar(&credsStdin, "credentials-stdin", false, "read the credentials from stdin, one value per line")
	cmd.Flags().StringVar(&endpoint, "endpoint", "", "OVH's API region: ovh-eu (default), ovh-ca or ovh-us")
	cmd.Flags().BoolVar(&shared, "shared", false, "with --platform: every organization's domains may use its zones")
	return cmd
}

func newDNSSetCmd(g *globals) *cobra.Command {
	var endpoint string
	var credsStdin, shared bool
	cmd := &cobra.Command{
		Use:   "set <name> [--credentials-stdin [--endpoint <region>]] [--platform --shared[=false]]",
		Short: "Give a DNS connection new credentials, or share it (admin; --platform: operators)",
		Long: `Give a DNS connection new credentials, checked like new ones; its zones are
listed again, and the zones added and dropped are shown. A connection whose
credentials the provider refused works again, and its records resume.

With --platform, --shared lets every organization's domains use the
connection's zones, and --shared=false stops that.

` + dnsCredentialsHelp,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var req apitypes.UpdateDNSConnectionRequest
			if cmd.Flags().Changed("shared") {
				req.Shared = &shared
			}
			if !credsStdin && req.Shared == nil {
				return usageError("the new credentials are required", "Pipe them in with --credentials-stdin; to list new zones with the same ones, use `dock dns refresh`.")
			}
			s, err := g.connect()
			if err != nil {
				return err
			}
			path := withPlatform(cmd, apiPrefix+"/dns/"+url.PathEscape(args[0]))
			if credsStdin {
				cur, err := get[[]apitypes.DNSConnection](cmd.Context(), s, withPlatform(cmd, apiPrefix+"/dns"))
				if err != nil {
					return err
				}
				var kind apitypes.DNSProvider
				for _, d := range cur {
					if d.Name == args[0] {
						kind = d.Provider
					}
				}
				if kind == "" {
					return usageError("no DNS connection named "+args[0], "`dock dns` lists them.")
				}
				cr, err := readCredentials(g, kind, endpoint, "dock dns set "+args[0]+" --credentials-stdin")
				if err != nil {
					return err
				}
				req.Credentials = &cr
			}
			d, err := send[apitypes.DNSConnection](cmd.Context(), s, http.MethodPatch, path, req)
			if err != nil {
				return err
			}
			return printDNS(g, cmd, d, "Saved")
		},
	}
	cmd.Flags().BoolVar(&credsStdin, "credentials-stdin", false, "read the credentials from stdin, one value per line")
	cmd.Flags().StringVar(&endpoint, "endpoint", "", "OVH's API region: ovh-eu, ovh-ca or ovh-us; the current one when left out")
	cmd.Flags().BoolVar(&shared, "shared", false, "with --platform: every organization's domains may use its zones")
	return cmd
}

func newDNSRefreshCmd(g *globals) *cobra.Command {
	return &cobra.Command{
		Use:   "refresh <name>",
		Short: "List a DNS connection's zones again (admin; --platform: operators)",
		Long: `Sign in again and list the connection's zones, after zones were added or
taken away at the provider, or a permission was fixed. Its failed records are
tried again.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := g.connect()
			if err != nil {
				return err
			}
			d, err := send[apitypes.DNSConnection](cmd.Context(), s, http.MethodPost, withPlatform(cmd, apiPrefix+"/dns/"+url.PathEscape(args[0])+"/refresh"), nil)
			if err != nil {
				return err
			}
			return printDNS(g, cmd, d, "Refreshed")
		},
	}
}

func newDNSRemoveCmd(g *globals) *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:   "remove <name>",
		Short: "Remove a DNS connection (admin; --platform: operators)",
		Long: `Remove a DNS connection. Its domains' records move to another connection that
has their zone; Dock forgets the rest, whose records stay at the provider.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !yes {
				q := fmt.Sprintf("Remove DNS connection %s? Its domains move to another connection with their zone; the records of the rest stay at the provider, no longer kept by Dock.", args[0])
				if err := g.io.Confirm(q, "yes"); err != nil {
					return err
				}
			}
			s, err := g.connect()
			if err != nil {
				return err
			}
			if err := del(cmd.Context(), s, withPlatform(cmd, apiPrefix+"/dns/"+url.PathEscape(args[0]))); err != nil {
				return err
			}
			return g.io.Print(map[string]string{"removed": args[0]}, func() error {
				g.io.Successf("Removed DNS connection %s", args[0])
				return nil
			})
		},
	}
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "don't ask for confirmation")
	return cmd
}

func newDNSZonesCmd(g *globals) *cobra.Command {
	return &cobra.Command{
		Use:   "zones",
		Short: "List every zone domains can be added from",
		Long: `List the zones the organization's domains may use, Cloudflare's and other
providers': its own connections' and those the platform shares. A hostname
in one can be added with ` + "`dock domain add <host> --dns`" + `.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, err := g.connect()
			if err != nil {
				return err
			}
			list, err := get[[]apitypes.DNSZone](cmd.Context(), s, apiPrefix+"/dns/zones")
			if err != nil {
				return err
			}
			return g.io.Print(list, func() error {
				if len(list) == 0 {
					g.io.Detail("No zones are connected for this organization; its admins add a connection with `dock dns add` or `dock cloudflare add`.")
					return nil
				}
				t := g.io.Table("zone", "provider", "connection", "from")
				for _, z := range list {
					from := "organization"
					if z.Platform {
						from = "platform"
					}
					t.Row(z.Name, providerTitle(z.Provider), z.Connection, from)
				}
				return t.Flush()
			})
		},
	}
}

func newDNSRetryCmd(g *globals) *cobra.Command {
	return &cobra.Command{
		Use:   "retry",
		Short: "Try failed DNS records and wildcard certificates again (operators)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, err := g.connect()
			if err != nil {
				return err
			}
			r, err := send[apitypes.DNSRetried](cmd.Context(), s, http.MethodPost, apiPrefix+"/dns/retry", nil)
			if err != nil {
				return err
			}
			return g.io.Print(r, func() error {
				g.io.Successf("Retrying %d failed records and certificates; `dock domain list` and `dock address` show how it goes", r.Retried)
				return nil
			})
		},
	}
}
