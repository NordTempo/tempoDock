package dbtemplates

import (
	"encoding/json"
	"os"
	"slices"
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// Every start command a template ever had is in testdata/commands.json. A
// new one goes there too, and the one before it into OldCmds: without that,
// applying a project file restarts the services that have it.
func TestStartCommandsAreKept(t *testing.T) {
	b, err := os.ReadFile("testdata/commands.json")
	if err != nil {
		t.Fatal(err)
	}
	var known map[apitypes.Template][]string
	if err := json.Unmarshal(b, &known); err != nil {
		t.Fatal(err)
	}
	for name, tmpl := range All {
		if !slices.Contains(known[name], tmpl.Cmd) {
			t.Errorf("%s has a new start command: add the old one to its OldCmds, and to testdata/commands.json:\n%s", name, quoted(t, tmpl.Cmd))
		}
		for _, cmd := range known[name] {
			if cmd != tmpl.Cmd && !slices.Contains(tmpl.OldCmds, cmd) {
				t.Errorf("%s had this start command before, which its OldCmds lack:\n%s", name, quoted(t, cmd))
			}
		}
	}
}

func quoted(t *testing.T, cmd string) string {
	t.Helper()
	b, err := json.Marshal(cmd)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
