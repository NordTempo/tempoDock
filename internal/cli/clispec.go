//go:build !dockcli

package cli

import (
	"encoding/json"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// cliSpec is the command tree as data, keyed by command path without
// "dock" ("" is dock itself, "env set" is dock env set); every command
// takes --help. The web UI's
// unit tests parse every dock command Dock prints with it
// (web/src/ui/printedCommands.unit.test.ts).
type cliSpec struct {
	Commands map[string]commandSpec `json:"commands"`
}

type commandSpec struct {
	Aliases []string `json:"aliases,omitempty"`
	// Args are the counts of arguments it takes, up to maxProbedArgs;
	// that last one means that many or more.
	Args []int `json:"args"`
	// Group is a command that only groups others (dock itself, and those
	// made with group): a word after it must name one of them.
	Group bool `json:"group,omitempty"`
	// ValidArgs are the values of the argument at ValidArgsAt (or of
	// every argument when it is -1).
	ValidArgs   []string `json:"validArgs,omitempty"`
	ValidArgsAt int      `json:"validArgsAt,omitempty"`
	// Flags are those defined on the command; a subcommand also takes
	// its ancestors' persistent ones.
	Flags map[string]flagSpec `json:"flags,omitempty"`
	// Exclusive are flags that can't be passed together.
	Exclusive [][]string `json:"exclusive,omitempty"`
	Examples  []string   `json:"examples,omitempty"`
}

type flagSpec struct {
	Short string `json:"short,omitempty"`
	// Type is pflag's: bool, string, int, duration, stringArray, ...
	Type string `json:"type"`
	// Bare is the value the flag takes when given alone (bool flags, and
	// flags like --data); its value then follows =.
	Bare       string   `json:"bare,omitempty"`
	Values     []string `json:"values,omitempty"`
	Required   bool     `json:"required,omitempty"`
	Persistent bool     `json:"persistent,omitempty"`
}

// maxProbedArgs is how many arguments the spec tries a command with to
// find how many it takes.
const maxProbedArgs = 8

func newCLISpecCmd() *cobra.Command {
	var outPath string
	cmd := &cobra.Command{
		Use:    "cli-spec",
		Short:  "Print the command tree as JSON, for the web UI's tests",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			b, err := json.MarshalIndent(buildCLISpec(), "", " ")
			if err != nil {
				return err
			}
			b = append(b, '\n')
			if outPath == "" {
				_, err = cmd.OutOrStdout().Write(b)
				return err
			}
			return os.WriteFile(outPath, b, 0o644)
		},
	}
	cmd.Flags().StringVarP(&outPath, "output", "o", "", "write to this file instead of stdout")
	return cmd
}

func buildCLISpec() cliSpec {
	root := newRoot(&globals{})
	root.InitDefaultHelpCmd()
	root.InitDefaultCompletionCmd()
	root.InitDefaultVersionFlag()
	spec := cliSpec{Commands: map[string]commandSpec{}}
	var walk func(*cobra.Command)
	walk = func(c *cobra.Command) {
		path := strings.TrimSpace(strings.TrimPrefix(c.CommandPath(), "dock"))
		spec.Commands[path] = commandOf(c)
		for _, sub := range c.Commands() {
			walk(sub)
		}
	}
	walk(root)
	return spec
}

func commandOf(c *cobra.Command) commandSpec {
	s := commandSpec{
		Aliases:     c.Aliases,
		Group:       c.Annotations[groupAnnotation] == "true" || !c.HasParent(),
		Args:        argCounts(c),
		ValidArgs:   c.ValidArgs,
		ValidArgsAt: validArgsAt(c),
		Flags:       map[string]flagSpec{},
	}
	groups := map[string][]string{}
	add := func(f *pflag.Flag) {
		fs := flagSpec{Short: f.Shorthand, Type: f.Value.Type(), Bare: f.NoOptDefVal}
		if e, ok := f.Value.(interface{ values() []string }); ok {
			fs.Values = e.values()
		}
		fs.Required = slices.Contains(f.Annotations[cobra.BashCompOneRequiredFlag], "true")
		for _, g := range f.Annotations["cobra_annotation_mutually_exclusive"] {
			groups[g] = strings.Split(g, " ")
		}
		s.Flags[f.Name] = fs
	}
	c.LocalFlags().VisitAll(add)
	c.PersistentFlags().VisitAll(func(f *pflag.Flag) {
		fs := s.Flags[f.Name]
		fs.Persistent = true
		s.Flags[f.Name] = fs
	})
	for _, k := range slices.Sorted(maps.Keys(groups)) {
		s.Exclusive = append(s.Exclusive, groups[k])
	}
	cont := ""
	for l := range strings.SplitSeq(c.Example, "\n") {
		l = cont + strings.TrimSpace(l)
		if body, more := strings.CutSuffix(l, `\`); more {
			cont = body
			continue
		}
		cont = ""
		if l != "" {
			s.Examples = append(s.Examples, l)
		}
	}
	return s
}

// argCounts tries c's argument check with 0 to maxProbedArgs arguments,
// filled with placeholders or with the words its usage shows, and
// returns the counts it takes.
func argCounts(c *cobra.Command) []int {
	usage := strings.Fields(c.Use)[1:]
	for i, u := range usage {
		usage[i], _, _ = strings.Cut(strings.Trim(u, "[]<>"), "|")
	}
	ok := func(n int) bool {
		if c.Args == nil {
			return c.HasParent() || !c.HasSubCommands() || n == 0
		}
		filled, used := make([]string, n), make([]string, n)
		for i := range n {
			filled[i] = "x"
			used[i] = "x"
			if i < len(usage) {
				used[i] = usage[i]
			}
		}
		return c.Args(c, filled) == nil || c.Args(c, used) == nil
	}
	counts := []int{}
	for n := 0; n <= maxProbedArgs; n++ {
		if ok(n) {
			counts = append(counts, n)
		}
	}
	return counts
}

// validArgsAt is the place of the argument ValidArgs are for: where c's
// usage shows them as a|b|c, or -1 for every argument.
func validArgsAt(c *cobra.Command) int {
	if len(c.ValidArgs) == 0 {
		return 0
	}
	for i, u := range strings.Fields(c.Use)[1:] {
		if slices.Equal(strings.Split(strings.Trim(u, "[]"), "|"), c.ValidArgs) {
			return i
		}
	}
	return -1
}
