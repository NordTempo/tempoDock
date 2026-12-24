package cli

import (
	"cmp"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/cli/output"
)

func newProjectCmd(g *globals) *cobra.Command {
	cmd := group(&cobra.Command{Use: "project", Short: "List, create, rename, export, archive and delete projects"})
	var all bool
	list := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List projects",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, err := g.connect()
			if err != nil {
				return err
			}
			path := apiPrefix + "/projects"
			if all {
				path += "?archived=true"
			}
			projects, err := get[[]apitypes.Project](cmd.Context(), s, path)
			if err != nil {
				return err
			}
			return g.io.Print(projects, func() error {
				t := g.io.Table("name", "created")
				for _, p := range projects {
					created := ago(p.CreatedAt)
					if p.ArchivedAt != nil {
						created += ", archived " + ago(*p.ArchivedAt)
					}
					t.Row(p.Name, created)
				}
				return t.Flush()
			})
		},
	}
	list.Flags().BoolVar(&all, "all", false, "include archived projects")
	cmd.AddCommand(
		list,
		newProjectArchiveCmd(g),
		newProjectDeleteCmd(g),
		newProjectRenameCmd(g),
		newProjectUnpinCmd(g),
		newProjectExportCmd(g),
		newProjectCreateCmd(g),
	)
	return cmd
}

func newProjectCreateCmd(g *globals) *cobra.Command {
	var envs []string
	cmd := &cobra.Command{
		Use:   "create <name> [--environment <name>...]",
		Short: "Create a project (with a production environment, or the ones named)",
		Long: `Create a project. It starts with an environment production, or with the
ones --environment names, each one the organization has
(` + "`dock org environment list`" + `).`,
		Example: `  dock project create shop
  dock project create shop --environment production --environment staging`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := g.connect()
			if err != nil {
				return err
			}
			p, err := send[apitypes.Project](cmd.Context(), s, http.MethodPost, apiPrefix+"/projects", apitypes.CreateProjectRequest{Name: args[0], Environments: envs})
			if err != nil {
				return err
			}
			return g.io.Print(p, func() error {
				with := envs
				if len(with) == 0 {
					with = []string{"production"}
				}
				g.io.Successf("Created project %s with %s", p.Name, strings.Join(with, ", "))
				g.io.Progressf("Link a directory to it with `dock link -p %s`.", p.Name)
				return nil
			})
		},
	}
	cmd.Flags().StringSliceVarP(&envs, "environment", "e", nil, "an environment it starts with, repeatable (default production)")
	_ = cmd.RegisterFlagCompletionFunc("environment", completion(needServer, 0, listOrgEnvironments))
	return cmd
}

func newProjectArchiveCmd(g *globals) *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:               "archive <name>",
		Short:             "Archive a project and all its services, keeping volumes and history",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: completeProjectArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := g.connect()
			if err != nil {
				return err
			}
			t := target{Project: args[0]}
			if !yes {
				if err := g.io.Confirm(fmt.Sprintf("Archive project %s? Every service in it stops and its domains stop routing.", t.Project), "yes"); err != nil {
					return err
				}
			}
			p, err := send[apitypes.Project](cmd.Context(), s, http.MethodPost, t.projectPath()+"/archive", nil)
			if err != nil {
				return err
			}
			return g.io.Print(p, func() error {
				g.io.Successf("Archived project %s. Its containers are stopping; volumes and release history are kept.", p.Name)
				g.io.Progressf("It is hidden from `dock project list`; see it with --all.")
				for _, n := range p.ArchiveNotes {
					g.io.Warnf("%s", n)
				}
				return nil
			})
		},
	}
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "don't ask for confirmation")
	return cmd
}

