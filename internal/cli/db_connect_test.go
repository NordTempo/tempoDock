package cli

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

func TestDBConnectToAnotherProjectsData(t *testing.T) {
	setup(t)
	var got apitypes.ConnectDatabaseRequest
	newFakeAPI(t, map[string]http.HandlerFunc{
		"POST /api/v1/org/databases/main/connections": func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewDecoder(r.Body).Decode(&got)
			jsonReply(apitypes.DatabaseConnection{
				Name: "main", Project: "docs", Environment: "production", Services: []string{"web"}, Data: "inbox", Owner: "inbox", Access: apitypes.DatabaseWrite,
			})(w, r)
		},
	})
	code, stdout, stderr := exec(t, "db", "connect", "main", "-p", "docs", "-s", "web", "--data", "inbox", "--write")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if want := (apitypes.ConnectDatabaseRequest{Project: "docs", Service: "web", Data: "inbox", Access: apitypes.DatabaseWrite}); got != want {
		t.Errorf("asked for %+v, want %+v", got, want)
	}
	if out := stdout + stderr; !strings.Contains(out, "inbox's database, where it may change the rows") {
		t.Errorf("said:\n%s", out)
	}
}
