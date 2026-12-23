package api

import (
	"bufio"
	"context"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core"
)

// The connections `dock exec`, `dock run`, `dock connect` and `dock
// server shell` hold open: a WebSocket with the session's protocol as its
// subprotocol, whose binary messages carry the bytes. CDNs and proxies
// pass WebSockets on and drop other upgrades. CLIs up to v0.85 send a bare
// `Upgrade: <protocol>` instead, and get raw bytes after the 101.

// socketKeepAlive is how often an open socket gets an empty binary
// message, which adds no bytes to the session and needs no answer, so
// that a proxy doesn't close a quiet one as idle.
const socketKeepAlive = 30 * time.Second

func asksFor(r *http.Request, protocol string) bool {
	if r.ProtoMajor != 1 || !headerHas(r.Header, "Connection", "upgrade") {
		return false
	}
	return strings.EqualFold(r.Header.Get("Upgrade"), protocol) || isWebSocket(r) && headerHas(r.Header, "Sec-WebSocket-Protocol", protocol)
}

func isWebSocket(r *http.Request) bool {
	return strings.EqualFold(r.Header.Get("Upgrade"), "websocket")
}

func (s *Server) upgradeActor(w http.ResponseWriter, r *http.Request, protocol, hint string) (core.Actor, bool) {
	if !asksFor(r, protocol) {
		w.Header().Set("Upgrade", "websocket")
		s.writeProblem(w, &apitypes.Error{Status: http.StatusUpgradeRequired, Title: http.StatusText(http.StatusUpgradeRequired), Code: apitypes.CodeValidation,
			Detail: "this is a WebSocket: open it with the subprotocol `" + protocol + "`; " + hint})
		return core.Actor{}, false
	}
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || strings.TrimSpace(token) == "" {
		s.writeProblem(w, &apitypes.Error{Status: http.StatusUnauthorized, Title: http.StatusText(http.StatusUnauthorized), Code: apitypes.CodeUnauthorized,
			Detail: "send `Authorization: Bearer <token>`"})
		return core.Actor{}, false
	}
	org := r.URL.Query().Get("org")
	if org == "" {
		org = r.Header.Get(orgHeader)
	}
	actor, err := s.core.AuthenticateToken(r.Context(), strings.TrimSpace(token), org)
	if err != nil {
		s.writeProblem(w, s.problem(err))
		return core.Actor{}, false
	}

	if v := r.Header.Get("Dock-Project-ID"); v != "" {
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil || id < 1 {
			s.writeProblem(w, &apitypes.Error{Status: http.StatusBadRequest, Title: http.StatusText(http.StatusBadRequest), Code: apitypes.CodeValidation,
				Detail: "Dock-Project-ID must be a project ID"})
			return core.Actor{}, false
		}
		actor.ExpectedProjectID = id
	}
	return actor, true
}

func (s *Server) switchProtocols(w http.ResponseWriter, r *http.Request, protocol string) (net.Conn, *bufio.Reader, bool) {
	if isWebSocket(r) {
		return acceptSocket(w, r, protocol)
	}
	conn, brw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		s.opts.Logger.Error("api: hijack", "protocol", protocol, "err", err)
		return nil, nil, false
	}
	_ = conn.SetDeadline(time.Time{})
	if _, err := conn.Write([]byte("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: " + protocol + "\r\n\r\n")); err != nil {
		_ = conn.Close()
		return nil, nil, false
	}
	return conn, brw.Reader, true
}

func acceptSocket(w http.ResponseWriter, r *http.Request, protocol string) (net.Conn, *bufio.Reader, bool) {
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Time{})
	_ = rc.SetWriteDeadline(time.Time{})
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{protocol}, CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		return nil, nil, false
	}
	go keepOpen(r.Context(), ws, socketKeepAlive)
	conn := websocket.NetConn(context.WithoutCancel(r.Context()), ws, websocket.MessageBinary)
	return conn, bufio.NewReader(conn), true
}

func keepOpen(ctx context.Context, ws *websocket.Conn, every time.Duration) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if ws.Write(ctx, websocket.MessageBinary, nil) != nil {
				return
			}
		}
	}
}
