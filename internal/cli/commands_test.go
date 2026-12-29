package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/NordTempo/tempoDock/internal/api"
	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/cli/output"
	"github.com/NordTempo/tempoDock/internal/clientconfig"
	"github.com/NordTempo/tempoDock/internal/config"
	"github.com/NordTempo/tempoDock/internal/core"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/node/fake"
	"github.com/NordTempo/tempoDock/internal/secrets"
	"github.com/NordTempo/tempoDock/internal/store/storetest"
)

// testServer is the real API and core on the fake runtime.
type testServer struct {
	url    string
	rt     *fake.Runtime
	core   *core.Core
	tokens map[apitypes.Scope]string
	// platform is a platform token with the operator role (ADR 0080).
	platform string
}

// sys is the system actor in the test org, the first one created.
var sys = core.System.InOrg(1)

// Commands that wait for a backup, a snapshot or a server that stopped
// answering check every few milliseconds in tests, not every second or two.
func init() { backupPoll, finalReadPause = 5*time.Millisecond, 5*time.Millisecond }

func newTestServer(t *testing.T) *testServer {
	t.Helper()
	return newTestServerWith(t, nil)
}

// newTestServerWith is newTestServer with its core options changed by
// opts first (nil changes nothing).
func newTestServerWith(t *testing.T, opts func(*core.Options)) *testServer {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	st := storetest.Open(t, filepath.Join(dir, "dock.db"))
	box, _ := secrets.New(bytes.Repeat([]byte{1}, secrets.KeySize))
	cfg := config.Default()
	cfg.DataDir = dir
	cfg.BaseDomain = "apps.test"
	cfg.PublicIP = "203.0.113.10"
	// The analytics store's binary: a test build has no release to
	// download it from.
	cfg.Analytics.StoreBinary = filepath.Join(dir, "dock-analytics")
	if err := os.WriteFile(cfg.Analytics.StoreBinary, []byte("store"), 0o755); err != nil {
		t.Fatal(err)
	}
	rt := fake.New()
	o := core.Options{Config: cfg, Store: st, Secrets: box, Runtime: rt, Logger: slog.New(slog.DiscardHandler), CutoverDrain: time.Nanosecond, PasswordCost: bcrypt.MinCost}
	if opts != nil {
		opts(&o)
	}
	c, err := core.New(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Start(ctx); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(api.New(c, api.Options{MaxUploadBytes: 1 << 20, Logger: slog.New(slog.DiscardHandler)}))
	t.Cleanup(func() {
		srv.Close()
		c.Close()
		_ = st.Close()
	})
	ts := &testServer{url: srv.URL, rt: rt, core: c, tokens: map[apitypes.Scope]string{}}
	// A platform token with the operator role (ADR 0080), for tests of
	// the platform's own credentials.
	pt, err := c.CreatePlatformToken(ctx, sys, apitypes.CreatePlatformTokenRequest{Name: "platform", Role: apitypes.PlatformOperator})
	if err != nil {
		t.Fatal(err)
	}
	ts.platform = pt.Secret
	// The admin token is the install's, bootstrap's: a legacy token that
	// is both the org's and the platform's, as installs start with.
	b, _, err := c.Bootstrap(ctx, "admin@example.com")
	if err != nil {
		t.Fatal(err)
	}
	ts.tokens[apitypes.ScopeAdmin] = b.Token
	for _, scope := range []apitypes.Scope{apitypes.ScopeRead, apitypes.ScopeDeploy} {
		tok, err := c.CreateToken(ctx, sys, apitypes.CreateTokenRequest{Name: string(scope), Scope: scope})
		if err != nil {
			t.Fatal(err)
		}
		ts.tokens[scope] = tok.Secret
	}
	return ts
}

// ok runs a command that must succeed and decodes its --json output.
func ok[T any](t *testing.T, args ...string) T {
	t.Helper()
	code, stdout, stderr := exec(t, append(args, "--json")...)
	if code != 0 {
		t.Fatalf("%v: exit %d\n%s", args, code, stderr)
	}
	var v T
	if err := json.Unmarshal([]byte(stdout), &v); err != nil {
		t.Fatalf("%v: stdout is not one JSON value: %v\n%s", args, err, stdout)
	}
	return v
}

// appDir writes a small app to deploy and makes it the working directory.
func appDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range map[string]string{
		"Dockerfile":    "FROM scratch\n",
		"index.html":    "hello\n",
		"secret.env":    "TOKEN=x\n",
		".dockerignore": "secret.env\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(dir)
	return dir
}

func TestDeployFlow(t *testing.T) {
	setup(t)
	srv := newTestServer(t)
	appDir(t)

	code, stdout, stderr := execStdin(t, srv.tokens[apitypes.ScopeAdmin]+"\n", "login", srv.url, "--token-stdin", "--json")
	var login loginView
	_ = json.Unmarshal([]byte(stdout), &login)
	if code != 0 || login.Me.Scope != apitypes.ScopeAdmin || login.Context != "127.0.0.1" {
		t.Fatalf("login = %d %+v\n%s", code, login, stderr)
	}
	ok[apitypes.Project](t, "project", "create", "shop")

	// The first deploy names the service, which creates it.
	code, stdout, stderr = exec(t, "deploy", "-p", "shop", "-e", "production", "-s", "web")
	if code != 0 || !strings.Contains(stderr, "Uploading ") || !strings.Contains(stderr, "Uploaded ") {
		t.Fatalf("deploy: exit %d\n%s%s", code, stdout, stderr)
	}
	// The project's only environment needs no -e.
	rel := ok[apitypes.Release](t, "release", "show", "1", "-p", "shop", "-s", "web")
	if rel.Number != 1 || rel.Status != apitypes.ReleaseActive || rel.Source != apitypes.SourceUpload || len(rel.Events) == 0 {
		t.Fatalf("deploy = %+v", rel)
	}

	// Link (the project's only environment is picked without asking), then
	// commands need no flags.
	link := ok[linkView](t, "link", "-p", "shop", "-s", "web")
	if link.Environment.Name != "production" || link.Service.Name != "web" {
		t.Fatalf("link = %+v", link)
	}
	st := ok[apitypes.ServiceOverview](t, "status")
	if st.ActiveRelease == nil || st.ActiveRelease.Number != 1 || st.Service.Status.State != apitypes.ServiceRunning {
		t.Fatalf("status = %+v", st)
	}

	// Variables are staged, then applied with a config release.
	staged := ok[apitypes.ChangeResult](t, "env", "set", "GREETING=hello world", "LEVEL=debug")
	if staged.Pending.Count != 2 || staged.Applied != nil {
		t.Fatalf("env set = %+v", staged)
	}
	applied := ok[apitypes.AppliedChanges](t, "apply")
	if len(applied.Releases) != 1 || applied.Releases[0].Status != apitypes.ReleaseActive || applied.Releases[0].Source != apitypes.SourceConfig {
		t.Fatalf("apply = %+v", applied)
	}
	if keys := applied.Releases[0].Config.VariableKeys; !strings.Contains(strings.Join(keys, " "), "GREETING") {
		t.Errorf("release 2 variables = %v", keys)
	}

	// Rollback defaults to the release that served before the active one.
	back := ok[apitypes.Release](t, "rollback")
	if back.Number != 3 || back.FromRelease != 1 || back.Status != apitypes.ReleaseActive {
		t.Fatalf("rollback = %+v", back)
	}
	if rels := ok[[]apitypes.Release](t, "releases"); len(rels) != 3 || rels[0].Status != apitypes.ReleaseActive {
		t.Fatalf("releases = %+v", rels)
	}

	// Adding a domain prints the record to create and waits until it's live.
	code, stdout, stderr = exec(t, "domain", "add", "shop.example.com")
	if code != 0 || !strings.Contains(stdout, "Point DNS:  A  shop.example.com  →  203.0.113.10") || !strings.Contains(stdout, "https://shop.example.com is live.") {
		t.Fatalf("domain add = %d\n%s\n%s", code, stdout, stderr)
	}

	// An uptime check on that domain shows in `dock uptime list` and in
	// `dock status`; one elsewhere is refused.
	chk := ok[apitypes.UptimeCheck](t, "uptime", "add", "https://shop.example.com/health", "--status", "2xx", "--interval", "2m")
	if chk.URL != "https://shop.example.com/health" || chk.ExpectStatus != "2xx" || chk.IntervalSeconds != 120 || chk.TimeoutSeconds != 10 {
		t.Fatalf("uptime add = %+v", chk)
	}
	if code, _, stderr := exec(t, "uptime", "add", "https://elsewhere.example.com/"); code != int(output.ExitUsage) || !strings.Contains(stderr, "not a domain of service") {
		t.Fatalf("uptime add elsewhere: exit %d\n%s", code, stderr)
	}
	if checks := ok[[]apitypes.UptimeCheck](t, "uptime", "list"); len(checks) != 1 || checks[0].ID != chk.ID || len(checks[0].Series) != 48 {
		t.Fatalf("uptime list = %+v", checks)
	}
	if st := ok[apitypes.ServiceOverview](t, "status"); st.Uptime == nil || st.Uptime.Checks != 1 {
		t.Fatalf("status uptime = %+v", st.Uptime)
	}
	if code, stdout, _ := exec(t, "status", "--all"); code != 0 || !strings.Contains(stdout, "UPTIME") || !strings.Contains(stdout, "unknown") {
		t.Fatalf("status --all = %d\n%s", code, stdout)
	}
	if code, stdout, _ := exec(t, "uptime", "remove", strconv.FormatInt(chk.ID, 10)); code != 0 || !strings.Contains(stdout, "Removed uptime check") {
		t.Fatalf("uptime remove = %d\n%s", code, stdout)
	}

	// Traffic before anyone visited, and a range the API doesn't know.
	if tr := ok[apitypes.ServiceTraffic](t, "traffic", "--range", "7d"); tr.Range != apitypes.TrafficRange7d || tr.ResolutionSeconds != 3600 || tr.Totals.Requests != 0 {
		t.Fatalf("traffic = %+v", tr)
	}
	if code, stdout, _ := exec(t, "traffic"); code != 0 || !strings.Contains(stdout, "served no requests in the last 24h") {
		t.Fatalf("traffic = %d\n%s", code, stdout)
	}
	if code, _, _ := exec(t, "traffic", "--range", "1y"); code != int(output.ExitUsage) {
		t.Errorf("traffic --range 1y: exit %d, want %d", code, output.ExitUsage)
	}
	if code, stdout, _ := exec(t, "outgoing"); code != 0 || !strings.Contains(stdout, "Tracing is off") {
		t.Fatalf("outgoing = %d\n%s", code, stdout)
	}

	// Protect the service with a password from stdin, then open it again.
	code, stdout, stderr = execStdin(t, "correct horse battery\n", "access", "password", "--username", "team", "--password-stdin", "--json")
	var acc apitypes.Access
	_ = json.Unmarshal([]byte(stdout), &acc)
	if code != 0 || acc.Mode != apitypes.AccessPassword || acc.Username != "team" {
		t.Fatalf("access password = %d %+v\n%s", code, acc, stderr)
	}
	if a := ok[apitypes.Access](t, "access"); a.Mode != apitypes.AccessPassword || a.UpdatedBy == "" {
		t.Fatalf("access = %+v", a)
	}
	if a := ok[apitypes.Access](t, "access", "public"); a.Mode != apitypes.AccessPublic {
		t.Fatalf("access public = %+v", a)
	}
}

// execStdin is exec with stdin (still not a terminal).
func execStdin(t *testing.T, stdin string, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := run(context.Background(), args, &output.IO{In: strings.NewReader(stdin), Out: &out, Err: &errOut})
	return code, out.String(), errOut.String()
}

// Tokens stay out of argv when possible and never reach another server.
func TestLoginTokenHandling(t *testing.T) {
	setup(t)
	srv := newTestServer(t)
	admin := srv.tokens[apitypes.ScopeAdmin]
	tests := []struct {
		name, stdin string
		args        []string
		exit        output.ExitCode
		stderr      string
	}{
		{"no token and no terminal", "", []string{"login", srv.url}, output.ExitUsage, "--token-stdin"},
		{"both token flags", admin, []string{"login", srv.url, "--token", admin, "--token-stdin"}, output.ExitUsage, "not both"},
		{"empty stdin", "\n", []string{"login", srv.url, "--token-stdin"}, output.ExitUsage, "exactly one token"},
		{"wrong token", "dock_wrong", []string{"login", srv.url, "--token-stdin"}, output.ExitAuth, "Check the token"},
		{"token on the command line still works", "", []string{"login", srv.url, "--token", admin}, output.ExitOK, ""},
	}
	for _, tt := range tests {
		code, _, stderr := execStdin(t, tt.stdin, tt.args...)
		if code != int(tt.exit) || !strings.Contains(stderr, tt.stderr) {
			t.Errorf("%s: exit %d, stderr %q; want exit %d mentioning %q", tt.name, code, stderr, tt.exit, tt.stderr)
		}
	}

	// DOCK_TOKEN is only ever sent to DOCK_URL, never to a context's server.
	t.Setenv(clientconfig.EnvToken, srv.tokens[apitypes.ScopeRead])
	if code, _, stderr := exec(t, "whoami"); code != int(output.ExitUsage) || !strings.Contains(stderr, clientconfig.EnvURL) {
		t.Errorf("DOCK_TOKEN without DOCK_URL: %d %q", code, stderr)
	}
	t.Setenv(clientconfig.EnvURL, srv.url)
	if me := ok[apitypes.Me](t, "whoami"); me.Scope != apitypes.ScopeRead {
		t.Errorf("DOCK_URL with DOCK_TOKEN: %+v", me)
	}
}

// `dock me password` needs both passwords, and a token that acts for a
// user (from a browser login).
func TestMePassword(t *testing.T) {
	setup(t)
	srv := newTestServer(t)
	t.Setenv(clientconfig.EnvURL, srv.url)
	t.Setenv(clientconfig.EnvToken, srv.tokens[apitypes.ScopeAdmin])
	tests := []struct {
		name, stdin string
		args        []string
		exit        output.ExitCode
		stderr      string
	}{
		{"no terminal", "", []string{"me", "password"}, output.ExitUsage, "--password-stdin"},
		{"one line", "old password here\n", []string{"me", "password", "--password-stdin"}, output.ExitUsage, "two lines"},
		{"API token", "old password here\na new long password\n", []string{"me", "password", "--password-stdin"}, output.ExitUsage, "API tokens"},
	}
	for _, tt := range tests {
		code, _, stderr := execStdin(t, tt.stdin, tt.args...)
		if code != int(tt.exit) || !strings.Contains(stderr, tt.stderr) {
			t.Errorf("%s: exit %d, stderr %q; want exit %d mentioning %q", tt.name, code, stderr, tt.exit, tt.stderr)
		}
	}
}

func TestDeployFailureExitCodes(t *testing.T) {
	setup(t)
	srv := newTestServer(t)
	appDir(t)
	t.Setenv(clientconfig.EnvURL, srv.url)
	t.Setenv(clientconfig.EnvToken, srv.tokens[apitypes.ScopeDeploy])
	exec(t, "project", "create", "shop")
	ok[apitypes.Release](t, "deploy", "-p", "shop", "-e", "production", "-s", "web")

	srv.rt.FailHealthCheck(func(node.ContainerSpec) error { return errors.New("connection refused") })
	code, stdout, stderr := exec(t, "deploy", "-p", "shop", "-e", "production", "-s", "web", "--json")
	var failed apitypes.Release
	_ = json.Unmarshal([]byte(stdout), &failed)
	var e struct {
		Error struct{ Code, Message, Hint string }
	}
	_ = json.Unmarshal([]byte(stderr), &e)
	if code != int(output.ExitDeployFailed) || failed.Status != apitypes.ReleaseFailed || e.Error.Code != "health_check_failed" ||
		!strings.Contains(e.Error.Hint, "Release 1 is still serving") || !strings.Contains(e.Error.Hint, "dock diagnose -r 2") {
		t.Fatalf("health check failure: exit %d\nstdout %s\nstderr %s", code, stdout, stderr)
	}

	// Followed in a terminal, the reason is printed once, by the live
	// progress; the error after it doesn't repeat it.
	code, _, stderr = exec(t, "deploy", "-p", "shop", "-e", "production", "-s", "web")
	if code != int(output.ExitDeployFailed) || strings.Count(stderr, "connection refused") != 1 || !strings.Contains(stderr, "release 3 of web failed\n") {
		t.Fatalf("followed failure: exit %d\n%s", code, stderr)
	}

	srv.rt.FailHealthCheck(nil)
	srv.rt.FailBuild(errors.New("npm ERR! missing script: build"))
	code, _, stderr = exec(t, "deploy", "-p", "shop", "-e", "production", "-s", "web")
	if code != int(output.ExitDeployFailed) || !strings.Contains(stderr, "npm ERR!") || !strings.Contains(stderr, "dock logs --build --release 4") {
		t.Fatalf("build failure: exit %d\n%s", code, stderr)
	}
}

// An image reference that isn't one is a usage error (exit 2) that says
// what one looks like, and no release is made for it.
func TestDeployRefusesInvalidImage(t *testing.T) {
	setup(t)
	srv := newTestServer(t)
	t.Setenv(clientconfig.EnvURL, srv.url)
	t.Setenv(clientconfig.EnvToken, srv.tokens[apitypes.ScopeDeploy])
	exec(t, "project", "create", "shop")
	ok[apitypes.Release](t, "deploy", "-p", "shop", "-e", "production", "-s", "web", "--image", "web:1")
	code, _, stderr := exec(t, "deploy", "-p", "shop", "-e", "production", "-s", "web", "--image", "bad image!!")
	if code != int(output.ExitUsage) || !strings.Contains(stderr, "not a valid image reference") || !strings.Contains(stderr, "nginx:1.27") {
		t.Fatalf("invalid image: exit %d\n%s", code, stderr)
	}
	ref := core.ServiceRef{Project: "shop", Environment: "production", Service: "web"}
	if rels, err := srv.core.ListReleases(context.Background(), sys, ref, 5); err != nil || len(rels) != 1 {
		t.Fatalf("releases after the refused deploy: %v %+v", err, rels)
	}
}

// --json-file keeps a deploy's progress on stderr and writes its result
// to the file, a failed one followed by the error; a path it can't write
// stops the command before anything is deployed.
func TestJSONFile(t *testing.T) {
	setup(t)
	srv := newTestServer(t)
	appDir(t)
	t.Setenv(clientconfig.EnvURL, srv.url)
	t.Setenv(clientconfig.EnvToken, srv.tokens[apitypes.ScopeDeploy])
	exec(t, "project", "create", "shop")
	file := filepath.Join(t.TempDir(), "release.json")
	// A release's error is a string, the error object's an object.
	type line struct {
		Number int64
		Status apitypes.ReleaseStatus
		Error  json.RawMessage
	}
	read := func() []line {
		t.Helper()
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var lines []line
		for l := range strings.Lines(string(b)) {
			var v line
			if err := json.Unmarshal([]byte(l), &v); err != nil {
				t.Fatalf("--json-file line %q: %v", l, err)
			}
			lines = append(lines, v)
		}
		return lines
	}

	code, stdout, stderr := exec(t, "deploy", "-p", "shop", "-e", "production", "-s", "web", "--json-file", file)
	if l := read(); code != 0 || len(l) != 1 || l[0].Number != 1 || l[0].Status != apitypes.ReleaseActive ||
		!strings.Contains(stderr, "Uploading ") || strings.HasPrefix(stdout, "{") {
		t.Fatalf("deploy: exit %d %+v\nstdout %s\nstderr %s", code, l, stdout, stderr)
	}

	srv.rt.FailHealthCheck(func(node.ContainerSpec) error { return errors.New("connection refused") })
	code, _, stderr = exec(t, "deploy", "-p", "shop", "-e", "production", "-s", "web", "--json-file", file)
	if l := read(); code != int(output.ExitDeployFailed) || len(l) != 2 || l[0].Number != 2 || l[0].Status != apitypes.ReleaseFailed ||
		!strings.Contains(string(l[1].Error), `"code":"health_check_failed"`) || !strings.Contains(string(l[1].Error), "connection refused") ||
		!strings.Contains(stderr, "connection refused") {
		t.Fatalf("failed deploy: exit %d %+v\n%s", code, l, stderr)
	}

	code, _, _ = exec(t, "deploy", "-p", "shop", "-e", "production", "-s", "web", "--json-file", filepath.Join(file, "nope"))
	if rels := ok[[]apitypes.Release](t, "releases", "-p", "shop", "-e", "production", "-s", "web"); code != int(output.ExitUsage) || len(rels) != 2 {
		t.Fatalf("unwritable --json-file: exit %d, %d releases", code, len(rels))
	}
}

// `dock release cancel` stops the deploying release (ADR 0086); following
// a canceled release exits deploy_canceled, not deploy_failed.
func TestReleaseCancel(t *testing.T) {
	setup(t)
	srv := newTestServer(t)
	appDir(t)
	t.Setenv(clientconfig.EnvURL, srv.url)
	t.Setenv(clientconfig.EnvToken, srv.tokens[apitypes.ScopeDeploy])
	exec(t, "project", "create", "shop")
	web := []string{"-p", "shop", "-e", "production", "-s", "web"}
	ok[apitypes.Release](t, append([]string{"deploy"}, web...)...)
	if code, _, stderr := exec(t, append([]string{"release", "cancel"}, web...)...); code != int(output.ExitConflict) || !strings.Contains(stderr, "no deploy of shop/production/web is running") {
		t.Fatalf("cancel with nothing deploying: exit %d\n%s", code, stderr)
	}

	release := srv.rt.HoldHealthChecks()
	defer release()
	ok[apitypes.Release](t, append([]string{"deploy", "-d"}, web...)...)
	if r := ok[apitypes.Release](t, append([]string{"release", "cancel"}, web...)...); r.Number != 2 || r.Status != apitypes.ReleaseCanceled {
		t.Fatalf("cancel = %+v", r)
	}
	code, _, stderr := exec(t, append([]string{"release", "wait", "2"}, web...)...)
	if code != int(output.ExitCanceled) || !strings.Contains(stderr, "release 2 of web was canceled by deploy") || !strings.Contains(stderr, "Release 1 is still serving") {
		t.Fatalf("wait for a canceled release: exit %d\n%s", code, stderr)
	}
}

// Stop asks first, shows who stopped the service, and start follows its
// release: a failed one exits deploy_failed and leaves the service stopped.
func TestServiceStopStart(t *testing.T) {
	setup(t)
	srv := newTestServer(t)
	appDir(t)
	t.Setenv(clientconfig.EnvURL, srv.url)
	t.Setenv(clientconfig.EnvToken, srv.tokens[apitypes.ScopeDeploy])
	exec(t, "project", "create", "shop")
	ok[apitypes.Release](t, "deploy", "-p", "shop", "-e", "production", "-s", "web")
	web := []string{"web", "-p", "shop", "-e", "production"}

	if code, _, stderr := exec(t, append([]string{"service", "start"}, web...)...); code != int(output.ExitConflict) || !strings.Contains(stderr, "isn't stopped") {
		t.Fatalf("start a running service: %d %q", code, stderr)
	}
	if code, _, stderr := exec(t, append([]string{"service", "stop"}, web...)...); code != int(output.ExitUsage) || !strings.Contains(stderr, "--yes") {
		t.Fatalf("stop without --yes: %d %q", code, stderr)
	}
	svc := ok[apitypes.Service](t, append([]string{"service", "stop", "--yes"}, web...)...)
	if svc.StoppedAt == nil || svc.StoppedBy != "deploy" || svc.Status.State != apitypes.ServiceStopped {
		t.Fatalf("stop = %+v", svc)
	}
	if code, stdout, _ := exec(t, append([]string{"status", "-s"}, web...)...); code != 0 || !strings.Contains(stdout, "by deploy (start it with `dock service start -p shop -e production -s web`)") {
		t.Fatalf("status of a stopped service = %d\n%s", code, stdout)
	}

	srv.rt.FailHealthCheck(func(node.ContainerSpec) error { return errors.New("connection refused") })
	code, _, stderr := exec(t, append([]string{"service", "start"}, web...)...)
	if code != int(output.ExitDeployFailed) || !strings.Contains(stderr, "still stopped") {
		t.Fatalf("failed start: exit %d\n%s", code, stderr)
	}
	srv.rt.FailHealthCheck(nil)
	rel := ok[apitypes.Release](t, append([]string{"service", "start"}, web...)...)
	if rel.Status != apitypes.ReleaseActive || rel.Source != apitypes.SourceRestart || rel.FromRelease != 1 {
		t.Fatalf("start = %+v", rel)
	}
	if svc := ok[apitypes.Service](t, append([]string{"service", "show"}, web...)...); svc.StoppedAt != nil || svc.Status.State != apitypes.ServiceRunning {
		t.Fatalf("started service = %+v", svc)
	}
}

func TestCommandErrors(t *testing.T) {
	setup(t)
	srv := newTestServer(t)
	appDir(t)
	t.Setenv(clientconfig.EnvURL, srv.url)
	t.Setenv(clientconfig.EnvToken, srv.tokens[apitypes.ScopeAdmin])
	exec(t, "project", "create", "shop")
	exec(t, "environment", "create", "staging", "-p", "shop")

	tests := []struct {
		name   string
		token  apitypes.Scope
		args   []string
		exit   output.ExitCode
		stderr string
	}{
		{"read token can't deploy", apitypes.ScopeRead, []string{"deploy", "-p", "shop", "-e", "production", "-s", "web"}, output.ExitAuth, "requires deploy"},
		{"unknown service", apitypes.ScopeAdmin, []string{"status", "-p", "shop", "-e", "production", "-s", "nope"}, output.ExitNotFound, `service "nope" not found`},
		{"nothing linked", apitypes.ScopeAdmin, []string{"deploy"}, output.ExitUsage, "--project"},
		{"no environment", apitypes.ScopeAdmin, []string{"logs", "-p", "shop"}, output.ExitUsage, "--environment"},
		{"several environments, no prompt", apitypes.ScopeAdmin, []string{"link", "-p", "shop"}, output.ExitUsage, "--environment"},
		{"bad KEY=value", apitypes.ScopeAdmin, []string{"env", "set", "NOVALUE", "-p", "shop", "-e", "production", "--shared"}, output.ExitUsage, "KEY=value"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(clientconfig.EnvToken, srv.tokens[tt.token])
			code, _, stderr := exec(t, tt.args...)
			if code != int(tt.exit) || !strings.Contains(stderr, tt.stderr) {
				t.Errorf("exit %d, stderr %q; want exit %d mentioning %q", code, stderr, tt.exit, tt.stderr)
			}
		})
	}

	// Destructive commands ask first, and can't without a terminal.
	exec(t, "env", "set", "A=1", "--shared", "-p", "shop", "-e", "production")
	if code, _, stderr := exec(t, "discard", "-p", "shop", "-e", "production"); code != int(output.ExitUsage) || !strings.Contains(stderr, "--yes") {
		t.Errorf("discard without --yes: %d %q", code, stderr)
	}
}

