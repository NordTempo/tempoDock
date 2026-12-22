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

// skillPath is the skill's file in an agent's skills directory.
var skillPath = filepath.Join("dock", "SKILL.md")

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
			path := filepath.Join(dir, skillPath)
			if err := writeSkill(dir); err != nil {
				return &output.Error{Exit: output.ExitUsage, Message: fmt.Sprintf("can't write %s: %v", path, err), Err: err,
					Hint: "Pass --dir a directory you can write to, where dock isn't a link to somewhere else."}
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

// writeSkill replaces the skill in dir whole, and never writes outside dir
// through a link a checkout brought along.
func writeSkill(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if err := root.MkdirAll(filepath.Dir(skillPath), 0o755); err != nil {
		return err
	}
	tmp := skillPath + ".tmp"
	_ = root.Remove(tmp)
	defer func() { _ = root.Remove(tmp) }()
	if err := root.WriteFile(tmp, []byte(skillMarkdown), 0o644); err != nil {
		return err
	}
	return root.Rename(tmp, skillPath)
}
