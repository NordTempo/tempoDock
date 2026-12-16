package remote

import (
	"context"
	"fmt"
	"net/http"

	"github.com/NordTempo/tempoDock/internal/node"
)

// A root shell on a remote server (`dock server shell`, ADR
// 2026-12-16-host-shell), protocol 44: one full-duplex call per session,
// framed like exec. Canceling resets the call, which ends the session on
// the node and removes its container there.

// HostShellProtocol is the first node protocol that serves host-shell.
const HostShellProtocol = 44

type hostShellRequest struct {
	Image   string     `json:"image"`
	Labels  wireLabels `json:"labels"`
	Session string     `json:"session"`
	TTY     bool       `json:"tty,omitempty"`
	Cols    uint16     `json:"cols,omitempty"`
	Rows    uint16     `json:"rows,omitempty"`
	Stdin   bool       `json:"stdin,omitempty"`
}

// HostShell implements node.Containers on a remote server.
func (c *Client) HostShell(ctx context.Context, req node.HostShellRequest) (int, error) {
	s, err := c.session(ctx)
	if err != nil {
		return 0, err
	}
	if s.hello.Protocol < HostShellProtocol {
		return 0, fmt.Errorf("server %s runs dock %s, which can't open a root shell (`dock server shell`); upgrade dock on it", s.name(), s.hello.Version)
	}
	st := req.Stream
	args := hostShellRequest{
		Image: req.Image, Labels: toWireLabels(req.Labels), Session: req.Session,
		TTY: st.TTY, Cols: st.Size.Cols, Rows: st.Size.Rows, Stdin: st.Stdin != nil,
	}
	return streamCall(ctx, s, opHostShell, args, st, nil)
}

func serveHostShell(rt node.Runtime) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		a, up, err := readArgs[hostShellRequest](r)
		if err != nil {
			newResponder(w).fail(&Error{Code: codeBadRequest, Message: err.Error()})
			return
		}
		serveStream(w, r, up, a.TTY, a.Cols, a.Rows, a.Stdin, func(st *node.JobStream) (int, error) {
			return rt.HostShell(r.Context(), node.HostShellRequest{Image: a.Image, Labels: a.Labels.node(), Session: a.Session, Stream: st})
		})
	}
}