// On a terminal, link picks what the flags leave out from numbered lists.
func TestLinkPicksOnTerminal(t *testing.T) {
	setup(t)
	srv := newTestServer(t)
	dir := appDir(t)
	t.Setenv(clientconfig.EnvURL, srv.url)
	t.Setenv(clientconfig.EnvToken, srv.tokens[apitypes.ScopeAdmin])
	exec(t, "project", "create", "shop")
	exec(t, "environment", "create", "staging", "-p", "shop")
	exec(t, "service", "create", "api", "-p", "shop", "-e", "staging")

	var out, errOut bytes.Buffer
	answers := strings.NewReader("1\nstaging\n1\n") // project shop, environment by name, service api
	code := run(context.Background(), []string{"link"}, &output.IO{In: answers, Out: &out, Err: &errOut, Interactive: true})
	if code != 0 || !strings.Contains(out.String(), "shop / staging / api") {
		t.Fatalf("link = %d\n%s\n%s", code, out.String(), errOut.String())
	}
	path, _ := clientconfig.DefaultPath()
	cfg, _ := clientconfig.Load(path)
	if _, l, ok := cfg.FindLink(dir); !ok || l.Service.Name != "api" || l.Environment.ID == "" {
		t.Errorf("stored link = %+v", l)
	}
}

