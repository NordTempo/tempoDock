package cli

import (
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/spf13/cobra"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// newGitCmd is `dock git`: push-to-deploy from a repository host (ADR 0018).
func newGitCmd(g *globals) *cobra.Command {
	cmd := group(&cobra.Command{Use: "git", Short: "Deploy a service on every push to a branch of its repository"})
	cmd.AddCommand(newGitConnectCmd(g), newGitStatusCmd(g), newGitDeployCmd(g), newGitDisconnectCmd(g))
	return cmd
}

func newGitConnectCmd(g *globals) *cobra.Command {
	var f targetFlags
	var req apitypes.GitConnectRequest
	var tokenStdin, removeToken, status bool
	var mode, provider string
	cmd := &cobra.Command{
		Use:   "connect <owner/repo | repository address>",
		Short: "Connect a repository on GitHub, GitLab, Gitea or Forgejo: pushes to the branch deploy the service",
		Long: `Connect the service to a repository and branch. Every push to the
branch then deploys the service from source, exactly like ` + "`dock deploy`" + ` of the
repository (or of --dir in it): same build, same dock.toml. Pushes to other
branches, tags, and (with --dir) pushes that change nothing in the directory
are ignored. A push that arrives while a deploy runs waits; a newer push
replaces it.

When Dock's GitHub App is installed for the org (` + "`dock github`" + `), the
connection goes through it: nothing to set up on GitHub, private
repositories work, and commit statuses are on. Otherwise (or with
--mode webhook) it prints a webhook to add on GitHub, with its secret: shown
only now. Run it again to change the branch, directory, token or statuses;
the webhook stays the same unless --rotate-secret.

With a webhook, private repositories need a fine-grained token with
Contents read access (and Commit statuses read and write for --status),
from stdin. It is stored encrypted and never shown again.

For GitLab (gitlab.com or your own) and Gitea or Forgejo (codeberg.org,
gitea.com or your own), pass the repository's address. Dock knows those
hosts; for another, --provider says what it runs. It prints a webhook to
add there. A private repository needs an access token from stdin: on
GitLab a project access token with read_api (api for --status), on Gitea
and Forgejo one with repository read (write for --status).`,
		Example: `  dock git connect acme/shop --branch main
  dock git connect acme/monorepo --branch main --dir apps/web
  dock git connect acme/shop --mode webhook
  printf %s "$GITHUB_TOKEN" | dock git connect acme/shop --mode webhook --token-stdin --status
  dock git connect https://gitlab.com/acme/platform/shop --branch main
  printf %s "$TOKEN" | dock git connect https://git.example.com/acme/shop --provider gitea --token-stdin --status`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			req.Repo, req.Mode, req.Provider = args[0], apitypes.GitMode(mode), apitypes.GitProvider(provider)
			switch {
			case tokenStdin && removeToken:
				return usageError("pass --token-stdin or --remove-token, not both", "")
			case tokenStdin:
				token, err := g.stdinToken()
				if err != nil {
					return err
				}
				req.Token = &token
			case removeToken:
				req.Token = new(string)
			}
			if cmd.Flags().Changed("status") {
				req.Status = &status
			}
			s, t, err := g.open(f, needService)
			if err != nil {
				return err
			}
			res, err := send[apitypes.GitConnectResult](cmd.Context(), s, http.MethodPut, t.servicePath()+"/git", req)
			if err != nil {
				return err
			}
			return g.io.Print(res, func() error {
				conn := res.Connection
				verb := "Updated the source of"
				if res.Created {
					verb = "Connected"
				}
				g.io.Successf("%s %s: pushes to %s deploy it", verb, t, gitTargetText(conn))
				if res.HooksHint != "" {
					g.io.Warnf("%s", res.HooksHint)
				}
				if conn.Mode == apitypes.GitModeApp {
					return g.io.Fields("through", "the GitHub App", "statuses", onOff(conn.Status))
				}
				if res.Secret == "" {
					return g.io.Fields("webhook", dash(conn.WebhookURL), "token", setText(conn.TokenSet), "statuses", onOff(conn.Status))
				}
				payload := conn.WebhookURL
				if payload == "" {
					payload = "(none yet: set [hooks] public_host on the server, then run `dock git status`)"
				}
				var err error
				switch conn.Provider {
				case apitypes.GitLab:
					_, _ = fmt.Fprintf(g.io.Out, "\nOn GitLab, open %s → Settings → Webhooks → Add new webhook and set:\n\n", conn.Repo)
					err = g.io.Fields("  URL", payload, "  Secret token", res.Secret, "  Trigger", "Push events", "  SSL verification", "Enable")
				case apitypes.Gitea:
					_, _ = fmt.Fprintf(g.io.Out, "\nOn %s, open %s → Settings → Webhooks → Add webhook → Gitea (Forgejo on Forgejo) and set:\n\n", conn.Host, conn.Repo)
					err = g.io.Fields("  Target URL", payload, "  HTTP method", "POST", "  Content type", "application/json", "  Secret", res.Secret, "  Trigger on", "Push events")
				default:
					_, _ = fmt.Fprintf(g.io.Out, "\nOn GitHub, open %s → Settings → Webhooks → Add webhook and set:\n\n", conn.Repo)
					err = g.io.Fields("  Payload URL", payload, "  Content type", "application/json", "  Secret", res.Secret, "  SSL verification", "Enable", "  Events", "Just the push event")
				}
				if err != nil {
					return err
				}
				_, _ = fmt.Fprintln(g.io.Out, "\nThe secret is not shown again; `dock git connect --rotate-secret` makes a new one.")
				if !conn.TokenSet {
					_, _ = fmt.Fprintln(g.io.Out, "No token: works for public repositories. For a private one, pipe a token that can read it to --token-stdin.")
				}
				return nil
			})
		},
	}
	f.add(cmd, needService)
	fl := cmd.Flags()
	fl.StringVar(&mode, "mode", "", "app (Dock's GitHub App) or webhook (its own webhook and token); default: the App when installed for the org, else webhook, or the connection's current one")
	fl.StringVar(&provider, "provider", "", "what the repository's host runs: github, gitlab, or gitea (Gitea and Forgejo); needed for a host Dock doesn't know")
	fl.StringVar(&req.Host, "host", "", "the host's address, for one served under a path, like https://example.com/git")
	fl.StringVar(&req.Branch, "branch", "main", "the branch whose pushes deploy")
	fl.StringVar(&req.Dir, "dir", "", "subdirectory to build, for monorepos (default: the repository root)")
	fl.BoolVar(&tokenStdin, "token-stdin", false, "read an access token from stdin (private repositories, statuses)")
	fl.BoolVar(&removeToken, "remove-token", false, "remove the stored token")
	fl.BoolVar(&status, "status", false, "post commit statuses (pending, success, failure) to the repository; needs a token")
	fl.BoolVar(&req.RotateSecret, "rotate-secret", false, "replace the webhook URL and secret")
	return cmd
}

