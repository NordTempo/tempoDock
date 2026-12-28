package cli

import (
	"context"
	"strings"
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/cli/output"
	"github.com/NordTempo/tempoDock/internal/clientconfig"
)

// `dock agent settings` and `dock agent set` from a `dock login`: the
// agent reads its person's setting and tightens it, but can't loosen it.
func TestAgentCommands(t *testing.T) {
	setup(t)
	srv := newTestServer(t)
	ctx := context.Background()
	if _, err := srv.core.CreateUser(ctx, sys, apitypes.CreateUserRequest{
		Email: "ada@example.com", Name: "Ada", Password: "a long enough password", Role: apitypes.ScopeDeploy,
	}); err != nil {
		t.Fatal(err)
	}
	res, err := srv.core.Login(ctx, "ada@example.com", "a long enough password", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := browserLogin(t, srv, func(c string) error { return srv.core.DecideCLILogin(ctx, res.Actor, c, "127.0.0.1", true) }); code != 0 {
		t.Fatal(stderr)
	}
	cur := ok[apitypes.AgentSettings](t, "agent", "settings")
	if len(cur.Settings) < 30 || cur.Settings[0].Level != "all" {
		t.Fatalf("settings = %+v", cur)
	}
	next := ok[apitypes.AgentSettings](t, "agent", "set", "deploy=view", "--kinds", "production", "--ask")
	for _, s := range next.Settings {
		if s.Area == "deploy" && s.Kind == "production" && (s.Level != "view" || !s.Ask) {
			t.Fatalf("deploy in production = %+v", s)
		}
	}
	if code, _, stderr := exec(t, "agent", "set", "deploy=edit", "--kinds", "production"); code == 0 || !strings.Contains(stderr, "Account page") {
		t.Fatalf("an agent loosening: exit %d %s", code, stderr)
	}
}

// `dock agent rules|rule` and `dock token bypass` as an admin: the CLI,
// which acts with a token, tightens the rules and ends an exemption;
// exempting a token is a person's, in the web UI.
func TestAgentRuleCommands(t *testing.T) {
	setup(t)
	srv := newTestServer(t)
	t.Setenv(clientconfig.EnvURL, srv.url)
	t.Setenv(clientconfig.EnvToken, srv.tokens[apitypes.ScopeAdmin])
	ok[apitypes.CreatedToken](t, "token", "create", "ci", "--scope", "deploy")
	next := ok[apitypes.AgentSettings](t, "agent", "rule", "deploy=operate", "--kinds", "production", "--ask")
	for _, s := range next.Settings {
		if s.Area == "deploy" && s.Kind == "production" && (s.Level != "operate" || !s.Ask) {
			t.Fatalf("deploy in production = %+v", s)
		}
	}
	if cur := ok[apitypes.AgentSettings](t, "agent", "rules"); len(cur.Settings) != len(next.Settings) {
		t.Fatalf("rules = %+v", cur)
	}
	// A mistyped area or kind is refused, not dropped.
	for _, args := range [][]string{{"dploy=off"}, {"deploy=off", "dploy=off"}, {"deploy=off", "--kinds", "prod"}} {
		if code, _, stderr := exec(t, append([]string{"agent", "rule"}, args...)...); code != int(output.ExitUsage) {
			t.Errorf("agent rule %v: exit %d %s", args, code, stderr)
		}
	}
	// Asking first is for changes inside an environment.
	if code, _, stderr := exec(t, "agent", "rule", "data=propose", "--kinds", "production", "--ask"); code == 0 || !strings.Contains(stderr, "can't ask first") {
		t.Fatalf("asking first for the Data panel: exit %d %s", code, stderr)
	}
	if code, _, stderr := exec(t, "token", "bypass", "ci", "on"); code == 0 || !strings.Contains(stderr, "web UI") {
		t.Fatalf("a token exempting a token: exit %d %s", code, stderr)
	}
	if _, err := srv.core.SetAgentRulesBypass(context.Background(), sys, "ci", true); err != nil {
		t.Fatal(err)
	}
	// The token list says so too (Settings › Agent rules shows it).
	for _, tk := range ok[[]apitypes.Token](t, "token", "list") {
		if tk.Name == "ci" && !tk.RulesBypass {
			t.Errorf("token list: ci = %+v", tk)
		}
	}
	if a := ok[apitypes.AgentAccess](t, "token", "bypass", "ci", "off"); a.RulesBypass {
		t.Fatalf("bypass off = %+v", a)
	}
}
