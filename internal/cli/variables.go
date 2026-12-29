package cli

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

func newEnvCmd(g *globals) *cobra.Command {
	cmd := group(&cobra.Command{
		Use:   "env",
		Short: "Manage variables (staged until applied)",
		Long: `Variables are set per service, or shared by every service in an environment
(--shared). Changes are staged: they go live with ` + "`dock apply`" + `, with --deploy,
or (for a service's own variables) with its next ` + "`dock deploy`" + `.

Values may reference other variables: ${{shared.KEY}} or ${{service.KEY}}.
(` + "`dock environment`" + ` manages environments; ` + "`dock env clone`" + `, ` + "`lock`" + `, ` + "`unlock`" + `, ` + "`previews`" + ` and ` + "`move`" + ` are
` + "`dock environment`" + `'s.)`,
	})
	cmd.AddCommand(newEnvListCmd(g), newEnvSetCmd(g), newEnvUnsetCmd(g), newEnvImportCmd(g), newEnvironmentCloneCmd(g),
		newEnvironmentLockCmd(g), newEnvironmentUnlockCmd(g), newPreviewsCmd(g), newEnvironmentMoveCmd(g),
		newEnvironmentSleepCmd(g), newEnvironmentWakeCmd(g), newEnvironmentSleepAfterCmd(g))
	return cmd
}

func newEnvListCmd(g *globals) *cobra.Command {
	var f targetFlags
	var reveal bool
	cmd := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List variables: shared ones and the service's (or every service's)",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, t, err := g.open(f, needEnvironment)
			if err != nil {
				return err
			}
			q := url.Values{}
			if t.Service != "" {
				q.Set("service", t.Service)
			}
			if reveal {
				q.Set("reveal", "true")
			}
			vars, err := get[[]apitypes.Variable](cmd.Context(), s, t.envPath()+"/variables?"+q.Encode())
			if err != nil {
				return err
			}
			return g.io.Print(vars, func() error {
				if len(vars) == 0 {
					g.io.Successf("No variables in %s", t)
					return nil
				}
				headers := []string{"key", "scope", "pending"}
				if reveal {
					headers = append(headers, "value")
				}
				tb := g.io.Table(headers...)
				for _, v := range vars {
					scope := "shared"
					if v.Scope == apitypes.ScopeService {
						scope = v.Service
					}
					row := []string{v.Key, scope, dash(string(v.Pending))}
					if reveal {
						row = append(row, deref(v.Value))
					}
					tb.Row(row...)
				}
				return tb.Flush()
			})
		},
	}
	f.add(cmd, needService)
	cmd.Flags().BoolVar(&reveal, "reveal", false, "show live values (admin)")
	return cmd
}

// varTarget is the shared flag set of set, unset and import.
type varTarget struct {
	targetFlags
	shared, deploy, detach bool
}

func (v *varTarget) add(cmd *cobra.Command) {
	v.targetFlags.add(cmd, needService)
	cmd.Flags().BoolVar(&v.shared, "shared", false, "environment-level variables shared by every service")
	addDeployFlags(cmd, &v.deploy, &v.detach)
}

// stageVariables sends one SetVariablesRequest for v's target.
func (g *globals) stageVariables(cmd *cobra.Command, v varTarget, req apitypes.SetVariablesRequest, what string) error {
	need := needService
	if v.shared {
		need = needEnvironment
	}
	s, t, err := g.open(v.targetFlags, need)
	if err != nil {
		return err
	}
	where := "as shared variables"
	if v.shared {
		t.Service = ""
	} else {
		req.Service = t.Service
		where = "for " + t.Service
	}
	req.Apply = v.deploy
	return g.stage(cmd.Context(), s, t, stageOpts{what: what + " " + where, deploy: v.deploy, detach: v.detach}, func() (apitypes.ChangeResult, error) {
		return send[apitypes.ChangeResult](cmd.Context(), s, http.MethodPatch, t.envPath()+"/variables", req)
	})
}

func newEnvSetCmd(g *globals) *cobra.Command {
	var v varTarget
	cmd := &cobra.Command{
		Use:   "set KEY=value...",
		Short: "Stage setting variables",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			set := map[string]string{}
			for _, a := range args {
				k, val, ok := strings.Cut(a, "=")
				if !ok || k == "" {
					return usageError(fmt.Sprintf("%q is not KEY=value", a), "Quote values with spaces: `dock env set 'GREETING=hello world'`.")
				}
				set[k] = val
			}
			return g.stageVariables(cmd, v, apitypes.SetVariablesRequest{Set: set}, "Set "+keyList(set))
		},
	}
	v.add(cmd)
	return cmd
}

