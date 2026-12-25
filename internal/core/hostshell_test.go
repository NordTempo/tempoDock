package core

import (
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/node"
)

// shellServer turns root shells on for the local server and returns its
// name.
func (h *harness) shellServer() string {
	h.t.Helper()
	name := h.c.localName()
	if _, err := h.c.UpdateServer(h.ctx, testSystem, name, apitypes.UpdateServerRequest{Shell: new(true)}); err != nil {
		h.t.Fatal(err)
	}
	return name
}

// operatorSession signs ada in with her password and makes her an
// operator: a person at the console.
func operatorSession(t *testing.T, h *harness) signedIn {
	t.Helper()
	s := adaSession(t, h)
	h.exec(`UPDATE users SET platform_role = 'operator' WHERE id = ?`, s.a.UserID)
	return session(t, h, s.secret)
}

// A root shell is opened by a person holding servers.shell: an operator
// in the console (confirmed recently) or with a platform login. Never a
// platform token an operator made, an org token, a platform viewer or
// the system. Each session is audited with how it was signed in.
func TestHostShellWho(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	srv := h.shellServer()
	console := operatorSession(t, h)
	sh, err := h.c.OpenHostShell(h.ctx, console.a, srv)
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if end := sh.Wait(h.ctx, &node.JobStream{Stdout: &out}); end.ExitCode == nil || *end.ExitCode != 0 || out.String() != "root shell\n" {
		t.Fatalf("console shell = %+v %q", end, out.String())
	}
	if _, err := h.c.OpenHostShell(h.ctx, age(t, h, console).a, srv); CodeOf(err) != apitypes.CodeReauthRequired {
		t.Fatalf("a sign-in not confirmed recently: %v", err)
	}
	login := h.auth(h.loginToken(console.a, true))
	if sh, err := h.c.OpenHostShell(h.ctx, login, srv); err != nil {
		t.Fatalf("a platform login: %v", err)
	} else {
		sh.Abandon()
	}

	made, err := h.c.CreatePlatformToken(h.ctx, testSystem, apitypes.CreatePlatformTokenRequest{Name: "ops", Role: apitypes.PlatformOperator})
	if err != nil {
		t.Fatal(err)
	}
	viewer := h.member("vic@example.com", nil)
	h.exec(`UPDATE users SET platform_role = 'viewer' WHERE id = ?`, viewer.UserID)
	for what, a := range map[string]Actor{
		"an operator-made platform token": h.auth(made.Secret),
		"an org admin token":              h.token(testSystem, apitypes.CreateTokenRequest{Name: "ops", Scope: apitypes.ScopeAdmin}),
		"a platform viewer's login":       h.auth(h.loginToken(viewer, true)),
		"the system":                      testSystem,
	} {
		if _, err := h.c.OpenHostShell(h.ctx, a, srv); CodeOf(err) != apitypes.CodeForbidden {
			t.Errorf("%s: %v", what, err)
		}
	}
	evs := h.platformAudit("server.shell")
	if len(evs) != 2 || !strings.HasSuffix(evs[0].Summary, "with `dock login --platform`") || !strings.HasSuffix(evs[1].Summary, srv+" from the console") {
		t.Fatalf("audit = %+v", evs)
	}
}

// A server's shell is off until turned on, and turning it off ends the
// shells open there.
func TestHostShellSwitch(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	console := operatorSession(t, h)
	if _, err := h.c.OpenHostShell(h.ctx, console.a, h.c.localName()); CodeOf(err) != apitypes.CodeConflict {
		t.Fatalf("with the shell off: %v", err)
	}
	srv := h.shellServer()
	sh, err := h.c.OpenHostShell(h.ctx, console.a, srv)
	if err != nil {
		t.Fatal(err)
	}
	in, _ := io.Pipe() // never closed: the shell waits for input
	ended := make(chan apitypes.HostShellEnd, 1)
	go func() { ended <- sh.Wait(h.ctx, &node.JobStream{Stdout: io.Discard, Stdin: in, TTY: true}) }()
	eventually(t, "the shell runs", func() bool {
		return slices.ContainsFunc(h.rt.Ops(), func(op string) bool { return strings.HasPrefix(op, "host-shell ") })
	})
	if _, err := h.c.UpdateServer(h.ctx, testSystem, srv, apitypes.UpdateServerRequest{Shell: new(false)}); err != nil {
		t.Fatal(err)
	}
	if end := <-ended; end.ExitCode != nil || end.Code != apitypes.CodeConflict || !strings.Contains(end.Error, "turned off") {
		t.Fatalf("turned off while open: %+v", end)
	}
}

// A ticket opens one shell, on the server it was made for, as the person
// who asked for it.
func TestHostShellTicket(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	srv := h.shellServer()
	console := operatorSession(t, h)
	tk, err := h.c.HostShellTicket(h.ctx, console.a, srv)
	if err != nil {
		t.Fatal(err)
	}
	if a, err := h.c.RedeemHostShellTicket(h.ctx, tk.Ticket, srv); err != nil || a.UserID != console.a.UserID {
		t.Fatalf("redeem = %+v, %v", a, err)
	}
	if _, err := h.c.RedeemHostShellTicket(h.ctx, tk.Ticket, srv); CodeOf(err) != apitypes.CodeUnauthorized {
		t.Fatalf("a second redeem: %v", err)
	}
}

// Signing out ends the shells the browser session opened.
func TestHostShellEndsWithSignOut(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	srv := h.shellServer()
	console := operatorSession(t, h)
	sh, err := h.c.OpenHostShell(h.ctx, console.a, srv)
	if err != nil {
		t.Fatal(err)
	}
	in, _ := io.Pipe() // never closed: the shell waits for input
	ended := make(chan apitypes.HostShellEnd, 1)
	go func() { ended <- sh.Wait(h.ctx, &node.JobStream{Stdout: io.Discard, Stdin: in, TTY: true}) }()
	eventually(t, "the shell runs", func() bool {
		return slices.ContainsFunc(h.rt.Ops(), func(op string) bool { return strings.HasPrefix(op, "host-shell ") })
	})
	if _, err := h.c.Logout(h.ctx, console.secret); err != nil {
		t.Fatal(err)
	}
	if end := <-ended; end.ExitCode != nil || end.Code != apitypes.CodeForbidden {
		t.Fatalf("signed out while open: %+v", end)
	}
}
