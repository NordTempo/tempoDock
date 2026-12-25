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

func TestCutPath(t *testing.T) {
	for arg, want := range map[string][2]string{
		"shop.example.com":             {"shop.example.com", ""},
		"shop.example.com/":            {"shop.example.com/", ""},
		"shop.example.com/api/v1":      {"shop.example.com", "/api/v1"},
		"https://shop.example.com/api": {"shop.example.com", "/api"},
	} {
		if host, path, ok := cutPath(arg); host != want[0] || path != want[1] || ok != (path != "") {
			t.Errorf("cutPath(%q) = %q, %q, %v", arg, host, path, ok)
		}
	}
}

// A path of web's domain goes to api with `domain add host/path -s api`,
// shows on both services, and stops with `domain remove` of the path or of
// the domain, whose question names it.
func TestDomainPaths(t *testing.T) {
	setup(t)
	srv := newTestServer(t)
	appDir(t)
	t.Setenv(clientconfig.EnvURL, srv.url)
	t.Setenv(clientconfig.EnvToken, srv.tokens[apitypes.ScopeAdmin])
	exec(t, "project", "create", "shop")
	for _, svc := range []string{"web", "api"} {
		ok[apitypes.Release](t, "deploy", "-p", "shop", "-e", "production", "-s", svc)
	}
	domain := func(service string, args ...string) (int, string, string) {
		return exec(t, append(append([]string{"domain"}, args...), "-p", "shop", "-e", "production", "-s", service)...)
	}
	if code, _, stderr := domain("web", "add", "shop.example.com", "-d"); code != 0 {
		t.Fatalf("add the domain: exit %d\n%s", code, stderr)
	}

	code, stdout, stderr := domain("api", "add", "shop.example.com/api/*", "--strip-prefix")
	if code != 0 || !strings.Contains(stdout, "shop.example.com/api and everything under it → api; the rest of shop.example.com stays with web") {
		t.Fatalf("add the path: exit %d\nstdout %s\nstderr %s", code, stdout, stderr)
	}
	if code, _, stderr := domain("web", "add", "shop.example.com/api"); code != int(output.ExitConflict) || !strings.Contains(stderr, "--move") {
		t.Errorf("a taken path: exit %d, %s", code, stderr)
	}
	for _, args := range [][]string{{"add", "shop.example.com/docs", "--dns"}, {"add", "docs.example.com", "--strip-prefix"}} {
		if code, _, stderr := domain("api", args...); code != int(output.ExitUsage) {
			t.Errorf("%v: exit %d, %s", args, code, stderr)
		}
	}

	exec(t, "service", "create", "never", "-p", "shop", "-e", "production")
	if code, stdout, stderr := domain("never", "add", "shop.example.com/never"); code != 0 || strings.Contains(stdout+stderr, "is live") || !strings.Contains(stderr, "never isn't running") {
		t.Errorf("a path to a service that never ran: exit %d\n%s%s", code, stdout, stderr)
	}
	domain("never", "remove", "shop.example.com/never", "--yes")

	if _, stdout, _ := domain("web", "list"); !strings.Contains(stdout, "/api ") || !strings.Contains(stdout, "goes to api") {
		t.Errorf("web's list:\n%s", stdout)
	}
	if _, stdout, _ := domain("api", "list"); !strings.Contains(stdout, "shop.example.com/api") || !strings.Contains(stdout, "path of the domain of web") {
		t.Errorf("api's list:\n%s", stdout)
	}
	web := ok[[]apitypes.Domain](t, "domain", "list", "-p", "shop", "-e", "production", "-s", "web")
	if len(web) != 1 || len(web[0].Paths) != 1 || !web[0].Paths[0].StripPrefix {
		t.Fatalf("web's domains = %+v", web)
	}
	if got := withItsPaths(web, "Shop.example.com."); got != ", and so do its paths: /api (api)" {
		t.Errorf("withItsPaths = %q", got)
	}

	if code, _, stderr := domain("api", "remove", "shop.example.com/api", "--yes"); code != 0 {
		t.Fatalf("remove the path: exit %d\n%s", code, stderr)
	}
	if web := ok[[]apitypes.Domain](t, "domain", "list", "-p", "shop", "-e", "production", "-s", "web"); len(web) != 1 || len(web[0].Paths) != 0 {
		t.Errorf("after removing the path: %+v", web)
	}
}

// Adding a name at a private address ends at once with what it still
// needs, instead of waiting for a certificate that can't come.
func TestDomainAddAtHome(t *testing.T) {
	setup(t)
	srv := newTestServer(t)
	appDir(t)
	t.Setenv(clientconfig.EnvURL, srv.url)
	t.Setenv(clientconfig.EnvToken, srv.tokens[apitypes.ScopeAdmin])
	exec(t, "project", "create", "shop")
	ok[apitypes.Release](t, "deploy", "-p", "shop", "-e", "production", "-s", "web")
	srv.rt.SetDomainCheck(func(string) node.DomainCheck {
		return node.DomainCheck{ResolvedIPs: []string{"192.168.1.20"}, DNSOK: true, Private: true}
	})
	target := []string{"-p", "shop", "-e", "production", "-s", "web"}
	code, stdout, stderr := exec(t, append([]string{"domain", "add", "app.home.example.com"}, target...)...)
	if code != 0 || !strings.Contains(stdout, "It points at 192.168.1.20, this server on your network.") ||
		!strings.Contains(stderr, "No certificate, so https fails") || strings.Contains(stdout, "is live") {
		t.Fatalf("exit %d\nstdout %s\nstderr %s", code, stdout, stderr)
	}
	if _, stdout, _ := exec(t, append([]string{"status"}, target...)...); !strings.Contains(stdout, "app.home.example.com (needs a certificate, only on your network)") {
		t.Errorf("status: %s", stdout)
	}
}
