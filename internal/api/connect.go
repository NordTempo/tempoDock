package api

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core"
)

// `dock connect` (ADR 0023). GET .../connect is a regular operation: the
// caller's access and what tunnels reach. GET .../tunnel carries one TCP
// connection: a WebSocket with the subprotocol apitypes.TunnelProtocol,
// whose binary messages are raw bytes both ways until either side closes.
// It is a plain handler next to Huma (bytes, not JSON) and takes bearer
// tokens only: the session cookie never opens a tunnel.

func registerConnect(s *Server, a huma.API, mux *http.ServeMux) {
	authed(s, a, huma.Operation{
		OperationID: "get-connect", Method: http.MethodGet, Path: servicePathT + "/connect",
		Summary: "Check access for `dock connect`", Tags: []string{"data"}, Errors: dataErrors,
		Description: "What tunnels to the service reach (port, and the owner's user and database for Postgres) and the caller's data access. " +
			"Tunnels are raw access: they need data access level write with sensitive visible, and on production `confirm` set to the environment's name. " +
			"Each tunnelled connection is `GET " + servicePathT + "/tunnel` as a WebSocket with the subprotocol `" + apitypes.TunnelProtocol + "` (bearer token only), whose binary messages carry the raw bytes.",
	}, func(ctx context.Context, actor core.Actor, in *struct {
		ServicePath
		Confirm string `query:"confirm" doc:"The environment's name; needed on production"`
		Reveal  bool   `query:"reveal" doc:"Add the connection URL with its password; audited as data.reveal"`
	}) (*out[apitypes.ConnectInfo], error) {
		return reply(s.core.ConnectInfo(ctx, actor, in.ref(), core.ConnectRequest{Confirm: in.Confirm, Reveal: in.Reveal}))
	})
	mux.HandleFunc("GET "+servicePathT+"/tunnel", s.demoOff(s.tunnel))
}

func (s *Server) tunnel(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.upgradeActor(w, r, apitypes.TunnelProtocol, "`dock connect` does")
	if !ok {
		return
	}
	from := r.RemoteAddr
	if host, _, err := net.SplitHostPort(from); err == nil {
		from = host
	}
	ref := core.ServiceRef{Project: r.PathValue("project"), Environment: r.PathValue("environment"), Service: r.PathValue("service")}
	t, err := s.core.OpenTunnel(r.Context(), actor, ref, core.TunnelRequest{Confirm: r.URL.Query().Get("confirm"), From: from})
	if err != nil {
		s.writeProblem(w, s.problem(err))
		return
	}
	conn, br, ok := s.switchProtocols(w, r, apitypes.TunnelProtocol)
	if !ok {
		t.Close()
		return
	}
	head, _ := br.Peek(br.Buffered())
	t.Pipe(conn, head)
}

func headerHas(h http.Header, name, token string) bool {
	for _, v := range h.Values(name) {
		for p := range strings.SplitSeq(v, ",") {
			if strings.EqualFold(strings.TrimSpace(p), token) {
				return true
			}
		}
	}
	return false
}

func (s *Server) writeProblem(w http.ResponseWriter, err error) {
	ae, ok := errors.AsType[*apitypes.Error](err)
	if !ok {
		ae = &apitypes.Error{Status: http.StatusInternalServerError, Title: http.StatusText(http.StatusInternalServerError), Code: apitypes.CodeInternal, Detail: "internal error; see the daemon log"}
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(ae.Status)
	_ = json.NewEncoder(w).Encode(ae)
}
