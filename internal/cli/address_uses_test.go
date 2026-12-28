package cli

import (
	"strings"
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/clientconfig"
)

// Swapping a domain says which service still runs with the old address
// and the command that fixes it, and `dock redeploy` does.
func TestOldAddressIsSaidUntilRedeploy(t *testing.T) {
	setup(t)
	srv := newTestServer(t)
	appDir(t)
	t.Setenv(clientconfig.EnvURL, srv.url)
	t.Setenv(clientconfig.EnvToken, srv.tokens[apitypes.ScopeAdmin])
	exec(t, "project", "create", "shop")
	at := []string{"-p", "shop", "-e", "production", "-s", "web"}
	run := func(args ...string) string {
		t.Helper()
		code, stdout, stderr := exec(t, append(args, at...)...)
		if code != 0 {
			t.Fatalf("%v: exit %d\n%s", args, code, stderr)
		}
		return stdout + stderr
	}
	says := func(out string, want ...string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(out, w) {
				t.Errorf("missing %q in:\n%s", w, out)
			}
		}
	}
	run("deploy")
	run("domain", "add", "old.example.com", "-d")
	run("release", "wait", "2")
	run("env", "set", "AUTH_URL=https://${{web.DOCK_PUBLIC_DOMAIN}}")
	run("deploy")

	says(run("domain", "remove", "old.example.com", "--yes"),
		"web still runs with old.example.com in AUTH_URL", "web has no domain left, so the next deploy of web fails")
	says(run("status"), "still old.example.com in AUTH_URL; web has no domain left")
	says(run("domain", "add", "new.example.com", "-d"),
		"web still runs with old.example.com in AUTH_URL", "Give it new.example.com, without a build: `dock redeploy -p shop -e production -s web`")
	says(run("status"), "still old.example.com in AUTH_URL (`dock redeploy -p shop -e production -s web`)")
	_, all, _ := exec(t, "status", "-a", "-p", "shop", "-e", "production")
	says(all, "web: still old.example.com in AUTH_URL")
	run("redeploy")
	if out := run("status"); strings.Contains(out, "AUTH_URL") {
		t.Errorf("still stale after a redeploy:\n%s", out)
	}
}
