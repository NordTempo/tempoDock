package checks

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// clientDeps is what the client-only CLI (make build-cli, -tags dockcli)
// may link besides the standard library: these packages of ours, and
// other modules with their packages.
var clientDeps = []string{
	"github.com/NordTempo/tempoDock/cmd/dock",
	"github.com/NordTempo/tempoDock/internal/apitypes",
	"github.com/NordTempo/tempoDock/internal/cli",
	"github.com/NordTempo/tempoDock/internal/cli/apiclient",
	"github.com/NordTempo/tempoDock/internal/cli/output",
	"github.com/NordTempo/tempoDock/internal/clientconfig",
	"github.com/NordTempo/tempoDock/internal/cron",
	"github.com/NordTempo/tempoDock/internal/pack",
	"github.com/NordTempo/tempoDock/internal/projectfile",
	"github.com/NordTempo/tempoDock/internal/repoconfig",
	"github.com/NordTempo/tempoDock/internal/runframe",
	"github.com/NordTempo/tempoDock/internal/sorted",
	"github.com/NordTempo/tempoDock/internal/update",
	"github.com/NordTempo/tempoDock/internal/version",
	"github.com/coder/websocket",     // `dock exec`, `run`, `connect` and `server shell`
	"github.com/moby/patternmatcher", // .dockerignore rules in pack
	"github.com/pelletier/go-toml",
	"github.com/spf13/cobra",
	"github.com/spf13/pflag",
	"golang.org/x/mod",
	"golang.org/x/sys",
	"golang.org/x/term",
}

// TestClientBuildStaysSmall fails when the client-only CLI links a package
// outside clientDeps: the daemon's (core, api, store, node), SQLite,
// Docker or Huma would grow the binary people install on laptops and slow
// its start.
func TestClientBuildStaysSmall(t *testing.T) {
	cmd := exec.Command("go", "list", "-tags", "dockcli", "-deps", "-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", "./cmd/dock")
	cmd.Dir = filepath.Join("..", "..", "..")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	for pkg := range strings.FieldsSeq(string(out)) {
		if !allowedClientDep(pkg) {
			t.Errorf("the client-only CLI (-tags dockcli) links %s. A file of internal/cli that imports core, api, store, node "+
				"or another daemon package starts with //go:build !dockcli and is reached only through serverCommands() (server_cmds.go); "+
				"`go list -tags dockcli -deps ./cmd/dock` and `go mod why` show the path. If it is a small leaf package the client needs, "+
				"add it to clientDeps in scripts/ci/checks/clientbuild_test.go.", pkg)
		}
	}
}

// allowedClientDep reports whether pkg is in clientDeps: equal to an entry,
// or, outside this module, under one.
func allowedClientDep(pkg string) bool {
	for _, d := range clientDeps {
		if pkg == d || !strings.HasPrefix(d, "github.com/NordTempo/") && strings.HasPrefix(pkg, d+"/") {
			return true
		}
	}
	return false
}
