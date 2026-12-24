package cli

import (
	"net/http"

	"github.com/spf13/cobra"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

func newDBCreateCmd(g *globals) *cobra.Command {
	var req apitypes.CreateDatabaseRequest
	var template, kind string
	cmd := &cobra.Command{
		Use:   "create <name>",
		Short: "Create a database that several projects can use",
		Long: `Creates a database that several projects of the organization can use, and
deploys it: a Postgres, or the --type named. It is an ordinary service in a project of its own, both named
<name>, so logs, backups and settings work on it as on any other:

  dock db create main
  dock logs -p main -s main

A database for another environment holds data of its own:

  dock db create main -e staging

A database for one project alone is a service in it instead:
` + "`dock service create db --template postgres`" + `.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := g.connect()
			if err != nil {
				return err
			}
			req.Name, req.Template, req.Kind = args[0], apitypes.Template(template), apitypes.EnvironmentKind(kind)
			svc, err := send[apitypes.Service](cmd.Context(), s, http.MethodPost, apiPrefix+"/org/databases", req)
			if err != nil {
				return err
			}
			return g.io.Print(svc, func() error {
				g.io.Successf("Created %s for %s; it is deploying", svc.Name, svc.Environment)
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&template, "type", "", "postgres (default), pgvector, mysql or mariadb")
	cmd.Flags().StringVarP(&req.Environment, "environment", "e", "", "the environment it is for, one of the organization's (default production)")
	_ = cmd.RegisterFlagCompletionFunc("environment", completion(needServer, 0, listOrgEnvironments))
	cmd.Flags().StringVar(&kind, "kind", "", "production or non_production (default: by the environment's name)")
	cmd.Flags().StringVar(&req.Server, "server", "", "the server it runs on (operators; default: chosen by Dock)")
	return cmd
}