// newProjectDeleteCmd deletes an archived project for good (ADR 0078).
// The name is required, never taken from the directory's link, and typed
// again to confirm (--confirm without a terminal).
func newProjectDeleteCmd(g *globals) *cobra.Command {
	var confirm string
	cmd := &cobra.Command{
		Use:   "delete <name> [--confirm <name>]",
		Short: "Delete an archived project for good: volumes, containers and history",
		Long: `Delete an archived project and everything in it, which frees its name and
its domains: on its servers its containers, networks, volumes and volume
snapshots; its sites' analytics events; its releases, variables, domains,
backup records and the tokens limited to it. Its activity stays in the
audit log. Its backups stay in their restic repositories, and the answer
says where. Only an archived project can be deleted (dock project archive),
by an org admin, with every server it has something on online. This can't
be undone.

Type the project's name when asked, or pass it with --confirm.`,
		Example:           "  dock project delete shop-old --confirm shop-old",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: completeProjectArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := g.connect()
			if err != nil {
				return err
			}
			t := target{Project: args[0]}
			current, err := get[apitypes.Project](cmd.Context(), s, t.projectPath())
			if err != nil {
				return err
			}
			if current.ArchivedAt == nil {
				return &output.Error{Exit: output.ExitUsage, Message: fmt.Sprintf("project %s isn't archived; only an archived project can be deleted", t.Project),
					Hint: fmt.Sprintf("Archive it first: dock project archive %s", t.Project)}
			}
			if confirm == "" {
				if confirm, err = g.io.Prompt(fmt.Sprintf("This deletes project %s, its volumes and its history for good. Type its name to confirm", t.Project), "confirm"); err != nil {
					return err
				}
			}
			d, err := send[apitypes.ProjectDeleted](cmd.Context(), s, http.MethodDelete, t.projectPath(), apitypes.DeleteProjectRequest{Confirm: confirm, ID: current.ID})
			if err != nil {
				return err
			}
			return g.io.Print(d, func() error {
				g.io.Successf("Deleted project %s: %s, %s, %s. Its name is free.", d.Project,
					plural(d.Environments, "environment"), plural(d.Services, "service"), plural(d.Volumes, "volume"))
				for _, n := range d.Notes {
					g.io.Warnf("%s", n)
				}
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&confirm, "confirm", "", "the project's name, to confirm without a prompt")
	return cmd
}

// newEnvironmentDeleteCmd deletes an environment for good (ADR 0103).
// The name is required, never taken from the directory's link, and typed
// again to confirm (--confirm without a terminal).
func newEnvironmentDeleteCmd(g *globals) *cobra.Command {
	var confirm string
	var flags targetFlags
	cmd := &cobra.Command{
		Use:   "delete <name> [--confirm <name>]",
		Short: "Delete an environment for good: its services, volumes and history",
		Long: `Delete an environment and everything in it, which frees its name and its
domains: its services are archived, then on its server its containers,
network, volumes and volume snapshots go; its sites' analytics events; its
releases, variables, domains, backup records and the tokens limited to it.
Closed previews cloned from it go too. Its activity stays in the audit log.
Its backups stay in their restic repositories, and the answer says where.
Not the project's only environment, not a preview (close it with
dock environment previews close), and not one with open previews. Takes an
org admin, with every server it has something on online. This can't be
undone.

Type the environment's name when asked, or pass it with --confirm.`,
		Example:           "  dock environment delete staging -p shop --confirm staging",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: completeEnvironmentArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			s, t, err := g.open(flags, needProject)
			if err != nil {
				return err
			}
			t.Environment = args[0]
			current, err := get[apitypes.Environment](cmd.Context(), s, t.envPath())
			if err != nil {
				return err
			}
			if confirm == "" {
				if confirm, err = g.io.Prompt(fmt.Sprintf("This deletes environment %s/%s, its volumes and its history for good. Type its name to confirm", t.Project, t.Environment), "confirm"); err != nil {
					return err
				}
			}
			d, err := send[apitypes.EnvironmentDeleted](cmd.Context(), s, http.MethodDelete, t.envPath(), apitypes.DeleteEnvironmentRequest{Confirm: confirm, ID: current.ID})
			if err != nil {
				return err
			}
			return g.io.Print(d, func() error {
				msg := fmt.Sprintf("Deleted environment %s/%s: %s, %s", d.Project, d.Environment, plural(d.Services, "service"), plural(d.Volumes, "volume"))
				if d.Previews > 0 {
					msg += ", with " + plural(d.Previews, "closed preview")
				}
				g.io.Successf("%s. Its name is free.", msg)
				for _, n := range d.Notes {
					g.io.Warnf("%s", n)
				}
				return nil
			})
		},
	}
	flags.add(cmd, needProject)
	cmd.Flags().StringVar(&confirm, "confirm", "", "the environment's name, to confirm without a prompt")
	return cmd
}

func newEnvironmentCmd(g *globals) *cobra.Command {
	cmd := group(&cobra.Command{
		Use:   "environment",
		Short: "List, create, clone, lock, unlock and delete environments, and preview pull requests",
		Long:  "Environments of a project. (`dock env` manages variables.)",
	})
	var listFlags, createFlags targetFlags
	list := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List a project's environments and the servers they run on",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, t, err := g.open(listFlags, needProject)
			if err != nil {
				return err
			}
			envs, err := get[[]apitypes.Environment](cmd.Context(), s, t.projectPath()+"/environments")
			if err != nil {
				return err
			}
			return g.io.Print(envs, func() error {

				previews := slices.ContainsFunc(envs, func(e apitypes.Environment) bool { return e.Preview != nil })
				sleeps := slices.ContainsFunc(envs, func(e apitypes.Environment) bool { return e.Sleep != nil })
				servers := slices.ContainsFunc(envs, func(e apitypes.Environment) bool { return e.Server != "" })
				headers := []string{"name", "kind"}
				if servers {
					headers = append(headers, "server")
				}
				headers = append(headers, "lock")
				if sleeps {
					headers = append(headers, "sleep")
				}
				headers = append(headers, "created")
				if previews {
					headers = append(headers, "pull request")
				}
				tb := g.io.Table(headers...)
				for _, e := range envs {
					row := []string{e.Name, kindWords(e.Kind)}
					if servers {
						row = append(row, e.Server)
					}
					row = append(row, cmp.Or(lockWords(e.Lock), "-"))
					if sleeps {
						row = append(row, cmp.Or(sleepWords(e.Sleep), "-"))
					}
					row = append(row, ago(e.CreatedAt))
					if previews {
						row = append(row, pullRequestText(e.Preview))
					}
					tb.Row(row...)
				}
				return tb.Flush()
			})
		},
	}
	listFlags.add(list, needProject)
	var kind, server string
	create := &cobra.Command{
		Use:   "create <name> [--kind production|non-production] [--server <server>]",
		Short: "Create an environment; it is placed on a server automatically",
		Long: `Create an environment, one of those the organization has
(` + "`dock org environment list`" + `). It runs on one of the servers
the organization chose for it, or on any that takes its kind; a platform
operator may pick one with --server.

Its kind (production or non-production) never changes. Without --kind it
is production when named production, or when the organization already runs
production under that name.`,
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: completion(needServer, 1, listOrgEnvironments),
		RunE: func(cmd *cobra.Command, args []string) error {
			k, err := parseKind(kind)
			if err != nil {
				return err
			}
			s, t, err := g.open(createFlags, needProject)
			if err != nil {
				return err
			}
			e, err := send[apitypes.Environment](cmd.Context(), s, http.MethodPost, t.projectPath()+"/environments", apitypes.CreateEnvironmentRequest{Name: args[0], Kind: k, Server: server})
			if err != nil {
				return err
			}
			return g.io.Print(e, func() error {
				g.io.Successf("Created %s environment %s/%s%s", kindWords(e.Kind), e.Project, e.Name, onServer(e.Server))
				return nil
			})
		},
	}
	createFlags.add(create, needProject)
	create.Flags().StringVar(&kind, "kind", "", "production or non-production (default: from the name)")
	create.Flags().StringVar(&server, "server", "", "put it on this server instead of placing it automatically (platform operators)")
	cmd.AddCommand(list, create, newEnvironmentCloneCmd(g), newEnvironmentRenameCmd(g), newEnvironmentDeleteCmd(g), newEnvironmentLockCmd(g), newEnvironmentUnlockCmd(g), newPreviewsCmd(g), newEnvironmentMoveCmd(g),
		newEnvironmentSleepCmd(g), newEnvironmentWakeCmd(g), newEnvironmentSleepAfterCmd(g))
	return cmd
}

