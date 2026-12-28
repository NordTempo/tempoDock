package mcpkit

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/datapanel"
)

// connOps is a minimal host: the actor is a name, a database is a
// connection name. Only DataInfo is implemented.
type connOps struct {
	datapanel.Ops[string, string]
	gotActor, gotRef string
	waits            func()
}

func (o *connOps) DataInfo(_ context.Context, a, ref string) (apitypes.DataInfo, error) {
	o.gotActor, o.gotRef = a, ref
	if o.waits != nil {
		o.waits()
	}
	return apitypes.DataInfo{Engine: apitypes.EnginePostgres, Status: apitypes.DataReady}, nil
}

type connInput struct {
	Connection string `json:"connection" doc:"Connection name."`
}

func newConnServer(ops *connOps) *Server[string] {
	return New(Options[string]{
		Name: "test", Realm: "test", NoToken: "send a token",
		Authenticate: func(_ context.Context, token string) (string, error) {
			if token != "good" {
				return "", datapanel.Errorf(apitypes.CodeUnauthorized, "bad token")
			}
			return "agent", nil
		},
		Tools: func(s *Server[string]) {
			DataTools(s, datapanel.Ops[string, string](ops), func(_ *Call[string], in connInput) (string, error) { return in.Connection, nil },
				func(ref string) string { return ref })
		},
	})
}

func rpc(t *testing.T, h http.Handler, token, body string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w.Code, w.Body.String()
}

// TestDataToolsLocator: the host's locator is merged into every data
// tool's schema, validated and passed to the operations with the actor.
func TestDataToolsLocator(t *testing.T) {
	ops := &connOps{}
	s := newConnServer(ops)
	if code, _ := rpc(t, s, "", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`); code != http.StatusUnauthorized {
		t.Fatalf("no token: %d", code)
	}
	_, body := rpc(t, s, "good", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	var list struct {
		Result struct {
			Tools []struct {
				Name        string `json:"name"`
				InputSchema struct {
					Properties map[string]any `json:"properties"`
					Required   []string       `json:"required"`
				} `json:"inputSchema"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(body), &list); err != nil || len(list.Result.Tools) != 7 {
		t.Fatalf("tools/list: %v %s", err, body)
	}
	for _, tool := range list.Result.Tools {
		if _, ok := tool.InputSchema.Properties["connection"]; !ok || !strings.Contains(strings.Join(tool.InputSchema.Required, ","), "connection") {
			t.Errorf("%s lacks the locator: %+v", tool.Name, tool.InputSchema)
		}
	}
	_, body = rpc(t, s, "good", `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"data_status","arguments":{"connection":"orders"}}}`)
	if ops.gotActor != "agent" || ops.gotRef != "orders" || !strings.Contains(body, "orders: postgres ready") {
		t.Fatalf("data_status: %s/%s %s", ops.gotActor, ops.gotRef, body)
	}
	_, body = rpc(t, s, "good", `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"data_status","arguments":{"connection":"orders","service":"db"}}}`)
	if !strings.Contains(body, `"isError":true`) || !strings.Contains(body, "invalid arguments") {
		t.Fatalf("unknown property accepted: %s", body)
	}
}

// A call that waits sends a line now and then to a client that takes a
// stream, so no proxy cuts it; others get plain JSON.
func TestAWaitingCallKeepsItsConnection(t *testing.T) {
	const call = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"data_status","arguments":{"connection":"orders"}}}`
	for _, tc := range []struct {
		accept, contentType string
		takes               time.Duration
		pings               int
	}{
		{"application/json, text/event-stream", "text/event-stream", time.Minute, 2},
		{"application/json, text/event-stream", "application/json", time.Second, 0},
		{"application/json", "application/json", time.Minute, 0},
	} {
		synctest.Test(t, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(call))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer good")
			req.Header.Set("Accept", tc.accept)
			w := httptest.NewRecorder()
			newConnServer(&connOps{waits: func() { time.Sleep(tc.takes) }}).ServeHTTP(w, req)
			body := w.Body.String()
			if got := w.Header().Get("Content-Type"); got != tc.contentType {
				t.Errorf("%+v: answered as %s", tc, got)
			}
			if got := strings.Count(body, ": waiting\n\n"); got != tc.pings || !strings.Contains(body, "orders: postgres ready") {
				t.Errorf("%+v: %d pings in %s", tc, got, body)
			}
		})
	}
}

func TestRowCounts(t *testing.T) {
	three := int64(3)
	for _, tc := range []struct {
		estimated int64
		exact     *int64
		view      string
		text      string
	}{
		{-1, nil, `{"table":"public.t","columns":null,"editable":false}`, "an unknown number of rows"},
		{-1, &three, `{"table":"public.t","estimated_rows":3,"columns":null,"editable":false}`, "3 rows"},
		{40, nil, `{"table":"public.t","estimated_rows":40,"columns":null,"editable":false}`, "about 40 rows"},
	} {
		view, err := json.Marshal(viewTable(apitypes.DataTable{Schema: "public", Name: "t", Kind: apitypes.TableKindTable, EstimatedRows: tc.estimated, ExactRows: tc.exact}))
		if err != nil || string(view) != tc.view {
			t.Errorf("view = %s %v, want %s", view, err, tc.view)
		}
		if got := rowsText(tc.estimated, tc.exact); got != tc.text {
			t.Errorf("text = %q, want %q", got, tc.text)
		}
	}
}

// tools/list's schemas leave out what only validation needs, and keep
// properties whatever they are called.
func TestCompactSchema(t *testing.T) {
	in := `{"type":"object","additionalProperties":false,"properties":{` +
		`"pattern":{"type":["array","null"],"items":{"type":"string","maxLength":5}},` +
		`"n":{"type":"integer","format":"int64","minimum":0},` +
		`"at":{"type":"string","format":"date-time"},` +
		`"set":{"type":"object","additionalProperties":{"type":"string"}}}}`
	want := `{"properties":{"at":{"format":"date-time","type":"string"},"n":{"type":"integer"},` +
		`"pattern":{"items":{"type":"string"},"type":"array"},"set":{"additionalProperties":{"type":"string"},"type":"object"}},"type":"object"}`
	got, err := compactSchema([]byte(in))
	if err != nil || string(got) != want {
		t.Errorf("compactSchema = %s, %v\nwant %s", got, err, want)
	}
}

func TestCommitSummary(t *testing.T) {
	for want, cs := range map[string]apitypes.DataChangeset{
		"Changeset 5 committed: [1] rows affected.":                                                          {Status: apitypes.ChangesetCommitted, RowsAffected: []int64{1}},
		"Changeset 5 conflicts with the current data; nothing was written.":                                  {Status: apitypes.ChangesetConflict, Conflicts: []apitypes.DataConflict{{Reason: apitypes.ConflictChanged}}},
		"Changeset 5 failed halfway: part of it was written. Read the keys again before proposing the rest.": {Status: apitypes.ChangesetConflict, Conflicts: []apitypes.DataConflict{{Reason: apitypes.ConflictPartly}}},
	} {
		cs.ID = 5
		if got := commitSummary(cs); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}