func (g *globals) stdinToken() (string, error) {
	b, err := io.ReadAll(io.LimitReader(g.io.In, maxTokenInput+1))
	if err != nil {
		return "", err
	}
	token := strings.TrimSpace(string(b))
	if token == "" || len(b) > maxTokenInput || strings.ContainsAny(token, " \t\r\n") {
		return "", usageError("--token-stdin expects exactly one token on stdin", "Pipe just the token: `printf %s \"$GITHUB_TOKEN\" | dock git connect owner/repo --token-stdin`.")
	}
	return token, nil
}

func newGitStatusCmd(g *globals) *cobra.Command {
	var f targetFlags
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show the service's repository, webhook and latest push",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, t, err := g.open(f, needService)
			if err != nil {
				return err
			}
			src, err := get[apitypes.GitSource](cmd.Context(), s, t.servicePath()+"/git")
			if err != nil {
				return err
			}
			return g.io.Print(src, func() error {
				conn := src.Connection
				if conn == nil {
					g.io.Successf("%s has no repository source. Connect one with `dock git connect owner/repo --branch main`.", t)
					return nil
				}
				if src.HooksHint != "" {
					g.io.Warnf("%s", src.HooksHint)
				}
				queued := ""
				if p := conn.Pending; p != nil {
					queued = commitText(*p) + ", waiting for the current deploy"
				}
				last := conn.LastEvent
				if last != "" {
					last += " (" + agoPtr(conn.LastEventAt) + ")"
				}
				through := []string{"webhook", dash(conn.WebhookURL), "token", setText(conn.TokenSet)}
				if conn.Mode == apitypes.GitModeApp {
					through = []string{"through", "the GitHub App"}
				}
				return g.io.Fields(append(append([]string{"source", gitTargetText(*conn)}, through...),
					"statuses", onOff(conn.Status),
					"queued", queued,
					"last push", dash(last),
					"connected", ago(conn.CreatedAt)+" by "+conn.CreatedBy,
				)...)
			})
		},
	}
	f.add(cmd, needService)
	return cmd
}

