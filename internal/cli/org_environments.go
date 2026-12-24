package cli

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/spf13/cobra"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

func newOrgEnvironmentCmd(g *globals) *cobra.Command {
	cmd := group(&cobra.Command{
		Use:   "environment",
		Short: "The organization's environments and the servers they run on",
		Long: `The environments the organization's projects use, and the servers they
run on: where new ones are created, and where moves and drains may take
them. Every organization has production, and previews for the
previews of pull requests; both start on any server. Existing environments
stay where they are when this changes.`,
	})
	const path = apiPrefix + "/org/environments"
	list := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List the organization's environments (servers: admins only)",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, err := g.connect()
			if err != nil {
				return err
			}
			envs, err := get[[]apitypes.OrgEnvironment](cmd.Context(), s, path)
			if err != nil {
				return err
			}
			return g.io.Print(envs, func() error {
				t := g.io.Table("environment", "runs on", "projects")
				for _, e := range envs {
					t.Row(e.Name, runsOn(e), itoa(int64(e.Projects)))
				}
				return t.Flush()
			})
		},
	}
	var req apitypes.SetOrgEnvironmentRequest
	set := &cobra.Command{
		Use:   "set <environment> --server <name> [--server <name>...] | --any-server",
		Short: "Add an environment, or change the servers it runs on (admin)",
		Long: `Add an environment to the organization, or change which servers it
runs on: where new ones are created, and where moves and drains may take
the ones there are. With several servers a new one goes where its project
already runs while a fifth of that server's memory is free, otherwise to
the one using the smallest share of its memory. When none of them can take
it, creating it is refused.`,
		Example: `  dock org environment set production --server tools-1
  dock org environment set staging --server lab-1 --server lab-2
  dock org environment set previews --any-server`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(req.Servers) == 0 && !req.AnyServer {
				return usageError("no server for "+args[0], "Pass --server <name>, once per server, or --any-server.")
			}
			s, err := g.connect()
			if err != nil {
				return err
			}
			e, err := send[apitypes.OrgEnvironment](cmd.Context(), s, http.MethodPut, path+"/"+url.PathEscape(args[0]), req)
			if err != nil {
				return err
			}
			return g.io.Print(e, func() error {
				g.io.Successf("New %s environments run on %s", e.Name, runsOn(e))
				return nil
			})
		},
	}
	set.Flags().StringSliceVar(&req.Servers, "server", nil, "a server it runs on, repeatable")
	set.Flags().BoolVar(&req.AnyServer, "any-server", false, "run on any server the organization may use")
	set.MarkFlagsMutuallyExclusive("server", "any-server")
	remove := &cobra.Command{
		Use:     "remove <environment>",
		Aliases: []string{"rm"},
		Short:   "Take an environment off the organization's list; projects that have it keep it (admin)",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := g.connect()
			if err != nil {
				return err
			}
			if err := del(cmd.Context(), s, path+"/"+url.PathEscape(args[0])); err != nil {
				return err
			}
			v := struct {
				Environment string `json:"environment"`
				Removed     bool   `json:"removed"`
			}{args[0], true}
			return g.io.Print(v, func() error {
				g.io.Successf("Removed %s from the organization's environments", args[0])
				return nil
			})
		},
	}
	cmd.AddCommand(list, set, remove)
	return cmd
}

func runsOn(e apitypes.OrgEnvironment) string {
	names := make([]string, len(e.Servers))
	for i, s := range e.Servers {
		if names[i] = s.Name; !s.Online {
			names[i] += " (offline)"
		}
	}
	switch {
	case e.AnyServer && len(names) == 0:
		return "any server"
	case e.AnyServer:
		return "any server: " + strings.Join(names, ", ")
	case e.Servers == nil:
		return "chosen servers"
	case len(names) == 0:
		return "no server"
	}
	return strings.Join(names, ", ")
}
