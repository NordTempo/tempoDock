package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/cli/apiclient"
	"github.com/NordTempo/tempoDock/internal/cli/output"
	"github.com/NordTempo/tempoDock/internal/clientconfig"
	"github.com/NordTempo/tempoDock/internal/core"
)

// TestServiceMoveCommand: a plan that says no exits 1 with the plan, also
// as JSON; --break and new names go along; the command follows the move to
// its end.
func TestServiceMoveCommand(t *testing.T) {
	setup(t)
	srv := newTestServer(t)
	t.Setenv(clientconfig.EnvURL, srv.url)
	t.Setenv(clientconfig.EnvToken, srv.tokens[apitypes.ScopeAdmin])
	ctx := context.Background()
	for _, p := range []string{"tickets", "club"} {
		if _, err := srv.core.CreateProject(ctx, sys, apitypes.CreateProjectRequest{Name: p}); err != nil {
			t.Fatal(err)
		}
	}
	env := core.EnvRef{Project: "tickets", Environment: "production"}
	for _, name := range []string{"api", "web"} {
		if _, err := srv.core.CreateService(ctx, sys, env, apitypes.CreateServiceRequest{Name: name}); err != nil {
			t.Fatal(err)
		}
	}
	set := func(value string) {
		t.Helper()
		if code, _, stderr := exec(t, "env", "set", "API_HOST="+value, "--deploy", "-s", "web", "-p", "tickets", "-e", "production"); code != 0 {
			t.Fatalf("set: exit %d %s", code, stderr)
		}
	}
	move := func(args ...string) (int, string, string) {
		return exec(t, append([]string{"service", "move", "-p", "tickets", "-e", "production", "--to", "club/production"}, args...)...)
	}
	planOf := func(stdout string) (p apitypes.MoveServicesResult) {
		t.Helper()
		if err := json.Unmarshal([]byte(stdout), &p); err != nil {
			t.Fatalf("no plan: %v\n%s", err, stdout)
		}
		return p
	}

	set("api")
	for _, flags := range [][]string{{"--dry-run"}, {"--yes"}} {
		args := append([]string{"api", "web", "--rename", "api=tickets-api"}, flags...)
		if code, _, stderr := move(args...); code != int(output.ExitError) || !strings.Contains(stderr, "API_HOST") {
			t.Errorf("a typed address with %v: exit %d\n%s", flags, code, stderr)
		}
		code, stdout, _ := move(append(args, "--json")...)
		if p := planOf(stdout); code != int(output.ExitError) || len(p.Blocks) != 1 || p.Move != nil {
			t.Errorf("a typed address with %v as JSON: exit %d %+v", flags, code, p)
		}
	}

	set("${{api.DOCK_PRIVATE_DOMAIN}}")
	code, stdout, _ := move("api", "--yes", "--json")
	if p := planOf(stdout); code != int(output.ExitError) || len(p.Breaks) != 1 {
		t.Errorf("a service that stays: exit %d %+v", code, p)
	}
	if code, _, stderr := move("api", "--dry-run"); code != 0 || !strings.Contains(stderr, "web uses api") {
		t.Errorf("a plan with a break: exit %d\n%s", code, stderr)
	}
	if code, _, _ := move("api", "--rename", "api=", "--dry-run"); code != int(output.ExitUsage) {
		t.Errorf("an empty name: exit %d", code)
	}
	if code, _, stderr := move("api", "--break"); code != int(output.ExitUsage) || !strings.Contains(stderr, "--yes") {
		t.Errorf("unconfirmed: exit %d\n%s", code, stderr)
	}
	code, stdout, stderr := move("api", "--rename", "api=tickets-api", "--break", "--yes")
	if code != 0 || !strings.Contains(stdout, "Moved api to club/production") || strings.Contains(stdout, "waited") {
		t.Fatalf("move: exit %d\n%s%s", code, stdout, stderr)
	}
	m := ok[apitypes.ServiceMove](t, "service", "move", "-p", "tickets", "-e", "production", "--status")
	if m.Status != apitypes.MoveSucceeded || len(m.Services) != 1 || m.Services[0].Name != "tickets-api" {
		t.Errorf("status: %+v", m)
	}
}

// TestFollowServiceMove: following reads the move at each event, opens the
// stream again when it ends, and stops when another move took its place.
func TestFollowServiceMove(t *testing.T) {
	at := func(id int64, status apitypes.MoveStatus, step apitypes.MoveStep, api string) apitypes.ServiceMove {
		return apitypes.ServiceMove{ID: id, Project: "tickets", Environment: "production", Status: status, Step: step, Services: []apitypes.MovedService{
			{Service: "api", Name: "api", Status: api},
		}}
	}
	failed := at(7, apitypes.MoveFailed, apitypes.MoveDone, "failed")
	failed.Error, failed.Services[0].Error = "api: health check failed", "health check failed"
	for name, tc := range map[string]struct {
		then   []apitypes.ServiceMove
		status apitypes.MoveStatus
		err    string
		said   []string
	}{
		"fails":           {then: []apitypes.ServiceMove{at(7, apitypes.MoveRunning, apitypes.MoveStart, "started"), failed}, status: apitypes.MoveFailed, said: []string{"start: the rest starts", "api: started", "api: health check failed"}},
		"another started": {then: []apitypes.ServiceMove{at(8, apitypes.MoveRunning, apitypes.MovePrepare, "waiting")}, status: apitypes.MoveRunning, err: "another one began"},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == apiPrefix+"/events" {
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = io.WriteString(w, "event: service_move\ndata: {\"type\":\"service_move\"}\n\n")
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(tc.then[0])
				tc.then = tc.then[1:]
			}))
			t.Cleanup(srv.Close)
			api, err := apiclient.New(srv.URL, "token")
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			var said bytes.Buffer
			ended := make(chan apitypes.Event)
			close(ended)
			w := &watcher{g: &globals{io: &output.IO{Out: io.Discard, Err: &said}}, s: &session{api: api}, events: ended, cancel: func() {}}
			got, err := w.followServiceMove(ctx, target{Project: "tickets", Environment: "production"}, "/move", at(7, apitypes.MoveRunning, apitypes.MovePrepare, "waiting"))
			if got.Status != tc.status || (tc.err == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), tc.err) {
				t.Fatalf("followed to %+v, %v", got, err)
			}
			for _, want := range tc.said {
				if strings.Count(said.String(), want) != 1 {
					t.Errorf("want %q once in:\n%s", want, said.String())
				}
			}
		})
	}
}
