// Package cli implements every `dock` command, including `serve`.
package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/NordTempo/tempoDock/internal/cli/apiclient"
	"github.com/NordTempo/tempoDock/internal/cli/output"
	"github.com/NordTempo/tempoDock/internal/clientconfig"
	"github.com/NordTempo/tempoDock/internal/version"
)

// Execute runs the CLI and returns the process exit code (see
// output.ExitCode).
func Execute() int {
	if code, ok := helperMain(os.Args); ok {
		return code
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return run(ctx, os.Args[1:], output.Std())
}

// globals is state shared by all commands.
type globals struct {
	ctx  context.Context
	io   *output.IO
	json bool
	// jsonFile is --json-file: where the --json value goes as well.
	jsonFile string
	// org is --org: the organization to act in, over DOCK_ORG, the link's
	// and the context's.
	org string
	// reason is --reason: why this command's changes are made, shown with
	// an access request they file (ADR 0044).
	reason string
	// started is set once flags and arguments were accepted, so errors
	// before that point are usage errors.
	started bool
	// warnedPlain is set once connect warned that the server is plain
	// http, so a command that connects twice warns once.
	warnedPlain bool
}

// run executes one command line against io and returns the exit code.
func run(ctx context.Context, args []string, io *output.IO) int {
	g := &globals{io: io, ctx: ctx}
	root := newRoot(g)
	root.SetArgs(args)
	root.SetIn(io.In)
	root.SetOut(io.Out)
	root.SetErr(io.Err)
	if isCompletion(args) {
		registerCompletions(root)
	}
	cmd, err := root.ExecuteContextC(ctx)
	if err == nil {
		return 0
	}
	if code, ok := errors.AsType[exitStatus](err); ok {
		return int(code) // `dock run`: the command's own status, nothing to print
	}
	io.JSON = g.json
	if p, ok := errors.AsType[*apiclient.Problem](err); ok {
		flagLocations(cmd, p)
	}
	if _, ok := errors.AsType[*output.Error](err); !ok && !g.started {
		err = &output.Error{Exit: output.ExitUsage, Err: err, Hint: fmt.Sprintf("Run `%s --help` for usage.", cmd.CommandPath())}
	}
	io.PrintError(err)
	return int(output.ExitCodeOf(err))
}

// flagLocations names the command's flags in p's validation errors where
// a request field is one ("body.pre_deploy_timeout_seconds" is
// --pre-deploy-timeout, in seconds): the API's field names mean nothing
// to someone who typed flags.
func flagLocations(cmd *cobra.Command, p *apiclient.Problem) {
	for i, d := range p.Errors {
		_, field, ok := strings.Cut(d.Location, ".")
		if !ok || strings.Contains(field, ".") {
			continue
		}
		name := strings.ReplaceAll(field, "_", "-")
		for _, suffix := range []string{"", "-seconds", "-mb"} {
			base, cut := strings.CutSuffix(name, suffix)
			if !cut || cmd.Flags().Lookup(base) == nil {
				continue
			}
			p.Errors[i].Location = "--" + base
			if unit := strings.TrimPrefix(suffix, "-"); unit != "" {
				p.Errors[i].Location += " (in " + map[string]string{"seconds": "seconds", "mb": "MB"}[unit] + ")"
			}
			break
		}
	}
}

// newRoot is the `dock` command with every subcommand, sharing g.
func newRoot(g *globals) *cobra.Command {
	root := &cobra.Command{
		Use:           "dock",
		Short:         "Deploy Docker apps to your own servers",
		Version:       version.Version,
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRunE: func(*cobra.Command, []string) error {
			g.started = true
			g.io.JSON = g.json
			if g.jsonFile == "" {
				return nil
			}
			// Emptied now, so a bad path fails before anything is done and
			// no stale result is left behind.
			if err := os.WriteFile(g.jsonFile, nil, 0o600); err != nil {
				return &output.Error{Exit: output.ExitUsage, Err: err, Hint: "Pass --json-file a path in a directory that exists and you can write to."}
			}
			g.io.JSONFile = g.jsonFile
			return nil
		},
	}
	root.PersistentFlags().BoolVar(&g.json, "json", false, "print stable, machine-readable JSON (see docs/cli.md)")
	root.PersistentFlags().StringVar(&g.jsonFile, "json-file", "", "also write the --json result to this file, keeping human output and progress (for CI logs)")
	root.PersistentFlags().StringVar(&g.org, "org", "", "organization to act in (default: the linked one, then the context's, set with dock org use)")
	root.PersistentFlags().StringVar(&g.reason, "reason", "", "why you make this change; shown to the admin if a locked environment turns it into an access request")
	addGroup(root, "start", "Getting started:",
		newLoginCmd(g), newLinkCmd(g), newUnlinkCmd(g), newWhoamiCmd(g), newMeCmd(g), newContextCmd(g), newOrgCmd(g), newLogoutCmd(g), newVersionCmd(g), newSelfUpdateCmd(g),
		newMCPCmd(g))
	addGroup(root, "ship", "Deploy and operate:",
		newDeployCmd(g), newPromoteCmd(g), newStatusCmd(g), newLogsCmd(g), newErrorsCmd(g), newQueueCmd(g), newTrafficCmd(g), newTracesCmd(g), newMetricsCmd(g), newUptimeCmd(g), newStatusPageCmd(g), newIncidentCmd(g), newMaintenanceCmd(g), newReleaseListCmd(g, "releases"), newReleaseCmd(g), newDiagnoseCmd(g), newVulnsCmd(g), newImagesCmd(g), newScanCmd(g), newImageUpdatesCmd(g), newSBOMCmd(g),
		newRollbackCmd(g), newRestartCmd(g), newDBCmd(g), newConnectCmd(g), newRunCmd(g), newRunsCmd(g), newExecCmd(g), newJobCmd(g), newGitCmd(g), newBackupCmd(g), newRequestCmd(g))
	addGroup(root, "config", "Configure (changes are staged until applied):",
		newEnvCmd(g), newChangesCmd(g), newApplyCmd(g), newTemplateCmd(g), newImportCmd(g), newComposeCmd(g), newProjectExportCmd(g), newDiscardCmd(g), newDomainCmd(g), newCertificateCmd(g), newAccessCmd(g), newVolumeCmd(g),
		newServiceCmd(g), newEnvironmentCmd(g), newProjectCmd(g))
	addGroup(root, "admin", "Administer:",
		newTokenCmd(g), newUserCmd(g), newGroupCmd(g), newGrantCmd(g), newCanCmd(g), newRoleCmd(g), newAgentCmd(g), newPlatformCmd(g), newAuditCmd(g), newServerCmd(g), newBuilderCmd(g), newRegistryCmd(g), newStorageCmd(g), newAlertsCmd(g), newUpdateCmd(g), newAddressCmd(g), newEmailCmd(g), newSecurityCmd(g), newSSOCmd(g), newGitHubCmd(g), newCloudflareCmd(g), newAnalyticsCmd(g), newScanningCmd(g), newTracingCmd(g), newFeaturesCmd(g))
	if cmds := serverCommands(); len(cmds) > 0 {
		addGroup(root, "server", "Run a server:", cmds...)
	}
	return root
}

// addGroup adds cmds to root under a help heading.
func addGroup(root *cobra.Command, id, title string, cmds ...*cobra.Command) {
	root.AddGroup(&cobra.Group{ID: id, Title: title})
	for _, c := range cmds {
		c.GroupID = id
		root.AddCommand(c)
	}
}

// group makes cmd a parent of subcommands that shows help when run alone
// and fails with a usage error on an unknown subcommand.
func group(cmd *cobra.Command) *cobra.Command {
	cmd.Args = cobra.ArbitraryArgs
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		if len(args) > 0 {
			return &output.Error{
				Exit:    output.ExitUsage,
				Message: fmt.Sprintf("unknown command %q for %q", args[0], cmd.CommandPath()),
				Hint:    fmt.Sprintf("Run `%s --help` for usage.", cmd.CommandPath()),
			}
		}
		return cmd.Help()
	}
	return cmd
}

