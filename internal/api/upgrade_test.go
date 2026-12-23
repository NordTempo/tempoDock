package api

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core"
	"github.com/NordTempo/tempoDock/internal/runframe"
)

// TestSessionsOverWebSocket: `dock connect`, `dock run` and `dock exec`
// sessions open as WebSockets with a bearer token, and only with their
// own subprotocol; a browser's session cookie opens none. Closing one
// ends what it runs. (The other upgrade tests send the bare upgrade of
// older CLIs.)
func TestSessionsOverWebSocket(t *testing.T) {
	f := newFixture(t)
	ended := f.cacheService()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cookie := f.login()
	dial := func(path, protocol, token string) (net.Conn, int) {
		t.Helper()
		header := http.Header{"Authorization": {"Bearer " + f.tokens[token]}}
		if token == "cookie" {
			header = http.Header{"Cookie": {cookie.String()}, "Origin": {f.srv.URL}}
		}
		ws, resp, err := websocket.Dial(ctx, f.srv.URL+shopStaging+"/services/cache/"+path, &websocket.DialOptions{
			Subprotocols: []string{protocol}, HTTPHeader: header,
		})
		if resp == nil {
			t.Fatal(err)
		}
		if resp.Body != nil {
			_ = resp.Body.Close()
		}
		if err != nil {
			return nil, resp.StatusCode
		}
		conn := websocket.NetConn(ctx, ws, websocket.MessageBinary)
		t.Cleanup(func() { _ = conn.Close() })
		return conn, resp.StatusCode
	}

	for _, tc := range []struct {
		name, path, protocol, token string
		status                      int
	}{
		{"another subprotocol", "exec", apitypes.RunProtocol, "admin", http.StatusUpgradeRequired},
		{"no token", "exec", apitypes.ExecProtocol, "", http.StatusUnauthorized},
		{"cookie for exec", "exec", apitypes.ExecProtocol, "cookie", http.StatusUnauthorized},
		{"cookie for run", "run?command=cat", apitypes.RunProtocol, "cookie", http.StatusUnauthorized},
		{"cookie for tunnel", "tunnel", apitypes.TunnelProtocol, "cookie", http.StatusUnauthorized},
		{"read token", "run?command=cat", apitypes.RunProtocol, "read", http.StatusForbidden},
	} {
		if _, status := dial(tc.path, tc.protocol, tc.token); status != tc.status {
			t.Errorf("%s: %d, want %d", tc.name, status, tc.status)
		}
	}

	tunnel, status := dial("tunnel", apitypes.TunnelProtocol, "admin")
	if status != http.StatusSwitchingProtocols {
		t.Fatalf("tunnel: %d", status)
	}
	echo := make([]byte, 4)
	if _, err := tunnel.Write([]byte("PING")); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(tunnel, echo); err != nil || string(echo) != "PING" {
		t.Fatalf("tunnel echo: %q %v", echo, err)
	}
	_ = tunnel.Close()
	select {
	case <-ended:
	case <-ctx.Done():
		t.Fatal("closing the client didn't close the service's connection")
	}

	left, _ := dial("run?stdin=true&command=cat", apitypes.RunProtocol, "admin")
	_ = left.Close()
	ref := core.ServiceRef{Project: "shop", Environment: "staging", Service: "cache"}
	for {
		runs, err := f.core.ListRuns(ctx, sys, ref)
		if err != nil {
			t.Fatalf("closing the client didn't end its run: %v", err)
		}
		if len(runs) == 1 && runs[0].Status != apitypes.RunRunning {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	for path, protocol := range map[string]string{
		"run?stdin=true&command=cat": apitypes.RunProtocol,
		"exec?stdin=true&cmd=cat":    apitypes.ExecProtocol,
	} {
		conn, status := dial(path, protocol, "admin")
		if status != http.StatusSwitchingProtocols {
			t.Fatalf("%s: %d", path, status)
		}
		fw := runframe.NewWriter(conn)
		_ = fw.Frame(runframe.Stdin, []byte("hello"))
		_ = fw.Frame(runframe.CloseStdin, nil)
		fr := runframe.NewReader(conn)
		var out strings.Builder
		var end struct {
			ExitCode *int `json:"exit_code"`
		}
		for done := false; !done; {
			typ, p, err := fr.Next()
			if err != nil {
				t.Fatalf("%s after %q: %v", path, out.String(), err)
			}
			switch typ {
			case runframe.Stdout:
				out.Write(p)
			case runframe.Exit:
				if err := json.Unmarshal(p, &end); err != nil {
					t.Fatal(err)
				}
				done = true
			default:
			}
		}
		if out.String() != "hello" || end.ExitCode == nil || *end.ExitCode != 0 {
			t.Errorf("%s: output %q, end %+v", path, out.String(), end)
		}
	}
}

// TestKeepOpen: a quiet socket gets empty messages until its session
// ends, also while the client's own writes are held up.
func TestKeepOpen(t *testing.T) {
	stopped := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		keepOpen(r.Context(), ws, time.Millisecond)
		close(stopped)
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ws, resp, err := websocket.Dial(ctx, srv.URL, &websocket.DialOptions{OnPingReceived: func(context.Context, []byte) bool {
		t.Error("a ping: its pong can't pass writes that are held up")
		return false
	}})
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = ws.Write(ctx, websocket.MessageBinary, make([]byte, 64<<20)) }()
	for range 3 {
		if typ, p, err := ws.Read(ctx); err != nil || typ != websocket.MessageBinary || len(p) != 0 {
			t.Fatalf("got %v %q %v, want an empty binary message", typ, p, err)
		}
	}
	_ = ws.CloseNow()
	select {
	case <-stopped:
	case <-ctx.Done():
		t.Fatal("still writing to a closed socket")
	}
}
