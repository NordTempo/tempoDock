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
	if len(envs) != 3 || envs[0].Name != "production" || len(envs[0].Servers) != 1 {
		t.Fatalf("the test organization has %+v, want production, staging and previews", envs)
	}
	server := envs[0].Servers[0].Name
	if code, _, _ := exec(t, "org", "environment", "set", "qa"); code != int(output.ExitUsage) {
		t.Fatalf("set without servers: exit %d", code)
	}
	e := ok[apitypes.OrgEnvironment](t, "org", "environment", "set", "qa", "--server", server)
	if e.AnyServer || len(e.Servers) != 1 || e.Servers[0].Name != server {
		t.Fatalf("set: %+v", e)
	}
	if _, out, _ := exec(t, "org", "environment", "list"); !strings.Contains(out, "any server: "+server) || !strings.Contains(out, "qa") {
		t.Fatalf("list: %s", out)
	}
	ok[apitypes.Project](t, "project", "create", "shop", "--environment", "production", "--environment", "qa")
	if got := ok[[]apitypes.Environment](t, "environment", "list", "-p", "shop"); len(got) != 2 {
		t.Fatalf("the project has %+v, want production and qa", got)
	}
	if code, _, stderr := exec(t, "org", "environment", "remove", "qa"); code != 0 {
		t.Fatalf("remove: exit %d %s", code, stderr)
	}
}
