package api

import (
	"bufio"
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/danielgtaylor/huma/v2"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core"
	"github.com/NordTempo/tempoDock/internal/node"
)

// Root shells on servers (`dock server shell`): `GET .../shell` upgrades
// to apitypes.HostShellProtocol and carries runframe frames as `dock
// exec` does, ending with an Exit frame holding apitypes.HostShellEnd.
// Query parameters: `tty` and `stdin`, both true (a shell is terminal
// only), `cols`, `rows`. A platform login only (`dock login --platform`);
// the browser asks for a ticket and opens `.../shell/ws`. Off in the
// public demo.

func registerHostShell(s *Server, a huma.API, mux *http.ServeMux) {
	mux.HandleFunc("GET "+serverPathT+"/shell", s.demoOff(s.streamHostShell))
	authed(s, a, huma.Operation{
		OperationID: "create-host-shell-ticket", Method: http.MethodPost, Path: serverPathT + "/shell-tickets",
		Summary: "Get a ticket for a root shell", Tags: []string{"servers"},
		Description: "A single-use ticket, good for 30 seconds, that opens a root shell on the server over a WebSocket: " +
			"`GET " + serverPathT + "/shell/ws?cols=&rows=` with the subprotocols `" + apitypes.HostShellProtocol + "` and the ticket, from the console's own origin. " +
			"The socket's binary messages carry runframe frames, as `dock server shell` does. Checks what the session will: an operator signed in as a person (never a token), " +
			"recently confirmed, and the server's shell switched on. The session is audited as server.shell when it opens.",
	}, func(ctx context.Context, actor core.Actor, in *ServerPath) (*out[apitypes.HostShellTicket], error) {
		return reply(s.core.HostShellTicket(ctx, actor, in.Server))
	})
	mux.HandleFunc("GET "+serverPathT+"/shell/ws", s.demoOff(s.hostShellSocket))
}

func (s *Server) streamHostShell(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.upgradeActor(w, r, apitypes.HostShellProtocol, "`dock server shell` does")
	if !ok {
		return
	}
	q := r.URL.Query()
	size, bad := termSize(q)
	if len(bad) > 0 {
		s.writeProblem(w, notANumber(bad))
		return
	}
	if q.Get("tty") != "true" || q.Get("stdin") != "true" {
		s.writeProblem(w, &apitypes.Error{Status: http.StatusBadRequest, Title: http.StatusText(http.StatusBadRequest), Code: apitypes.CodeValidation,
			Detail: "a root shell is for a person at a terminal: send tty=true and stdin=true; deploys, jobs and `dock run` are how to script servers"})
		return
	}
	sh, err := s.core.OpenHostShell(r.Context(), actor, r.PathValue("server"))
	if err != nil {
		s.writeProblem(w, s.problem(err))
		return
	}
	conn, brw, ok := s.switchProtocols(w, apitypes.HostShellProtocol)
	if !ok {
		sh.Abandon()
		return
	}
	defer func() { _ = conn.Close() }()
	serveFrames(r.Context(), conn, brw, true, size, true, func(ctx context.Context, st *node.JobStream) any { return sh.Wait(ctx, st) })
}

func (s *Server) hostShellSocket(w http.ResponseWriter, r *http.Request) {
	if origin := r.Header.Get("Origin"); origin == "" || !sameOrigin(origin, r.Host) {
		s.writeProblem(w, &apitypes.Error{Status: http.StatusForbidden, Title: http.StatusText(http.StatusForbidden), Code: apitypes.CodeForbidden,
			Detail: "a shell's WebSocket opens from the console's own page"})
		return
	}
	var ticket string
	for _, p := range strings.Split(r.Header.Get("Sec-WebSocket-Protocol"), ",") {
		if p = strings.TrimSpace(p); p != apitypes.HostShellProtocol {
			ticket = p
		}
	}
	size, bad := termSize(r.URL.Query())
	if len(bad) > 0 {
		s.writeProblem(w, notANumber(bad))
		return
	}
	server := r.PathValue("server")
	actor, err := s.core.RedeemHostShellTicket(r.Context(), ticket, server)
	if err != nil {
		s.writeProblem(w, s.problem(err))
		return
	}
	sh, err := s.core.OpenHostShell(r.Context(), actor, server)
	if err != nil {
		s.writeProblem(w, s.problem(err))
		return
	}
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Time{})
	_ = rc.SetWriteDeadline(time.Time{})
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{apitypes.HostShellProtocol}, CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		sh.Abandon()
		return
	}
	ctx, cancel := context.WithCancel(context.WithoutCancel(r.Context()))
	defer cancel()
	conn := websocket.NetConn(ctx, ws, websocket.MessageBinary)
	defer func() { _ = conn.Close() }()
	rw := bufio.NewReadWriter(bufio.NewReader(conn), bufio.NewWriter(conn))
	serveFrames(ctx, conn, rw, true, size, true, func(ctx context.Context, st *node.JobStream) any { return sh.Wait(ctx, st) })
}
