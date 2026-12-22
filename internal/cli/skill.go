package cli

import (
	_ "embed"
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/NordTempo/tempoDock/internal/cli/output"
)

// skillMarkdown is the agent skill `dock skill` prints: how to use this
// CLI, in the SKILL.md format coding agents load.
//
//go:embed SKILL.md
var skillMarkdown string

// skillView is `dock skill`'s output.
type skillView struct {
	Markdown string `json:"markdown"`
}

// skillInstalled is `dock skill install`'s output.
type skillInstalled struct {
	Path string `json:"path"`
}

func newSkillCmd(g *globals) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "skill",
		Short: "Print the skill that teaches an agent to use this CLI",
		Long: `Print a SKILL.md that teaches a coding agent (Claude Code, Codex, Cursor,
...) to work with Dock through this CLI: for agents that can't use the MCP
server (` + "`dock mcp`" + `). ` + "`dock skill install`" + ` puts it where agents look.`,
		Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			return g.io.Print(skillView{Markdown: skillMarkdown}, func() error {
				_, err := fmt.Fprint(g.io.Out, skillMarkdown)
				return err
			})
		},
	}

	var dir string
	install := &cobra.Command{
		Use:   "install",
		Short: "Write the skill where a coding agent finds it",
		Long: `Write the skill to dock/SKILL.md in an agent's skills directory, replacing
the one there. The default, .claude/skills, is this project's for Claude
Code; commit it to share it. Run it again after updating the CLI.

The skill holds no server or token: the agent uses DOCK_URL and DOCK_TOKEN,
or this machine's ` + "`dock login`" + `.`,
		Example: `  dock skill install
  dock skill install --dir ~/.claude/skills   # every project of yours
  dock skill install --dir .agents/skills     # Codex and others`,
		Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			path := filepath.Join(dir, "dock", "SKILL.md")
			if err := writeSkill(path); err != nil {
				return &output.Error{Exit: output.ExitUsage, Err: err, Hint: "Pass --dir a directory you can write to."}
			}
			return g.io.Print(skillInstalled{Path: path}, func() error {
				g.io.Successf("Wrote %s", path)
				return nil
			})
		},
	}
	install.Flags().StringVar(&dir, "dir", filepath.Join(".claude", "skills"), "the agent's skills directory")
	cmd.AddCommand(install)
	return cmd
}

func writeSkill(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(skillMarkdown), 0o644)
}
