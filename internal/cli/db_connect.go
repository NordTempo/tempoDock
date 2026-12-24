package cli

import (
	"cmp"
	"fmt"
	"maps"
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
DATABASE_URL='${{main.DATABASE_URL}}'.

--from moves the project's own Postgres in: the new database gets its data
and every service that uses it uses the shared one instead. Writing waits
while it is copied. The old one is kept, read only:

  dock db connect main -p shop --from db`,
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
				if req.From != "" {
					g.io.Successf("Moved %s of %s/%s into %s", req.From, c.Project, c.Environment, args[0])
					g.io.Detail(cmp.Or(strings.Join(c.Services, ", "), "No service") + " uses it now. " + req.From + " is kept, read only: archive it once all works.")
					return nil
				}
				g.io.Successf("Connected %s/%s to %s: %s", c.Project, c.Environment, args[0], to)
				g.io.Detail("${{" + c.Name + ".DATABASE_URL}} is its address; " + strings.Join(c.Services, ", ") + " deploys with it.")
				return nil
			})
		},
	}
	f.add(cmd, needService)
	cmd.Flags().StringVar(&req.Data, "data", "", "use this database of another project (default: a new one)")
	cmd.Flags().StringVar(&req.From, "from", "", "move this Postgres service of the project in, with its data")
	cmd.Flags().BoolVar(&write, "write", false, "with --data: change its rows too (default: read only)")
	cmd.Flags().StringVar(&req.Variable, "variable", "", "the variable to set (default DATABASE_URL)")
	cmd.Flags().IntVar(&req.Limit, "limit", 0, "connections it may have open at once (default 10)")
	return cmd
}

func newDBDisconnectCmd(g *globals) *cobra.Command {
	var f targetFlags
	var data, into string
	cmd := &cobra.Command{
		Use:   "disconnect <database>",
		Short: "Remove a project's access to a shared database",
		Long: `The project's password stops working at once and the variables that used it
are unset, which deploys their services. Its data stays in the database.

--into moves the data to the project's own Postgres first, in place of what
that holds (a snapshot keeps it), and has the services use that one:

  dock db disconnect main -p shop --into db`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, t, err := g.open(f, needProject)
			if err != nil {
				return err
			}
			path := connectionPath(args[0], t, "", url.Values{"data": {data}, "into": {into}})
			out, err := send[apitypes.DatabaseDisconnected](cmd.Context(), s, http.MethodDelete, path, nil)
			if err != nil {
				return err
			}
			return g.io.Print(out, func() error {
				if into != "" {
					g.io.Successf("Moved %s's data from %s to %s", t.Project, args[0], into)
					g.io.Detail(cmp.Or(strings.Join(out.Moved, ", "), "No service") + " uses it now. What " + args[0] + " held of it stays there until you delete it (`dock db delete-data`).")
				} else {
					g.io.Successf("Disconnected %s from %s; its data stays there", t.Project, args[0])
				}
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
	cmd.Flags().StringVar(&into, "into", "", "move its data to this Postgres service of the project first")
	return cmd
}

func connectionPath(database string, t target, sub string, query url.Values) string {
	path := sharedDatabasePath(database) + "/connections/" + url.PathEscape(t.Project) + "/" + url.PathEscape(cmp.Or(t.Environment, "production")) + sub
	maps.DeleteFunc(query, func(_ string, v []string) bool { return v[0] == "" })
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	return path
}

func newDBPasswordCmd(g *globals) *cobra.Command {
	var f targetFlags
	var data string
	var endOld bool
	cmd := &cobra.Command{
		Use:   "password <database>",
		Short: "Give a project a new password for a shared database",
		Long: `Makes a new password beside the old one and deploys the services that use
it. The old one ends by itself once nothing runs with it: neither a service
nor a command or job. Run it again to deploy the services that are left; no
other password is made until the old one ended.

With --end-old it only ends the old one, now: what still runs with it loses
the database until it deploys.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, t, err := g.open(f, needProject)
			if err != nil {
				return err
			}
			path := connectionPath(args[0], t, "/password", url.Values{"data": {data}})
			if endOld {
				if _, err := send[struct{}](cmd.Context(), s, http.MethodDelete, path, nil); err != nil {
					return err
				}
				g.io.Successf("%s's old password for %s no longer works", t.Project, args[0])
				return nil
			}
			out, err := send[apitypes.NewDatabasePassword](cmd.Context(), s, http.MethodPost, path, nil)
			if err != nil {
				return err
			}
			return g.io.Print(out, func() error {
				if out.Made {
					g.io.Successf("%s has a new password for %s", t.Project, args[0])
				} else {
					g.io.Successf("%s still has the password from before its latest new one, so no other was made", t.Project)
				}
				if len(out.Deploying) > 0 {
					g.io.Detail("Deploying with the new one: " + strings.Join(out.Deploying, ", "))
				}
				if len(out.Left) > 0 {
					g.io.Warnf("%s still has the old one, which works until it is started or deployed", strings.Join(out.Left, ", "))
				}
				return nil
			})
		},
	}
	f.add(cmd, needEnvironment)
	cmd.Flags().StringVar(&data, "data", "", "which database's connection, when the project has several")
	cmd.Flags().BoolVar(&endOld, "end-old", false, "only end the old password, now")
	return cmd
}

func newDBDeleteDataCmd(g *globals) *cobra.Command {
	var environment string
	var yes bool
	cmd := &cobra.Command{
		Use:   "delete-data <database> <data>",
		Short: "Delete data in a shared database that no project uses",
		Long: `Deletes a database inside a shared one, with all in it. Only one no
project is connected to: ` + "`dock db connections <database>`" + ` names them.`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !yes {
				if err := g.io.Confirm(fmt.Sprintf("Delete %s and all in it from %s? Only a backup brings it back.", args[1], args[0]), "yes"); err != nil {
					return err
				}
			}
			s, err := g.connect()
			if err != nil {
				return err
			}
			path := sharedDatabasePath(args[0]) + "/data/" + url.PathEscape(args[1])
			if environment != "" {
				path += "?environment=" + url.QueryEscape(environment)
			}
			if _, err := send[struct{}](cmd.Context(), s, http.MethodDelete, path, nil); err != nil {
				return err
			}
			g.io.Successf("Deleted %s from %s", args[1], args[0])
			return nil
		},
	}
	cmd.Flags().StringVarP(&environment, "environment", "e", "", "the shared database's environment (default production)")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "don't ask")
	return cmd
}
