package cli

import (
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// Your agents (ADR 0080): `dock agent settings` and `dock agent set`, what
// your `dock login` tokens may use of your access in an organization.

var agentKinds = []string{"production", "other", "previews"}

func newAgentCmd(g *globals) *cobra.Command {
	cmd := group(&cobra.Command{Use: "agent", Short: "What your agents (`dock login` tokens) may do with your access"})
	var agent int64
	settings := &cobra.Command{
		Use: "settings", Short: "Each area role's level for your agents, per environment kind, and where they ask you first", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, err := g.connect()
			if err != nil {
				return err
			}
			cur, err := get[apitypes.AgentSettings](cmd.Context(), s, fmt.Sprintf("%s/me/agent-settings?agent=%d", apiPrefix, agent))
			if err != nil {
				return err
			}
			return printAgentSettings(g, cur)
		},
	}
	settings.Flags().Int64Var(&agent, "agent", 0, "one agent's narrowing (its token ID, from dock token list --mine) instead of all your agents'")

	var kinds []string
	var ask, noAsk bool
	set := &cobra.Command{
		Use:   "set AREA=LEVEL...",
		Short: "Set areas' levels for your agents: a level of the area (`dock role list`), all or off",
		Long: `Sets what your agents may use of your access, for every environment kind or
only --kinds. --ask makes their changes there wait for your approval (the
Inbox); --no-ask stops that. An agent may tighten this; loosening it needs
you, signed in on the Account page. --agent narrows one agent only.`,
		Example: `  dock agent set deploy=off --kinds production
  dock agent set deploy=edit data=read --kinds other,previews --ask`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := checkAgentKinds(kinds); err != nil {
				return err
			}
			s, err := g.connect()
			if err != nil {
				return err
			}
			path := fmt.Sprintf("%s/me/agent-settings?agent=%d", apiPrefix, agent)
			cur, err := get[apitypes.AgentSettings](cmd.Context(), s, path)
			if err != nil {
				return err
			}
			change := agentChange{args: args, kinds: kinds, ask: ask, setAsk: ask || noAsk}
			cells, err := change.cells(cur.Settings)
			if err != nil {
				return err
			}
			req := apitypes.AgentSettings{Agent: agent, Settings: cells}
			next, err := send[apitypes.AgentSettings](cmd.Context(), s, http.MethodPut, apiPrefix+"/me/agent-settings", req)
			if err != nil {
				return err
			}
			return printAgentSettings(g, next)
		},
	}
	set.Flags().StringSliceVar(&kinds, "kinds", nil, "only these environment kinds: production, other, previews (default all)")
	set.Flags().BoolVar(&ask, "ask", false, "their changes there wait for your approval")
	set.Flags().BoolVar(&noAsk, "no-ask", false, "stop asking you first there")
	set.Flags().Int64Var(&agent, "agent", 0, "narrow one agent only (its token ID)")
	set.MarkFlagsMutuallyExclusive("ask", "no-ask")
	cmd.AddCommand(settings, set, newAgentRulesCmd(g), newAgentRuleCmd(g))
	return cmd
}

func checkAgentKinds(kinds []string) error {
	for _, k := range kinds {
		if !slices.Contains(agentKinds, k) {
			return usageError(fmt.Sprintf("--kinds takes production, other and previews, not %q", k), "")
		}
	}
	return nil
}

// agentChange is what `dock agent set` and `dock agent rule` are asked to
// change: AREA=LEVEL args, for kinds (none is all of them) and, with
// setAsk, whether agents ask first.
type agentChange struct {
	args, kinds []string
	ask, setAsk bool
}

// cells is the settings in cur the change is about, changed.
func (ch agentChange) cells(cur []apitypes.AgentSetting) ([]apitypes.AgentSetting, error) {
	var out []apitypes.AgentSetting
	for _, arg := range ch.args {
		area, level, ok := strings.Cut(arg, "=")
		if !ok {
			return nil, usageError(fmt.Sprintf("write each as AREA=LEVEL, like deploy=view, not %q", arg), "")
		}
		if !slices.ContainsFunc(cur, func(c apitypes.AgentSetting) bool { return c.Area == area }) {
			return nil, usageError(fmt.Sprintf("%q isn't an area role", area), "`dock role list` lists them, like deploy")
		}
		for _, c := range cur {
			if c.Area != area || len(ch.kinds) > 0 && !slices.Contains(ch.kinds, c.Kind) {
				continue
			}
			c.Level = level
			if ch.setAsk {
				c.Ask = ch.ask
			}
			out = append(out, c)
		}
	}
	return out, nil
}

func newAgentRulesCmd(g *globals) *cobra.Command {
	return &cobra.Command{
		Use: "rules", Short: "The organization's agent rules: the most its agents may use, per area and kind, and where they ask an approver (admin)", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, err := g.connect()
			if err != nil {
				return err
			}
			cur, err := get[apitypes.AgentSettings](cmd.Context(), s, apiPrefix+"/agent-rules")
			if err != nil {
				return err
			}
			return printAgentSettings(g, cur)
		},
	}
}

func newAgentRuleCmd(g *globals) *cobra.Command {
	var kinds []string
	var ask, noAsk bool
	cmd := &cobra.Command{
		Use:   "rule AREA=LEVEL...",
		Short: "Set the organization's agent rules: the most every agent may use (admin)",
		Long: `Caps every agent of the organization (people's dock login and its tokens,
but those that bypass the rules) at a level of an area, for every
environment kind or only --kinds; all is no rule. --ask makes their
changes there wait for an approver.`,
		Example: `  dock agent rule data=propose --kinds production
  dock agent rule deploy=all --kinds production --ask`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := checkAgentKinds(kinds); err != nil {
				return err
			}
			s, err := g.connect()
			if err != nil {
				return err
			}
			cur, err := get[apitypes.AgentSettings](cmd.Context(), s, apiPrefix+"/agent-rules")
			if err != nil {
				return err
			}
			change := agentChange{args: args, kinds: kinds, ask: ask, setAsk: ask || noAsk}
			cells, err := change.cells(cur.Settings)
			if err != nil {
				return err
			}
			req := apitypes.AgentSettings{Settings: cells}
			next, err := send[apitypes.AgentSettings](cmd.Context(), s, http.MethodPut, apiPrefix+"/agent-rules", req)
			if err != nil {
				return err
			}
			return printAgentSettings(g, next)
		},
	}
	cmd.Flags().StringSliceVar(&kinds, "kinds", nil, "only these environment kinds: production, other, previews (default all)")
	cmd.Flags().BoolVar(&ask, "ask", false, "agents' changes there wait for an approver")
	cmd.Flags().BoolVar(&noAsk, "no-ask", false, "stop asking first there")
	cmd.MarkFlagsMutuallyExclusive("ask", "no-ask")
	return cmd
}

func printAgentSettings(g *globals, a apitypes.AgentSettings) error {
	return g.io.Print(a, func() error {
		t := g.io.Table("area", "production", "other", "previews")
		var row []string
		for _, s := range a.Settings {
			if len(row) == 0 {
				row = []string{s.Area}
			}
			cell := s.Level
			if s.Ask {
				cell += ", ask"
			}
			row = append(row, cell)
			if len(row) == 4 {
				t.Row(row...)
				row = nil
			}
		}
		return t.Flush()
	})
}
