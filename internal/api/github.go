package api

import (
	"cmp"
	"context"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core"
)

const gitPath = servicePathT + "/git"

// registerGit adds a service's GitHub push-to-deploy source (ADR 0018).
func registerGit(s *Server, a huma.API) {
	tags := []string{"git"}
	authed(s, a, huma.Operation{
		OperationID: "get-git-source", Method: http.MethodGet, Path: gitPath,
		Summary: "Get the GitHub source", Tags: tags,
		Description: "The connected repository, branch and directory, the webhook URL, a queued push and what the latest delivery did. The webhook secret and token are never returned (`token_set` only).",
	}, func(ctx context.Context, actor core.Actor, in *ServicePath) (*out[apitypes.GitSource], error) {
		return reply(s.core.GitStatus(ctx, actor, in.ref()))
	})
	authed(s, a, huma.Operation{
		OperationID: "connect-git", Method: http.MethodPut, Path: gitPath,
		Summary: "Connect a GitHub repository", Tags: tags,
		Description: "Pushes to the branch then deploy the service from source, like `dock deploy` of that directory. Creates the connection or changes it. A new connection (or `rotate_secret`) returns the webhook secret once in `secret`. Scope: deploy.",
	}, func(ctx context.Context, actor core.Actor, in *struct {
		ServicePath
		Body apitypes.GitConnectRequest
	}) (*out[apitypes.GitConnectResult], error) {
		return reply(s.core.GitConnect(ctx, actor, in.ref(), in.Body))
	})
	authed(s, a, huma.Operation{
		OperationID: "disconnect-git", Method: http.MethodDelete, Path: gitPath,
		Summary: "Disconnect the GitHub repository", Tags: tags, DefaultStatus: http.StatusNoContent,
		Description: "Removes the connection, its token and any queued push; the webhook stops working. Releases are kept. Scope: deploy.",
	}, func(ctx context.Context, actor core.Actor, in *ServicePath) (*struct{}, error) {
		return nil, s.core.GitDisconnect(ctx, actor, in.ref())
	})
	authed(s, a, huma.Operation{
		OperationID: "deploy-git", Method: http.MethodPost, Path: gitPath + "/deploy",
		Summary: "Deploy a commit from GitHub", Tags: tags, DefaultStatus: http.StatusAccepted,
		Description: "Queues a commit (default: the branch's head) as if it had been pushed, even if it is already live. Its release starts once no other deploy of the service runs; follow `/events`. Scope: deploy.",
	}, func(ctx context.Context, actor core.Actor, in *struct {
		ServicePath
		Body apitypes.GitDeployRequest
	}) (*out[apitypes.GitDeployResult], error) {
		return reply(s.core.GitDeploy(ctx, actor, in.ref(), in.Body))
	})
}

const maxHookBody = 4 << 20

const hookReadTimeout = 15 * time.Second

var hookReadIdle = 3 * time.Second

const maxHookReads = 4

type hookBody struct {
	io.ReadCloser
	rc  *http.ResponseController
	end time.Time
}

func (b *hookBody) Read(p []byte) (int, error) {
	next := time.Now().Add(hookReadIdle)
	if next.After(b.end) {
		next = b.end
	}
	_ = b.rc.SetReadDeadline(next)
	return b.ReadCloser.Read(p)
}

func signatureShaped(header string) bool {
	hexPart, ok := strings.CutPrefix(header, "sha256=")
	if !ok || len(hexPart) != 64 {
		return false
	}
	_, err := hex.DecodeString(hexPart)
	return err == nil
}

const hooksPath = "/hooks/github/"

// hostHooksPath is GitLab's and Gitea's: the same handler.
const hostHooksPath = "/hooks/git/"