func newEnvUnsetCmd(g *globals) *cobra.Command {
	var v varTarget
	cmd := &cobra.Command{
		Use:   "unset KEY...",
		Short: "Stage removing variables",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return g.stageVariables(cmd, v, apitypes.SetVariablesRequest{Unset: args}, "Unset "+strings.Join(args, ", "))
		},
	}
	v.add(cmd)
	return cmd
}

func newEnvImportCmd(g *globals) *cobra.Command {
	var v varTarget
	cmd := &cobra.Command{
		Use:   "import <file>",
		Short: "Stage every variable in a .env file",
		Long: `Stage every KEY=value in a .env file. Blank lines and # comments are
skipped, "export " prefixes are allowed, and values may be single- or
double-quoted (double quotes understand \n, \r, \t, \", \$ and \\). A quoted
value may span lines. Use - for stdin.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			set, err := readDotenv(args[0])
			if err != nil {
				return err
			}
			if len(set) == 0 {
				return usageError("no variables in "+args[0], "Lines look like KEY=value.")
			}
			return g.stageVariables(cmd, v, apitypes.SetVariablesRequest{Set: set}, fmt.Sprintf("Imported %s from %s", plural(len(set), "variable"), args[0]))
		},
	}
	v.add(cmd)
	return cmd
}

func keyList(m map[string]string) string {
	return strings.Join(slices.Sorted(maps.Keys(m)), ", ")
}

// readDotenv parses a .env file (or stdin for "-").
func readDotenv(path string) (map[string]string, error) {
	f := os.Stdin
	if path != "-" {
		var err error
		if f, err = os.Open(path); err != nil {
			return nil, usageError(err.Error(), "Pass the path of a .env file.")
		}
		defer func() { _ = f.Close() }()
	}
	content, err := io.ReadAll(io.LimitReader(f, maxImportFile+1))
	if err != nil {
		return nil, err
	}
	if len(content) > maxImportFile {
		return nil, usageError(fmt.Sprintf("%s is larger than %d KB", path, maxImportFile>>10), "Pass a file with KEY=value lines.")
	}
	vars, line, err := parseDotenv(string(content))
	if err != nil {
		return nil, usageError(fmt.Sprintf("%s:%d: %v", path, line, err), "Lines look like KEY=value.")
	}
	return vars, nil
}

// dotenvQuoted matches a quoted value and the rest of its last line: what
// double quotes hold, what single quotes hold, what follows.
var dotenvQuoted = regexp.MustCompile(`^(?:"((?:[^"\\]|\\[\s\S])*)"|'([^']*)')([^\n]*)`)

// dotenvEscapes resolves the escapes double quotes understand.
var dotenvEscapes = strings.NewReplacer(`\n`, "\n", `\r`, "\r", `\t`, "\t", `\"`, `"`, `\$`, "$", `\\`, `\`)

// parseDotenv parses .env text as the web's paste does (dotenv.ts). A
// quoted value may span lines and have a comment after it. The line is the
// one err is about.
func parseDotenv(content string) (vars map[string]string, line int, err error) {
	vars = map[string]string{}
	rest := strings.ReplaceAll(content, "\r\n", "\n")
	for line = 1; rest != ""; line++ {
		row, next, _ := strings.Cut(rest, "\n")
		here := rest
		rest = next
		if row = strings.TrimSpace(row); row == "" || row[0] == '#' {
			continue
		}
		key, value, found := strings.Cut(strings.TrimPrefix(row, "export "), "=")
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		if !found || key == "" {
			return nil, line, errors.New("expected KEY=value")
		}
		if value == "" || !strings.Contains(`"'`, value[:1]) {
			value, _, _ = strings.Cut(value, " #")
			vars[key] = strings.TrimSpace(value)
			continue
		}
		_, value, _ = strings.Cut(here, "=")
		value = strings.TrimSpace(value)
		quoted := dotenvQuoted.FindStringSubmatch(value)
		if quoted == nil {
			return nil, line, fmt.Errorf("the quote around %s is never closed", key)
		}
		if after := strings.TrimSpace(quoted[3]); after != "" && after[0] != '#' {
			return nil, line, fmt.Errorf("text after the closing quote of %s", key)
		}
		vars[key] = quoted[2]
		if quoted[1] != "" {
			vars[key] = dotenvEscapes.Replace(quoted[1])
		}
		line += strings.Count(quoted[0], "\n")
		rest = strings.TrimPrefix(value[len(quoted[0]):], "\n")
	}
	return vars, 0, nil
}
