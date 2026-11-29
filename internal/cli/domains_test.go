package cli

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/cli/output"
	"github.com/NordTempo/tempoDock/internal/clientconfig"
	"github.com/NordTempo/tempoDock/internal/node"
)

// Removing a hostname names the service's redirects that still point at
// it, however the hostname was typed.
func TestRedirectsTo(t *testing.T) {
	domains := []apitypes.Domain{
		{Hostname: "example.com"},
		{Hostname: "www.example.com", RedirectTo: "example.com"},
		{Hostname: "old.example.com", RedirectTo: "example.com"},
		{Hostname: "docs.example.com", RedirectTo: "example.dev"},
	}
	if got, want := redirectsTo(domains, "Example.com."), []string{"www.example.com", "old.example.com"}; !slices.Equal(got, want) {
		t.Errorf("redirectsTo = %v, want %v", got, want)
	}
	if got := redirectsTo(domains, "www.example.com"); len(got) != 0 {
		t.Errorf("nothing redirects to www.example.com, got %v", got)
	}
}

// Adding a service's first domain redeploys it to publish its port; when
// that release fails, the command fails with it instead of calling the
// domain live.
func TestDomainAddFollowsItsRedeploy(t *testing.T) {
	setup(t)
	srv := newTestServer(t)
	appDir(t)
	t.Setenv(clientconfig.EnvURL, srv.url)
	t.Setenv(clientconfig.EnvToken, srv.tokens[apitypes.ScopeAdmin])
	exec(t, "project", "create", "shop")
	ok[apitypes.Release](t, "deploy", "-p", "shop", "-e", "production", "-s", "web")

	srv.rt.FailHealthCheck(func(node.ContainerSpec) error { return errors.New("connection refused") })
	code, stdout, stderr := exec(t, "domain", "add", "shop.example.com", "-p", "shop", "-e", "production", "-s", "web")
	if code != int(output.ExitDeployFailed) || !strings.Contains(stderr, "Redeploying web to publish its port (release 2)") ||
		!strings.Contains(stderr, "release 2 of web failed") || strings.Contains(stdout+stderr, "is live") {
		t.Fatalf("domain add with a failing redeploy: exit %d\nstdout %s\nstderr %s", code, stdout, stderr)
	}

	// --json-file gets what --json prints: the error alone, no release.
	file := filepath.Join(t.TempDir(), "out.json")
	exec(t, "domain", "add", "www.shop.example.com", "-p", "shop", "-e", "production", "-s", "web", "--json-file", file)
	b, err := os.ReadFile(file)
	if err != nil || strings.Count(string(b), "\n") != 1 || !strings.HasPrefix(string(b), `{"error":`) {
		t.Fatalf("--json-file of a failed domain add: %v\n%s", err, b)
	}
}