func newGitDeployCmd(g *globals) *cobra.Command {
	var f targetFlags
	var req apitypes.GitDeployRequest
	cmd := &cobra.Command{
		Use:   "deploy",
		Short: "Deploy the branch's latest commit (or --ref) from the repository now",
		Long: `Queue a commit of the connected repository as if it had been pushed: the
branch's head, or --ref (a commit SHA, branch or tag). It deploys even if
it is already live, so it also retries a failed push. Its release starts as
soon as no other deploy of the service runs; follow it with ` + "`dock status`" + `.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, t, err := g.open(f, needService)
			if err != nil {
				return err
			}
			res, err := send[apitypes.GitDeployResult](cmd.Context(), s, http.MethodPost, t.servicePath()+"/git/deploy", req)
			if err != nil {
				return err
			}
			return g.io.Print(res, func() error {
				g.io.Successf("Queued %s for %s; follow it with `dock status %s` or `dock releases %s`", commitText(res.Commit), t, t.flags(), t.flags())
				return nil
			})
		},
	}
	f.add(cmd, needService)
	cmd.Flags().StringVar(&req.Ref, "ref", "", "commit SHA, branch or tag (default: the connected branch)")
	return cmd
}

func newGitDisconnectCmd(g *globals) *cobra.Command {
	var f targetFlags
	var yes bool
	cmd := &cobra.Command{
		Use:   "disconnect",
		Short: "Stop deploying on pushes: remove the repository source and its token",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, t, err := g.open(f, needService)
			if err != nil {
				return err
			}
			if !yes {
				if err := g.io.Confirm(fmt.Sprintf("Disconnect %s from its repository? Its webhook stops working; releases are kept.", t), "yes"); err != nil {
					return err
				}
			}
			if err := del(cmd.Context(), s, t.servicePath()+"/git"); err != nil {
				return err
			}
			return g.io.Print(struct {
				Disconnected bool `json:"disconnected"`
			}{true}, func() error {
				g.io.Successf("Disconnected %s; if it had a webhook, delete it on the repository host too", t)
				return nil
			})
		},
	}
	f.add(cmd, needService)
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "don't ask for confirmation")
	return cmd
}

func gitTargetText(c apitypes.GitConnection) string {
	s := c.Repo + "@" + c.Branch
	if c.Provider != "" && c.Provider != apitypes.GitHub {
		s = strings.TrimPrefix(strings.TrimPrefix(c.Host, "https://"), "http://") + "/" + s
	}
	if c.Dir != "" {
		s += " in " + c.Dir + "/"
	}
	return s
}

func commitText(c apitypes.Commit) string {
	s := c.SHA[:min(7, len(c.SHA))]
	if c.Message != "" {
		s += " " + c.Message
	}
	if c.Author != "" {
		s += " (" + c.Author + ")"
	}
	return s
}

func setText(set bool) string {
	if set {
		return "set"
	}
	return "not set"
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}
