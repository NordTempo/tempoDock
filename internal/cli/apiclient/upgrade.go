package apiclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/coder/websocket"

	"github.com/NordTempo/tempoDock/internal/cli/output"
)

// Upgrade opens path as a WebSocket speaking the subprotocol protocol and
// returns it as a stream of bytes both ways, carried in binary messages;
// closing it ends the session. Refusals and transport failures are errors,
// as for Do. ctx bounds the opening only.
func (c *Client) Upgrade(ctx context.Context, path, protocol string) (io.ReadWriteCloser, error) {
	req, err := c.NewRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	ws, resp, err := websocket.Dial(ctx, req.URL.String(), &websocket.DialOptions{
		HTTPClient:   &http.Client{Transport: upgradeTransport{c.http.Transport}},
		HTTPHeader:   req.Header,
		Subprotocols: []string{protocol},
	})
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		if refused, ok := errors.AsType[*output.Error](err); ok {
			return nil, refused
		}
		return nil, c.unreachable(err)
	}
	if ws.Subprotocol() != protocol {
		_ = ws.CloseNow()
		return nil, notSwitched("101 without "+protocol, protocol)
	}
	return websocket.NetConn(context.WithoutCancel(ctx), ws, websocket.MessageBinary), nil
}

// upgradeTransport makes an answer other than 101 the error Do gives for
// it, read in full: websocket.Dial keeps only the start of the body.
type upgradeTransport struct{ http.RoundTripper }

func (t upgradeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.RoundTripper.RoundTrip(req)
	if err != nil || resp.StatusCode == http.StatusSwitchingProtocols {
		return resp, err
	}
	defer func() { _ = resp.Body.Close() }()
	switch {
	case resp.StatusCode < 300, resp.StatusCode == http.StatusUpgradeRequired:
		return nil, notSwitched(resp.Status, req.Header.Get("Sec-WebSocket-Protocol"))
	case resp.StatusCode < 400:
		return nil, redirectError(req, resp)
	}
	return nil, problemError(resp)
}

func notSwitched(answer, protocol string) error {
	return &output.Error{
		Exit:    output.ExitIncompatible,
		Message: fmt.Sprintf("the server answered %s instead of switching to %s", answer, protocol),
		Hint:    "The server is older than this CLI, or a proxy in front of it doesn't pass WebSockets on. `dock version` shows both versions: update the server, or run `dock self-update` to install the CLI that matches it.",
	}
}