func newEnvironmentRenameCmd(g *globals) *cobra.Command {
	var flags targetFlags
	cmd := &cobra.Command{
		Use:   "rename <current> <new>",
		Short: "Rename an environment, keeping its services, data and domains unchanged",
		Long: `Rename an environment. Its ID, kind, services, volumes, domains and history
stay, and nothing is redeployed. The new name is one the organization has
(` + "`dock org environment list`" + `). DOCK_ENVIRONMENT has the new name from a
service's next release on. Not a preview, and not while a service of it is
deploying or it is moving to another server.`,
		Example:           "  dock environment rename prod production -p shop",
		Args:              cobra.ExactArgs(2),
		ValidArgsFunction: completeEnvironmentArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			s, t, err := g.open(flags, needProject)
			if err != nil {
				return err
			}
			t.Environment = args[0]
			current, err := get[apitypes.Environment](cmd.Context(), s, t.envPath())
			if err != nil {
				return err
			}
			e, err := send[apitypes.Environment](cmd.Context(), s, http.MethodPatch, t.envPath(), apitypes.RenameEnvironmentRequest{Name: args[1], ID: current.ID})
			if err != nil {
				return err
			}
			return g.io.Print(e, func() error {
				g.io.Successf("Renamed environment %s/%s to %s", e.Project, args[0], e.Name)
				g.io.Progressf("Update explicit --environment flags and project files, and link directories linked to %s again with `dock link`. Services, data and domains are unchanged.", args[0])
				return nil
			})
		},
	}
	flags.add(cmd, needProject)
	return cmd
}

func newProjectRenameCmd(g *globals) *cobra.Command {
	return &cobra.Command{
		Use: "rename <current> <new>", Short: "Rename a project and its address, keeping services and domains unchanged",
		Long: `Rename a project and its address. Its ID, services, domains and history stay.
Archived projects can be renamed too, which frees their name for a new project.`,
		Args:              cobra.ExactArgs(2),
		ValidArgsFunction: completeProjectArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := g.connect()
			if err != nil {
				return err
			}
			t := target{Project: args[0]}
			current, err := get[apitypes.Project](cmd.Context(), s, t.projectPath())
			if err != nil {
				return err
			}
			p, err := send[apitypes.Project](cmd.Context(), s, http.MethodPatch, t.projectPath(), apitypes.RenameProjectRequest{Name: args[1], ID: current.ID})
			if err != nil {
				return err
			}
			return g.io.Print(p, func() error {
				g.io.Successf("Renamed project %s to %s", args[0], p.Name)
				g.io.Progressf("Update old project links and explicit --project flags. Linked directories follow the same project; services and domains are unchanged.")
				return nil
			})
		},
	}
}
