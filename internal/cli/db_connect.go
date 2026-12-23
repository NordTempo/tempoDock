package cli

import (
	"cmp"
	"net/http"
	"net/url"
	"strings"

	"github.com/spf13/cobra"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

func sharedDatabasePath(name string) string {
	return apiPrefix + "/org/databases/" + url.PathEscape(name)
}

func newDBConnectionsCmd(g *globals) *cobra.Command {
	var environment string
	cmd := &cobra.Command{
		Use:   "connections <database>",
		Short: "The projects connected to a shared database",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := g.connect()
			if err != nil {
				return err
			}
			path := sharedDatabasePath(args[0])
			if environment != "" {
				path += "?environment=" + url.QueryEscape(environment)
			}
			db, err := get[apitypes.SharedDatabase](cmd.Context(), s, path)
			if err != nil {
				return err
			}
			return g.io.Print(db, func() error { return printSharedDatabase(g, db) })
		},
	}
	cmd.Flags().StringVarP(&environment, "environment", "e", "", "the database's environment (default production)")
	return cmd
}

func printSharedDatabase(g *globals, db apitypes.SharedDatabase) error {
	if db.Trouble != "" {
		g.io.Warnf("%s isn't up to date with who is connected, and Dock keeps trying: %s", db.Name, db.Trouble)
	}
	if len(db.Connections) > 0 {
		tbl := g.io.Table("project", "data", "may", "services", "connections", "login")
		for _, c := range db.Connections {
			data := c.Data
			if c.Owner != "" {
				data = c.Owner + "'s " + c.Data
			}
			tbl.Row(c.Project+"/"+c.Environment, data, accessText(c.Access), dash(strings.Join(c.Services, ", ")), "up to "+itoa(int64(c.ConnectionLimit)), c.Login)
		}
		if err := tbl.Flush(); err != nil {
			return err
		}
	} else if db.Hidden == 0 {
		g.io.Detail("No project is connected. Connect one with `dock db connect " + db.Name + " -p <project>`.")
	}
	if db.Hidden > 0 {
		g.io.Detail(plural(db.Hidden, "connection") + " of projects you can't see.")
	}
	if len(db.Unused) > 0 {
		g.io.Detail("Used by nobody: " + strings.Join(db.Unused, ", ") + ".")
	}
	g.io.Detail("Room for " + plural(db.ConnectionsLeft, "more connection") + ".")
	return nil
}

func accessText(a apitypes.DatabaseAccess) string {
	switch a {
	case apitypes.DatabaseOwner:
		return "change the tables"
	case apitypes.DatabaseWrite:
		return "change the rows"
	default:
		return "read"
	}
}

func newDBConnectCmd(g *globals) *cobra.Command {
	var f targetFlags
	var req apitypes.ConnectDatabaseRequest
	var write bool
	cmd := &cobra.Command{
		Use:   "connect <database>",
		Short: "Connect a project to a shared database",
		Long: `Gives a project a login to a shared database and sets the service's
DATABASE_URL to it, which deploys the service. The project gets a database
of its own there:

  dock db connect main -p docs -s web

or uses the tables of a project that is there already, read only unless
you say --write. Only the project that owns the tables can change them:

  dock db connect main -p docs -s web --data inbox --variable INBOX_URL

Other services of the project use the same login with
DATABASE_URL='${{main.DATABASE_URL}}'.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, t, err := g.open(f, needProject)
			if err != nil {
				return err
			}
			req.Project, req.Environment, req.Service = t.Project, t.Environment, t.Service
			if write {
				req.Access = apitypes.DatabaseWrite
			}
			c, err := send[apitypes.DatabaseConnection](cmd.Context(), s, http.MethodPost, sharedDatabasePath(args[0])+"/connections", req)
			if err != nil {
				return err
			}
			return g.io.Print(c, func() error {
				to := "a database of its own"
				if c.Owner != "" {
					to = c.Owner + "'s database, where it may " + accessText(c.Access)
				}
				g.io.Successf("Connected %s/%s to %s: %s", c.Project, c.Environment, args[0], to)
				g.io.Detail("${{" + c.Name + ".DATABASE_URL}} is its address; " + strings.Join(c.Services, ", ") + " deploys with it.")
				return nil
			})
		},
	}
	f.add(cmd, needService)
	cmd.Flags().StringVar(&req.Data, "data", "", "use this database of another project (default: a new one)")
	cmd.Flags().BoolVar(&write, "write", false, "with --data: change its rows too (default: read only)")
	cmd.Flags().StringVar(&req.Variable, "variable", "", "the variable to set (default DATABASE_URL)")
	cmd.Flags().IntVar(&req.Limit, "limit", 0, "connections it may have open at once (default 10)")
	return cmd
}

func newDBDisconnectCmd(g *globals) *cobra.Command {
	var f targetFlags
	var data string
	cmd := &cobra.Command{
		Use:   "disconnect <database>",
		Short: "Remove a project's access to a shared database",
		Long: `The project's password stops working at once and the variables that used it
are unset, which deploys their services. Its data stays in the database.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, t, err := g.open(f, needProject)
			if err != nil {
				return err
			}
			path := sharedDatabasePath(args[0]) + "/connections/" + url.PathEscape(t.Project) + "/" + url.PathEscape(cmp.Or(t.Environment, "production"))
			if data != "" {
				path += "?data=" + url.QueryEscape(data)
			}
			out, err := send[apitypes.DatabaseDisconnected](cmd.Context(), s, http.MethodDelete, path, nil)
			if err != nil {
				return err
			}
			return g.io.Print(out, func() error {
				g.io.Successf("Disconnected %s from %s; its data stays there", t.Project, args[0])
				if len(out.Unset) > 0 {
					g.io.Detail("Unset " + strings.Join(out.Unset, ", ") + ".")
				}
				if out.Note != "" {
					g.io.Warnf("%s", out.Note)
				}
				return nil
			})
		},
	}
	f.add(cmd, needEnvironment)
	cmd.Flags().StringVar(&data, "data", "", "which database's connection, when the project has several")
	return cmd
}
