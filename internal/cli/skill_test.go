package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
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

	for _, args := range [][]string{{"skill", "install"}, {"skill", "install", "--dir", "agents"}} {
		path := ok[skillInstalled](t, args...).Path
		if filepath.Base(filepath.Dir(path)) != "dock" {
			t.Errorf("%v wrote %s, not in a directory named dock", args, path)
		}
		if err := os.WriteFile(path, []byte("an older CLI's skill"), 0o644); err != nil {
			t.Fatal(err)
		}
		ok[skillInstalled](t, args...)
		if b, err := os.ReadFile(path); err != nil || string(b) != printed {
			t.Errorf("%v left %q, %v", args, b, err)
		}
	}
}
