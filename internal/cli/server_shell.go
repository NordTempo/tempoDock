package cli

import (
	"encoding/json"
	"net/url"

	"github.com/spf13/cobra"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/cli/apiclient"
	"github.com/NordTempo/tempoDock/internal/cli/output"
)

// newServerShellCmd is `dock server shell <server>`: a root shell on the
// server itself, over the context's platform login.
func newServerShellCmd(g *globals) *cobra.Command {
	return &cobra.Command{
		Use:   "shell <server>",
		Short: "Open a root shell on a server (operators)",
		Long: `Open a root login shell on the server itself (bash where it has one, sh
otherwise), in /root, with a terminal: its files, units, firewall and
Docker as they are, outside the dock service's sandbox. No SSH key or open
port is needed; it goes over the same link as everything else.

Every server starts with it off: an operator turns it on per server with
` + "`dock server update <server> --shell`" + `, and --no-shell ends the shells open
there. It takes a person: an operator's platform login (` + "`dock login --platform`" + `),
never a token or an agent, and a terminal (there is no command form; script
servers with deploys, jobs and ` + "`dock run`" + `). Every session is in the audit log
(server.shell); nothing of what it shows is kept. Ending the session ends
what it started, except what it handed to systemd. The exit code is the
shell's.`,
		Example: `  dock server shell homelab`,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			fd, tty := g.terminal(true)
			if !tty {
				return &output.Error{Exit: output.ExitUsage, Message: "a root shell needs a terminal",
					Hint: "Run it from a terminal; to run something on servers without one, use a deploy, a job or `dock run`."}
			}
			s, err := g.connect()
			if err != nil {
				return err
			}
			if s.server.PlatformToken == "" {
				return &output.Error{Exit: output.ExitAuth, Message: "a root shell takes a platform login, and this context has none",
					Hint: "Run `dock login --platform`; it keeps this login and adds a platform one beside it."}
			}
			if s.api, err = apiclient.New(s.server.Server, s.server.PlatformToken); err != nil {
				return err
			}
			q := url.Values{"tty": {"true"}, "stdin": {"true"}}
			raw, err := g.streamFrames(cmd.Context(), s, apiPrefix+"/servers/"+url.PathEscape(args[0])+"/shell", apitypes.HostShellProtocol, q, fd, true, true,
				"Open the shell again; `dock server list` shows whether the server is online.")
			if err != nil {
				return err
			}
			var end apitypes.HostShellEnd
			if err := json.Unmarshal(raw, &end); err != nil {
				return &output.Error{Exit: output.ExitIncompatible, Message: "the server sent a session end this CLI can't read", Hint: "Run `dock self-update` to install the CLI that matches the server.", Err: err}
			}
			if err := g.io.Print(end, func() error { return nil }); err != nil {
				return err
			}
			return hostShellExit(end)
		},
	}
}

func hostShellExit(end apitypes.HostShellEnd) error {
	if end.ExitCode != nil {
		if *end.ExitCode == 0 {
			return nil
		}
		return exitStatus(*end.ExitCode)
	}
	e := &output.Error{Exit: output.ExitError, Code: string(end.Code), Message: "the shell ended: " + end.Error}
	switch end.Code {
	case apitypes.CodeConflict:
		e.Exit, e.Hint = output.ExitConflict, "`dock server update "+end.Server+" --shell` turns shells on there."
	case apitypes.CodeServerOffline:
		e.Exit, e.Hint = output.ExitUnreachable, "`dock server list` shows whether the server is online."
	case apitypes.CodeForbidden:
		e.Exit = output.ExitAuth
	default:
	}
	return e
}