func TestParseDotenv(t *testing.T) {
	got, _, err := parseDotenv(strings.Join([]string{
		"# comment", "",
		"A=1",
		"export B = two words # note",
		`C="line\nbreak # kept"`,
		"D='${{shared.X}}'",
		"E=",
		`F="abc" # note`,
		`G="a #b" # it's a "note"`,
		"H='abc'\t# note",
		`I="say \"hi\" for \$5 in C:\\new"`,
		`KEY="-----BEGIN KEY-----`, "abcd==", "", `-----END KEY-----"`,
		"J='{", `  "a": 1`, "}'",
		`K=""`,
		"L=it's",
		"M=\u00a0'x' ",
	}, "\r\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"A": "1", "B": "two words", "C": "line\nbreak # kept", "D": "${{shared.X}}", "E": "",
		"F": "abc", "G": "a #b", "H": "abc", "I": `say "hi" for $5 in C:\new`,
		"KEY": "-----BEGIN KEY-----\nabcd==\n\n-----END KEY-----",
		"J":   "{\n  \"a\": 1\n}", "K": "", "L": "it's", "M": "x",
	}
	if !maps.Equal(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	for text, line := range map[string]int{
		"A=1\nNOEQUALS":           2,
		"A=1\n=x":                 2,
		"A=1\nB=\"open\nC=3":      2,
		"A='x\ny'\nB=\"a\"b\nC=1": 3,
	} {
		if _, n, err := parseDotenv(text); err == nil || n != line {
			t.Errorf("%q: line %d, err %v, want an error on line %d", text, n, err, line)
		}
	}
}
