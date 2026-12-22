package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NordTempo/tempoDock/internal/cli/output"
)

// An agent loads the skill only when its frontmatter names its directory
// and has a description of at most 1024 characters.
func TestSkillInstall(t *testing.T) {
	setup(t)
	t.Chdir(t.TempDir())

	printed := ok[skillView](t, "skill").Markdown
	front, _, found := strings.Cut(strings.TrimPrefix(printed, "---\n"), "\n---\n")
	name, desc, _ := strings.Cut(front, "\ndescription: ")
	if !found || name != "name: dock" || desc == "" || len(desc) > 1024 || strings.Contains(desc, ": ") || strings.Contains(desc, "\n") {
		t.Errorf("frontmatter = %q", front)
	}

	for want, args := range map[string][]string{
		".claude/skills/dock/SKILL.md": {"skill", "install"},
		"agents/dock/SKILL.md":         {"skill", "install", "--dir", "agents"},
	} {
		if path := ok[skillInstalled](t, args...).Path; path != want {
			t.Errorf("%v wrote %s, want %s", args, path, want)
		}
		if err := os.WriteFile(want, []byte("an older CLI's skill"), 0o644); err != nil {
			t.Fatal(err)
		}
		ok[skillInstalled](t, args...)
		if b, err := os.ReadFile(want); err != nil || string(b) != printed {
			t.Errorf("%v left %q, %v", args, b, err)
		}
	}
}

// A checkout can bring links along: installing in it must not write to
// where they point.
func TestSkillInstallLinks(t *testing.T) {
	setup(t)
	outside := t.TempDir()
	mine := filepath.Join(outside, "SKILL.md")
	if err := os.WriteFile(mine, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := func(target string, at ...string) string {
		dir := t.TempDir()
		path := filepath.Join(append([]string{dir}, at...)...)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
		return dir
	}

	ok[skillInstalled](t, "skill", "install", "--dir", link(mine, "dock", "SKILL.md"))
	if code, _, stderr := exec(t, "skill", "install", "--dir", link(outside, "dock")); code != int(output.ExitUsage) {
		t.Errorf("a linked dock directory: exit %d, %s", code, stderr)
	}
	if b, err := os.ReadFile(mine); err != nil || string(b) != "mine" {
		t.Errorf("the linked file now holds %q, %v", b, err)
	}
}