// Hooks returns the webhook handler: for [hooks] listen, the loopback
// listener the control plane's Caddy proxies https://<public_host>/hooks/github/
// to (ADR 0018), and for the same paths on Dock's public address (Public).
// Build it once and share it, so both share the read slots. It serves only:
//
//	POST /hooks/github/{id}  a delivery to a connection's webhook, or to the
//	                         GitHub App's (ADR 0031) (core.GitWebhook)
//	POST /hooks/git/{id}     the same, from GitLab or a Gitea
//
// Answers are plain text, which GitHub shows in the delivery log. The
// webhook must exist, the body fit and a signature be there (checked by
// core.GitWebhook, once the body is read) before a read slot is taken: the
// listener is public, and slots held by strangers would stall deliveries.
// A slot is held for at most hookReadTimeout, also on the public listener,
// which has no read timeout of its own, and for no longer than
// hookReadIdle without a byte. A webhook's deliveries take turns before
// they take a slot, so whoever knows one webhook's address (its
// organization does) can slow that webhook's deliveries and nobody
// else's.
func Hooks(c *core.Core, log *slog.Logger) http.Handler {
	sem := make(chan struct{}, maxHookReads)

	var turns sync.Map
	mux := http.NewServeMux()
	fail := func(w http.ResponseWriter, err error) {
		var ce *core.Error
		if !errors.As(err, &ce) {
			log.Error("github webhook", "err", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		http.Error(w, ce.Msg, statusForCode(ce.Code))
	}
	deliver := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		if err := c.GitHookExists(r.Context(), r.PathValue("id")); err != nil {
			fail(w, err)
			return
		}
		if r.ContentLength > maxHookBody {
			http.Error(w, "payload larger than 4 MB", http.StatusRequestEntityTooLarge)
			return
		}
		d := delivery(r)
		if !signatureShaped(d.Signature) && (d.Token == "" || len(d.Token) > 256) {
			http.Error(w, "signature missing or wrong; set the webhook's secret, which then signs each delivery (X-Hub-Signature-256) or comes as GitLab's X-Gitlab-Token", http.StatusUnauthorized)
			return
		}
		turn, ok := turns.Load(r.PathValue("id"))
		if !ok {
			turn, _ = turns.LoadOrStore(r.PathValue("id"), make(chan struct{}, 1))
		}
		for _, wait := range []chan struct{}{turn.(chan struct{}), sem} {
			select {
			case wait <- struct{}{}:
				defer func() { <-wait }()
			case <-r.Context().Done():
				return
			}
		}
		in := &hookBody{ReadCloser: r.Body, rc: http.NewResponseController(w), end: time.Now().Add(hookReadTimeout)}
		body, err := io.ReadAll(http.MaxBytesReader(w, in, maxHookBody))
		if err != nil {
			if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
				http.Error(w, "payload larger than 4 MB", http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, "could not read the payload", http.StatusBadRequest)
			return
		}
		d.Body = body
		msg, err := c.GitWebhook(r.Context(), d)
		if err != nil {
			fail(w, err)
			return
		}
		_, _ = io.WriteString(w, msg+"\n")
	}
	mux.HandleFunc("POST "+hooksPath+"{id}", deliver)
	mux.HandleFunc("POST "+hostHooksPath+"{id}", deliver)
	return mux
}

// delivery reads a delivery's headers: GitHub's, which Gitea and Forgejo
// send too, else Gitea's own, else GitLab's.
func delivery(r *http.Request) core.GitDelivery {
	h := r.Header
	sig := h.Get("X-Hub-Signature-256")
	if s := cmp.Or(h.Get("X-Gitea-Signature"), h.Get("X-Forgejo-Signature")); sig == "" && s != "" {
		sig = "sha256=" + s
	}
	return core.GitDelivery{
		HookID:    r.PathValue("id"),
		Event:     cmp.Or(h.Get("X-GitHub-Event"), h.Get("X-Gitea-Event"), h.Get("X-Gitlab-Event")),
		ID:        cmp.Or(h.Get("X-GitHub-Delivery"), h.Get("X-Gitea-Delivery"), h.Get("X-Gitlab-Event-UUID")),
		Signature: sig, Token: h.Get("X-Gitlab-Token"), Client: clientIP(r),
	}
}
