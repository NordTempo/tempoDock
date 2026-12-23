package apiclient

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/NordTempo/tempoDock/internal/cli/output"
)

// TestUpgrade: a session opens on a server that speaks HTTP/2, after
// ordinary calls went over it, a refusal keeps its whole problem, and an
// older server's says what to update.
func TestUpgrade(t *testing.T) {
	long := strings.Repeat("x", 4<<10)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /version", func(w http.ResponseWriter, r *http.Request) { _ = json.NewEncoder(w).Encode(r.ProtoMajor) })
	mux.HandleFunc("GET /plain", func(http.ResponseWriter, *http.Request) {})
	mux.HandleFunc("GET /older", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusUpgradeRequired)
		_, _ = io.WriteString(w, `{"status":426,"code":"validation","detail":"this is an HTTP/1.1 upgrade: send `+"`Upgrade: dock-echo`"+`"}`)
	})
	mux.HandleFunc("GET /refused", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]any{"status": http.StatusForbidden, "detail": long})
	})
	mux.HandleFunc("GET /echo", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" {
			http.Error(w, "no token", http.StatusUnauthorized)
			return
		}
		ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"dock-echo"}})
		if err != nil {
			return
		}
		conn := websocket.NetConn(context.WithoutCancel(r.Context()), ws, websocket.MessageBinary)
		_, _ = io.Copy(conn, conn)
	})
	srv := httptest.NewUnstartedServer(mux)
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	c, err := New(srv.URL, "secret")
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	c.http.Transport.(*http.Transport).TLSClientConfig = &tls.Config{RootCAs: roots}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var proto int
	if err := c.JSON(ctx, http.MethodGet, "/version", nil, &proto); err != nil || proto != 2 {
		t.Fatalf("an ordinary call: HTTP/%d, %v; want HTTP/2", proto, err)
	}
	conn, err := c.Upgrade(ctx, "/echo", "dock-echo")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.Write([]byte("PING\n")); err != nil {
		t.Fatal(err)
	}
	if line, err := bufio.NewReader(conn).ReadString('\n'); err != nil || line != "PING\n" {
		t.Fatalf("echo: %q %v", line, err)
	}

	for path, want := range map[string]struct {
		exit output.ExitCode
		text string
	}{
		"/refused": {output.ExitAuth, long},
		"/plain":   {output.ExitIncompatible, "200 OK instead of switching to dock-echo"},
		"/older":   {output.ExitIncompatible, "426 Upgrade Required instead of switching to dock-echo"},
	} {
		if _, err := c.Upgrade(ctx, path, "dock-echo"); output.ExitCodeOf(err) != want.exit || !strings.Contains(err.Error(), want.text) {
			t.Errorf("%s: exit %d, %v", path, output.ExitCodeOf(err), err)
		}
	}
	_, err = c.Upgrade(ctx, "/older", "dock-echo")
	if e, ok := errors.AsType[*output.Error](err); !ok || !strings.Contains(e.Hint, "update the server") {
		t.Errorf("an older server: %v", err)
	}
	srv.Close()
	_, err = c.Upgrade(ctx, "/echo?cmd=printenv", "dock-echo")
	if output.ExitCodeOf(err) != output.ExitUnreachable || !strings.Contains(err.Error(), "refused") || strings.Contains(err.Error(), "printenv") {
		t.Errorf("a stopped server: %v", err)
	}
}

// TestKeepOpen: a quiet session sends empty messages until it ends, also
// while the server's own writes are held up.
func TestKeepOpen(t *testing.T) {
	got := make(chan error, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{OnPingReceived: func(context.Context, []byte) bool {
			t.Error("a ping: its pong can't pass writes that are held up")
			return false
		}})
		if err != nil {
			got <- err
			return
		}
		go func() { _ = ws.Write(r.Context(), websocket.MessageBinary, make([]byte, 64<<20)) }()
		for range 3 {
			typ, p, err := ws.Read(r.Context())
			if err == nil && (typ != websocket.MessageBinary || len(p) != 0) {
				err = fmt.Errorf("got %v %q, want an empty binary message", typ, p)
			}
			if err != nil {
				got <- err
				return
			}
		}
		got <- nil
		_ = ws.CloseNow()
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ws, resp, err := websocket.Dial(ctx, srv.URL, nil)
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	keepOpen(ctx, ws, time.Millisecond)
	if err := <-got; err != nil || ctx.Err() != nil {
		t.Fatalf("messages: %v, after the session ended: %v", err, ctx.Err())
	}
}
