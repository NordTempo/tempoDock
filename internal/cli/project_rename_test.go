package cli

import (
	"strings"
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/cli/output"
	"github.com/NordTempo/tempoDock/internal/clientconfig"
)

// Linked directories follow the original identity even when its old name is reused.
func TestProjectRenameLinkedDirectory(t *testing.T) {
	setup(t)
	srv := newTestServer(t)
	appDir(t)
	t.Setenv(clientconfig.EnvURL, srv.url)
	t.Setenv(clientconfig.EnvToken, srv.tokens[apitypes.ScopeAdmin])
	before := ok[apitypes.Project](t, "project", "create", "shop")
	ok[apitypes.Service](t, "service", "create", "web", "-p", "shop", "-e", "production", "--image", "app:1")
	ok[linkView](t, "link", "-p", "shop", "-s", "web")
	renamed := ok[apitypes.Project](t, "project", "rename", "shop", "storefront")
	if renamed.ID != before.ID || renamed.Name != "storefront" {
		t.Fatalf("renamed: %+v", renamed)
	}
	ok[apitypes.Project](t, "project", "create", "shop")
	got := ok[apitypes.ServiceOverview](t, "status")
	if got.Service.Project != "storefront" {
		t.Fatalf("linked status followed old name: %+v", got)
	}
	relinked := ok[linkView](t, "link", "-s", "web")
	if relinked.Project.Name != "storefront" || relinked.Project.ID != itoa(before.ID) {
		t.Fatalf("relinked: %+v", relinked)
	}
	code, stdout, stderr := exec(t, "project", "rename", "storefront", "next")
	if code != 0 || !strings.Contains(stdout, "Renamed project storefront to next") {
		t.Fatalf("human output: %d %s", code, stderr)
	}
}

// A linked directory follows its service through a rename, also once another
// service has the old name, and names no other service when its own is gone.
func TestServiceRenameLinkedDirectory(t *testing.T) {
	setup(t)
	srv := newTestServer(t)
	appDir(t)
	t.Setenv(clientconfig.EnvURL, srv.url)
	t.Setenv(clientconfig.EnvToken, srv.tokens[apitypes.ScopeAdmin])
	ok[apitypes.Project](t, "project", "create", "shop")
	ok[apitypes.OrgEnvironment](t, "org", "environment", "set", "staging", "--any-server")
	ok[apitypes.Environment](t, "environment", "create", "staging", "-p", "shop")
	for _, env := range []string{"production", "staging"} {
		ok[apitypes.Service](t, "service", "create", "web", "-p", "shop", "-e", env, "--image", "app:1")
	}
	link := ok[linkView](t, "link", "-p", "shop", "-e", "production", "-s", "web")
	ok[apitypes.RenameServiceResult](t, "service", "rename", "web", "storefront", "-p", "shop", "-e", "production")
	ok[apitypes.Service](t, "service", "create", "web", "-p", "shop", "-e", "production", "--image", "other:1")

	if got := ok[apitypes.ServiceOverview](t, "status"); itoa(got.Service.ID) != link.Service.ID || got.Service.Name != "storefront" {
		t.Errorf("status of the linked service: %+v", got.Service)
	}
	if got := ok[apitypes.Release](t, "deploy", "--image", "app:2", "--detach"); got.Service != "storefront" {
		t.Errorf("deployed %s", got.Service)
	}
	if got := ok[apitypes.ServiceOverview](t, "status", "-e", "staging"); got.Service.Name != "web" || got.Service.Environment != "staging" {
		t.Errorf("status in another environment: %+v", got.Service)
	}

	// Linked to one that isn't there.
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	gone := link.Link
	gone.Service.ID = "999"
	if err := cfg.SetLink(link.Path, gone); err != nil {
		t.Fatal(err)
	}
	if err := cfg.save(); err != nil {
		t.Fatal(err)
	}
	code, _, stderr := exec(t, "deploy", "--image", "app:2", "--detach")
	if code != int(output.ExitNotFound) || !strings.Contains(stderr, "the linked service web is no longer in shop/production") {
		t.Errorf("deploy to a linked service that is gone: %d %s", code, stderr)
	}
	ok[[]apitypes.Service](t, "service", "list")
}

// environment rename keeps the environment and its kind under the new name.
func TestEnvironmentRename(t *testing.T) {
	setup(t)
	srv := newTestServer(t)
	t.Setenv(clientconfig.EnvURL, srv.url)
	t.Setenv(clientconfig.EnvToken, srv.tokens[apitypes.ScopeAdmin])
	ok[apitypes.Project](t, "project", "create", "shop")
	for _, name := range []string{"prod", "live"} {
		ok[apitypes.OrgEnvironment](t, "org", "environment", "set", name, "--any-server")
	}
	before := ok[apitypes.Environment](t, "environment", "create", "prod", "-p", "shop", "--kind", "production")
	if code, _, stderr := exec(t, "environment", "rename", "prod", "production", "-p", "shop"); code == 0 || !strings.Contains(stderr, "already exists") {
		t.Fatalf("taken name: %d %s", code, stderr)
	}
	got := ok[apitypes.Environment](t, "environment", "rename", "prod", "live", "-p", "shop")
	if got.ID != before.ID || got.Name != "live" || got.Kind != apitypes.KindProduction {
		t.Fatalf("renamed: %+v", got)
	}
}
