package cli

import (
	"strings"
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/cli/output"
	"github.com/NordTempo/tempoDock/internal/clientconfig"
)

func TestOrgEnvironmentCommands(t *testing.T) {
	setup(t)
	srv := newTestServer(t)
	t.Setenv(clientconfig.EnvURL, srv.url)
	t.Setenv(clientconfig.EnvToken, srv.tokens[apitypes.ScopeAdmin])

	envs := ok[[]apitypes.OrgEnvironment](t, "org", "environment", "list")
	if len(envs) != 2 || envs[0].Name != "production" || len(envs[0].Servers) != 1 {
		t.Fatalf("a new organization has %+v, want production and previews", envs)
	}
	server := envs[0].Servers[0].Name
	if code, _, _ := exec(t, "org", "environment", "set", "staging"); code != int(output.ExitUsage) {
		t.Fatalf("set without servers: exit %d", code)
	}
	e := ok[apitypes.OrgEnvironment](t, "org", "environment", "set", "staging", "--server", server)
	if e.AnyServer || len(e.Servers) != 1 || e.Servers[0].Name != server {
		t.Fatalf("set: %+v", e)
	}
	if _, out, _ := exec(t, "org", "environment", "list"); !strings.Contains(out, "any server: "+server) || !strings.Contains(out, "staging") {
		t.Fatalf("list: %s", out)
	}
	if code, _, stderr := exec(t, "org", "environment", "remove", "staging"); code != 0 {
		t.Fatalf("remove: exit %d %s", code, stderr)
	}
}