// userConfig is the loaded CLI config and where to save it.
type userConfig struct {
	*clientconfig.Config
	path string
}

func loadConfig() (userConfig, error) {
	path, err := clientconfig.DefaultPath()
	if err != nil {
		return userConfig{}, err
	}
	cfg, err := clientconfig.Load(path)
	if err != nil {
		return userConfig{}, &output.Error{Exit: output.ExitError, Err: err, Hint: "Fix or delete " + path + "."}
	}
	return userConfig{cfg, path}, nil
}

func (c userConfig) save() error { return c.Save(c.path) }

// resolve picks the context for the current directory (see
// clientconfig.Config.Resolve) and turns failures into exit-coded errors.
func (c userConfig) resolve() (clientconfig.Resolved, error) {
	_, link := c.currentLink()
	return c.resolveFor(link)
}

// currentLink returns the link that applies to the working directory and
// the directory it is stored under, or nil.
func (c userConfig) currentLink() (string, *clientconfig.Link) {
	wd, err := os.Getwd()
	if err != nil {
		return "", nil
	}
	dir, l, ok := c.FindLink(wd)
	if !ok {
		return "", nil
	}
	return dir, &l
}

// resolveFor is resolve with a given link (which may be nil).
func (c userConfig) resolveFor(link *clientconfig.Link) (clientconfig.Resolved, error) {
	r, err := c.Resolve(link)
	switch {
	case errors.Is(err, clientconfig.ErrNoContext):
		return r, &output.Error{
			Exit:    output.ExitAuth,
			Message: "no server configured",
			Hint: fmt.Sprintf("Log in with `dock login <server-url>`, or set %s and %s.",
				clientconfig.EnvURL, clientconfig.EnvToken),
		}
	case errors.Is(err, clientconfig.ErrContextNotFound):
		return r, &output.Error{Exit: output.ExitNotFound, Err: err, Hint: "Run `dock context list` to see contexts."}
	case errors.Is(err, clientconfig.ErrTokenWithoutURL):
		return r, &output.Error{
			Exit:    output.ExitUsage,
			Err:     err,
			Message: fmt.Sprintf("%s is set but %s is not; the token is only sent to the server %s names", clientconfig.EnvToken, clientconfig.EnvURL, clientconfig.EnvURL),
			Hint:    fmt.Sprintf("Set %s to the token's server, or unset %s to use the context's own token.", clientconfig.EnvURL, clientconfig.EnvToken),
		}
	}
	return r, err
}
