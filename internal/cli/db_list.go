package cli

import (
	"strings"

	"github.com/spf13/cobra"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

func newDBListCmd(g *globals) *cobra.Command {
	var environment string
	cmd := &cobra.Command{
		Use:   "list",
		Short: "Every database of the organization, with its latest backup",
		Long: `Every database of the organization that you can see: its type, state,
memory, the services that use it, its latest backup and its server.
Databases of pull request previews are left out.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, err := g.connect()
			if err != nil {
				return err
			}
			list, err := get[[]apitypes.OrgDatabase](cmd.Context(), s, apiPrefix+"/org/databases")
			if err != nil {
				return err
			}
			if environment != "" {
				kept := []apitypes.OrgDatabase{}
				for _, d := range list {
					if d.Environment == environment {
						kept = append(kept, d)
					}
				}
				list = kept
			}
			return g.io.Print(list, func() error { return printDatabases(g, list) })
		},
	}
	cmd.Flags().StringVarP(&environment, "environment", "e", "", "only databases in environments of this name")
	return cmd
}

func printDatabases(g *globals, list []apitypes.OrgDatabase) error {
	if len(list) == 0 {
		g.io.Detail("No databases. Add one with `dock service create db --template postgres`.")
		return nil
	}
	tbl := g.io.Table("database", "type", "state", "memory", "used by", "backup", "server")
	for _, d := range list {
		memory := memText(d.EffectiveMemoryMB)
		if d.Usage != nil {
			memory = bytesize(d.Usage.MemoryBytes) + " of " + memory
		}
		backup := "none"
		if b := d.Backup; b != nil {
			backup = string(b.Status)
			if b.FinishedAt != nil {
				backup += " " + ago(*b.FinishedAt)
			}
		}
		tbl.Row(d.Project+"/"+d.Environment+"/"+d.Service, databaseType(d), knownState(d.Status), memory, dash(strings.Join(d.UsedBy, ", ")), backup, dash(d.Server))
	}
	return tbl.Flush()
}

// templateEngines are the engines of the templates not called after theirs.
var templateEngines = map[apitypes.Template]apitypes.DataEngine{
	apitypes.TemplatePgvector: apitypes.EnginePostgres,
	apitypes.TemplateMariaDB:  apitypes.EngineMySQL,
	apitypes.TemplateValkey:   apitypes.EngineRedis,
}

// databaseType is the product when Dock made it and it still runs that
// engine, else the engine.
func databaseType(d apitypes.OrgDatabase) string {
	if templateEngines[d.Template] == d.Engine {
		return string(d.Template)
	}
	return string(d.Engine)
}
