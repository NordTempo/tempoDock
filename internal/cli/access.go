package cli

import (
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/cli/output"
)

// Admin commands: tokens, users, the audit log and servers.

func newTokenCmd(g *globals) *cobra.Command {
	cmd := group(&cobra.Command{
		Use:   "token",
		Short: "Manage API tokens (admin; your own with any role)",
		Long: `API tokens for the CLI, CI and agents. A token has a scope (read < deploy <
admin) and can be limited to one project or one environment of it. Its
database access is a Data panel grant like any other:
` + "`dock token grant <token> data:read --kinds other,previews`" + `.`,
	})
	cmd.AddCommand(newTokenListCmd(g), newTokenCreateCmd(g), newTokenRevokeCmd(g))
	cmd.AddCommand(newTokenAccessCmds(g)...)
	return cmd
}

func newTokenListCmd(g *globals) *cobra.Command {
	var mine bool
	cmd := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List tokens",
		Long: `List the organization's tokens and its members' ` + "`dock login`" + ` tokens
(admin). --mine lists only yours, with any role: your ` + "`dock login`" + ` tokens
and the tokens you created. You can revoke your own with ` + "`dock token revoke`" + `.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, err := g.connect()
			if err != nil {
				return err
			}
			path := apiPrefix + "/tokens"
			if mine {
				path = apiPrefix + "/me/tokens"
			}
			tokens, err := get[[]apitypes.Token](cmd.Context(), s, path)
			if err != nil {
				return err
			}
			return g.io.Print(tokens, func() error {
				t := g.io.Table("id", "name", "scope", "limited to", "status", "last used", "created by")
				for _, tk := range tokens {
					t.Row(itoa(tk.ID), tk.Name, string(tk.Scope), dash(tokenLimit(tk.Project, tk.Environment)), tokenStatus(tk), agoPtr(tk.LastUsedAt), tk.CreatedBy)
				}
				return t.Flush()
			})
		},
	}
	cmd.Flags().BoolVar(&mine, "mine", false, "only your own tokens")
	return cmd
}

func tokenLimit(project, env string) string {
	if env != "" {
		return project + "/" + env
	}
	return project
}

func tokenStatus(t apitypes.Token) string {
	switch {
	case t.RevokedAt != nil:
		return "revoked"
	case t.ExpiresAt == nil:
		return "active"
	case t.ExpiresAt.Before(time.Now()):
		return "expired"
	default:
		return "expires " + t.ExpiresAt.Local().Format("2006-01-02")
	}
}

func newTokenCreateCmd(g *globals) *cobra.Command {
	var scope, project, env, expires string
	var operator bool
	cmd := &cobra.Command{
		Use:   "create <name> --scope read|deploy|admin",
		Short: "Create a token; its secret is shown once",
		Long: `Create a token. The secret is printed once (also with --json) and can't be
shown again. The token belongs to the organization in use. --project and
--environment limit the token; they are never taken from the directory's
link. A read or deploy token gets no database access until it is given a
Data panel role (` + "`dock token grant <token> data:read`" + `).`,
		Example: `  dock token create ci --scope deploy --project shop --environment staging --expires 90d`,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if scope == "" {
				var err error
				if scope, err = g.io.Choose("Scope", "scope", []string{"read", "deploy", "admin"}); err != nil {
					return err
				}
			}
			days, err := parseExpiry(expires)
			if err != nil {
				return err
			}
			s, err := g.connect()
			if err != nil {
				return err
			}
			req := apitypes.CreateTokenRequest{Name: args[0], Scope: apitypes.Scope(scope), Project: project, Environment: env, ExpiresInDays: days, Operator: operator}
			ct, err := send[apitypes.CreatedToken](cmd.Context(), s, http.MethodPost, apiPrefix+"/tokens", req)
			if err != nil {
				return err
			}
			return g.io.Print(ct, func() error {
				limit := ""
				if l := tokenLimit(ct.Token.Project, ct.Token.Environment); l != "" {
					limit = ", limited to " + l
				}
				g.io.Successf("Created token %s (id %d, scope %s%s, %s)", ct.Token.Name, ct.Token.ID, ct.Token.Scope, limit, tokenStatus(ct.Token))
				_, _ = fmt.Fprintln(g.io.Out, ct.Secret)
				g.io.Warnf("Store the token now; it is never shown again.")
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&scope, "scope", "", "read, deploy or admin")
	cmd.Flags().StringVarP(&project, "project", "p", "", "limit the token to this project")
	cmd.Flags().StringVarP(&env, "environment", "e", "", "limit the token to this environment of --project")
	cmd.Flags().StringVar(&expires, "expires", "", "lifetime: days like 90d, or a duration like 720h (default: never)")
	cmd.Flags().BoolVar(&operator, "operator", false, "refused since ADR 0080: make a platform token with dock platform token create")
	_ = cmd.Flags().MarkHidden("operator")
	return cmd
}

// parseExpiry turns "90d", "90" or a Go duration into whole days (rounded
// up). Empty means never.
func parseExpiry(s string) (int, error) {
	if s == "" {
		return 0, nil
	}
	if n, err := strconv.Atoi(strings.TrimSuffix(s, "d")); err == nil && n > 0 {
		return n, nil
	}
	if d, err := time.ParseDuration(s); err == nil && d > 0 {
		return int(math.Ceil(d.Hours() / 24)), nil
	}
	return 0, usageError(fmt.Sprintf("invalid --expires %q", s), "Use days like 90d, or a duration like 720h.")
}

// newTokenAccessCmds are `dock token access` and `dock token grant`: an
// org agent's grants and groups (ADR 0080, 6b).
func newTokenAccessCmds(g *globals) []*cobra.Command {
	printAccess := func(a apitypes.AgentAccess) error {
		return g.io.Print(a, func() error {
			g.io.Successf("token %s (%d), in %s", a.Name, a.TokenID, dash(strings.Join(a.Groups, ", ")))
			if a.RulesBypass {
				g.io.Detail("Bypasses the organization's agent rules")
			}
			t := g.io.Table("grant", "role", "on")
			for _, x := range a.Grants {
				t.Row(itoa(x.ID), x.Role, grantPlace(x))
			}
			return t.Flush()
		})
	}
	access := &cobra.Command{
		Use: "access <name|id>", Short: "An org token's grants and groups: what it may do (admin)", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := g.connect()
			if err != nil {
				return err
			}
			a, err := get[apitypes.AgentAccess](cmd.Context(), s, apiPrefix+"/tokens/"+url.PathEscape(args[0])+"/access")
			if err != nil {
				return err
			}
			return printAccess(a)
		},
	}
	var gf grantFlags
	grant := &cobra.Command{
		Use: "grant <name|id> <role>", Short: "Give an org token a role at a place, beside its groups' (admin)", Args: cobra.ExactArgs(2),
		Example: "  dock token grant ci deploy:operate -p shop -e production\n  dock token grant ci logs:view --for 4h",
		RunE: func(cmd *cobra.Command, args []string) error {
			req, err := gf.request(args[1])
			if err != nil {
				return err
			}
			s, err := g.connect()
			if err != nil {
				return err
			}
			a, err := send[apitypes.AgentAccess](cmd.Context(), s, http.MethodPost, apiPrefix+"/tokens/"+url.PathEscape(args[0])+"/grants", req)
			if err != nil {
				return err
			}
			return printAccess(a)
		},
	}
	gf.add(grant)
	bypass := &cobra.Command{
		Use: "bypass <name|id> on|off", Short: "Stop exempting an org token from the agent rules (admin)", Args: cobra.ExactArgs(2),
		Long: "Ends a token's exemption from the organization's agent rules (off).\n\n" +
			"Exempting one (on) is for a person signed in to the web UI, in Settings › Agent rules:\n" +
			"the rules cap every agent, and the CLI acts with a token too.",
		ValidArgs: []string{"on", "off"},
		RunE: func(cmd *cobra.Command, args []string) error {
			if args[1] != "on" && args[1] != "off" {
				return usageError(fmt.Sprintf("say on or off, not %q", args[1]), "")
			}
			s, err := g.connect()
			if err != nil {
				return err
			}
			a, err := send[apitypes.AgentAccess](cmd.Context(), s, http.MethodPut, apiPrefix+"/tokens/"+url.PathEscape(args[0])+"/rules-bypass", map[string]bool{"bypass": args[1] == "on"})
			if err != nil {
				return err
			}
			return printAccess(a)
		},
	}
	return []*cobra.Command{access, grant, bypass}
}

func newTokenRevokeCmd(g *globals) *cobra.Command {
	return &cobra.Command{
		Use:   "revoke <id>",
		Short: "Revoke a token; it stops working immediately",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil {
				return usageError(fmt.Sprintf("%q is not a token id", args[0]), "Token ids are shown by `dock token list`.")
			}
			s, err := g.connect()
			if err != nil {
				return err
			}
			if err := del(cmd.Context(), s, apiPrefix+"/tokens/"+itoa(id)); err != nil {
				return err
			}
			v := struct {
				ID      int64 `json:"id"`
				Revoked bool  `json:"revoked"`
			}{id, true}
			return g.io.Print(v, func() error {
				g.io.Successf("Revoked token %d", id)
				return nil
			})
		},
	}
}

func newUserCmd(g *globals) *cobra.Command {
	cmd := group(&cobra.Command{Use: "user", Short: "Manage users who log in to the web UI (admin)"})
	list := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List users",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, err := g.connect()
			if err != nil {
				return err
			}
			users, err := get[[]apitypes.User](cmd.Context(), s, apiPrefix+"/users")
			if err != nil {
				return err
			}
			return g.io.Print(users, func() error {
				t := g.io.Table("id", "email", "name", "role", "status", "two-factor", "sessions", "tokens", "created")
				for _, u := range users {
					status := "active"
					if u.DisabledAt != nil {
						status = "disabled"
					}
					t.Row(itoa(u.ID), u.Email, u.Name, string(u.Role), status, onOff(u.TwoFactor), strconv.Itoa(u.Sessions), strconv.Itoa(u.Tokens), ago(u.CreatedAt))
				}
				return t.Flush()
			})
		},
	}

	var req apitypes.CreateUserRequest
	var role string
	create := &cobra.Command{
		Use:   "create --email <email> --name <name> --role read|deploy|admin",
		Short: "Create a user",
		Long:  "Create a user. Without --password, it is prompted for on a terminal (at least 12 characters).",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var err error
			if req.Email == "" {
				if req.Email, err = g.io.Prompt("Email", "email"); err != nil {
					return err
				}
			}
			if req.Name == "" {
				if req.Name, err = g.io.Prompt("Name", "name"); err != nil {
					return err
				}
			}
			if role == "" {
				if role, err = g.io.Choose("Role", "role", []string{"read", "deploy", "admin"}); err != nil {
					return err
				}
			}
			req.Role = apitypes.Scope(role)
			if req.Password == "" {
				if req.Password, err = g.io.PromptSecret("Password", "password"); err != nil {
					return err
				}
			}
			s, err := g.connect()
			if err != nil {
				return err
			}
			u, err := send[apitypes.User](cmd.Context(), s, http.MethodPost, apiPrefix+"/users", req)
			if err != nil {
				return err
			}
			return g.io.Print(u, func() error {
				g.io.Successf("Created user %s <%s> with role %s", u.Name, u.Email, u.Role)
				if u.Operator {
					g.io.Successf("%s is a platform operator", u.Email)
				}
				return nil
			})
		},
	}
	create.Flags().StringVar(&req.Email, "email", "", "login email")
	create.Flags().StringVar(&req.Name, "name", "", "display name")
	create.Flags().StringVar(&role, "role", "", "read, deploy or admin")
	create.Flags().BoolVar(&req.Operator, "operator", false, "make them a platform operator too")
	create.Flags().StringVar(&req.Password, "password", "", "password (prompted for on a terminal)")

	cmd.AddCommand(list, create,
		newUserStateCmd(g, "disable", "Disable a user: they can't log in, their sessions and dock login tokens end", "disable", "Disabled"),
		newUserStateCmd(g, "enable", "Let a disabled user log in again", "enable", "Enabled"),
		newUserDeleteCmd(g), newUserResetPasswordCmd(g), newUserPlatformRoleCmd(g))
	return cmd
}

// findUser resolves a user given by email or id.
func findUser(cmd *cobra.Command, s *session, who string) (apitypes.User, error) {
	users, err := get[[]apitypes.User](cmd.Context(), s, apiPrefix+"/users")
	if err != nil {
		return apitypes.User{}, err
	}
	for _, u := range users {
		if strings.EqualFold(u.Email, who) || itoa(u.ID) == who {
			return u, nil
		}
	}
	return apitypes.User{}, &output.Error{Exit: output.ExitNotFound, Message: fmt.Sprintf("no user %q", who), Hint: "Users are shown by `dock user list`."}
}

func newUserStateCmd(g *globals, use, short, action, done string) *cobra.Command {
	return &cobra.Command{
		Use:   use + " <email|id>",
		Short: short,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := g.connect()
			if err != nil {
				return err
			}
			u, err := findUser(cmd, s, args[0])
			if err != nil {
				return err
			}
			u, err = send[apitypes.User](cmd.Context(), s, http.MethodPost, apiPrefix+"/users/"+itoa(u.ID)+"/"+action, nil)
			if err != nil {
				return err
			}
			return g.io.Print(u, func() error {
				g.io.Successf("%s user %s", done, u.Email)
				return nil
			})
		},
	}
}

func newUserDeleteCmd(g *globals) *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:   "delete <email|id>",
		Short: "Delete a user; their dock login tokens end, audit history and other tokens stay",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := g.connect()
			if err != nil {
				return err
			}
			u, err := findUser(cmd, s, args[0])
			if err != nil {
				return err
			}
			if !yes {
				if err := g.io.Confirm(fmt.Sprintf("Delete user %s?", u.Email), "yes"); err != nil {
					return err
				}
			}
			if err := del(cmd.Context(), s, apiPrefix+"/users/"+itoa(u.ID)); err != nil {
				return err
			}
			v := struct {
				ID      int64  `json:"id"`
				Email   string `json:"email"`
				Deleted bool   `json:"deleted"`
			}{u.ID, u.Email, true}
			return g.io.Print(v, func() error {
				g.io.Successf("Deleted user %s", u.Email)
				return nil
			})
		},
	}
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "don't ask for confirmation")
	return cmd
}

func newUserResetPasswordCmd(g *globals) *cobra.Command {
	var password string
	cmd := &cobra.Command{
		Use:   "reset-password <email|id> [--password <new>]",
		Short: "Set a user's password, or generate one; their sessions and dock login tokens end",
		Long: `Reset another user's password. Without --password a password is generated
and printed once. Change your own with ` + "`dock me password`" + `.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := g.connect()
			if err != nil {
				return err
			}
			u, err := findUser(cmd, s, args[0])
			if err != nil {
				return err
			}
			res, err := send[apitypes.ResetPasswordResult](cmd.Context(), s, http.MethodPost, apiPrefix+"/users/"+itoa(u.ID)+"/reset-password",
				apitypes.ResetPasswordRequest{Password: password})
			if err != nil {
				return err
			}
			return g.io.Print(res, func() error {
				g.io.Successf("Reset the password of %s; their sessions ended", res.User.Email)
				if res.Password != "" {
					_, _ = fmt.Fprintln(g.io.Out, res.Password)
					g.io.Warnf("Pass the password on now; it is never shown again.")
				}
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&password, "password", "", "the new password (at least 12 characters); generated when omitted")
	return cmd
}

func newAuditCmd(g *globals) *cobra.Command {
	var project, env, service, action string
	var limit int
	var platform bool
	cmd := &cobra.Command{
		Use:   "audit",
		Short: "Show the audit log, newest first",
		Long: `Every mutating action in the organization with who did it. Filters are
explicit flags; the directory's link is not used. --platform shows the
platform's log instead (servers, accounts, backup settings; operators).`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, err := g.connect()
			if err != nil {
				return err
			}
			q := url.Values{"limit": {strconv.Itoa(limit)}}
			if platform {
				q.Set("platform", "true")
			}
			for k, v := range map[string]string{"project": project, "environment": env, "service": service, "action": action} {
				if v != "" {
					q.Set(k, v)
				}
			}
			events, err := get[[]apitypes.AuditEvent](cmd.Context(), s, apiPrefix+"/audit?"+q.Encode())
			if err != nil {
				return err
			}
			return g.io.Print(events, func() error {
				t := g.io.Table("time", "actor", "action", "target", "summary")
				for _, e := range events {
					t.Row(e.CreatedAt.Local().Format("2006-01-02 15:04:05"), e.Actor, e.Action, e.Target, e.Summary)
				}
				return t.Flush()
			})
		},
	}
	cmd.Flags().StringVarP(&project, "project", "p", "", "only this project")
	cmd.Flags().StringVarP(&env, "environment", "e", "", "only this environment of --project")
	cmd.Flags().StringVarP(&service, "service", "s", "", "only events targeting this service of --project and --environment")
	cmd.Flags().StringVar(&action, "action", "", "action prefix, e.g. release. or domain.add")
	cmd.Flags().IntVarP(&limit, "limit", "n", 50, "how many events (max 500)")
	cmd.Flags().BoolVar(&platform, "platform", false, "the platform's log instead of the organization's (operators)")
	return cmd
}
