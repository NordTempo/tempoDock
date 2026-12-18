package core

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Shells in a service's running container (`dock exec`, ADR 0111). Unlike
// a run (ADR 0048) it is the container that serves traffic, so it takes
// admin on the environment (perms.Shell). A session is audited as
// service.exec when it opens, keeps nothing of what was typed or shown,
// and ends with its caller's access.

const actionShell = "opening a shell"

const maxExecSeconds = apitypes.MaxRunTimeoutSeconds

var windowWait = time.Until

var defaultShell = []string{"/bin/sh", "-c", "command -v bash >/dev/null 2>&1 && exec bash; exec sh"}

// Exec is a session checked and audited, ready to run once: Wait runs it.
// OpenExec makes one.
type Exec struct {
	c     *Core
	actor Actor
	ss    svcScope
	rel   store.Release
	cmd   []string
	once  sync.Once

	release func()
}

// OpenExec checks that the actor may open a shell in the service (admin
// on its environment; a locked one refuses tokens), that the service has
// a running container, and audits the session. cmd is the command and its
// arguments, run as they are; empty runs a shell. tty is whether it gets
// a terminal, for the audit.
func (c *Core) OpenExec(ctx context.Context, a Actor, ref ServiceRef, cmd []string, tty bool) (*Exec, error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeAdmin, actionShell)
	if err != nil {
		return nil, err
	}
	if len(cmd) == 0 {
		cmd = defaultShell
	} else if err := checkExecCommand(cmd); err != nil {
		return nil, err
	}
	if ss.svc.ArchivedAt != nil {
		return nil, invalid("service %s is archived; restore it to open a shell in it", ss.svc.Name)
	}

	c.wakeFor(ctx, ss.envScope, a.Name)
	rel, err := c.execRelease(ctx, ss)
	if err != nil {
		return nil, err
	}
	closed, err := c.streams.open(a)
	if err != nil {
		return nil, err
	}
	endAwake := c.holdAwake(ss.env.ID)
	e := &Exec{c: c, actor: a, ss: ss, rel: rel, cmd: cmd, release: func() { closed(); endAwake() }}
	how := "a command"
	if tty {
		how = "a terminal"
	}
	c.audit(ctx, a, "service.exec", &ss.project, &ss.env, ss.String(),
		fmt.Sprintf("opened %s in %s's container %s (release %d): %s", how, ss.svc.Name, shortID(rel.ContainerID), rel.Number, c.shownCommand(rel, execLine(cmd), runAuditCommand)))
	return e, nil
}

func (c *Core) execRelease(ctx context.Context, ss svcScope) (store.Release, error) {
	rel, err := c.store.GetActiveRelease(ctx, ss.svc.ID)
	if store.IsNotFound(err) || err == nil && rel.ContainerID == "" {
		return rel, conflict("%s has no running container to open a shell in; deploy it first, or use `dock run`, which starts a new one", ss.svc.Name)
	}
	return rel, err
}

func checkExecCommand(cmd []string) error {
	n := 0
	for _, arg := range cmd {
		n += len(arg)
		if !utf8.ValidString(arg) || strings.ContainsRune(arg, 0) {
			return invalid("the command must be UTF-8 text without NUL bytes")
		}
	}
	if n > apitypes.MaxCommandBytes {
		return invalid("the command is %d bytes; at most %d", n, apitypes.MaxCommandBytes)
	}
	if strings.TrimSpace(cmd[0]) == "" {
		return invalid("the command's first word is empty; give a program to run, e.g. `dock exec web -- ls`")
	}
	return nil
}

func execLine(cmd []string) string {
	if len(cmd) == len(defaultShell) && strings.Join(cmd, "\x00") == strings.Join(defaultShell, "\x00") {
		return "shell"
	}
	return strings.Join(cmd, " ")
}

func shortID(id string) string { return id[:min(len(id), 12)] }

// Release is the ID of the release whose container the session opens in.
func (e *Exec) Release() int64 { return e.rel.ID }

// Abandon gives up a session that never ran. It does nothing once Wait
// was called.
func (e *Exec) Abandon() { e.once.Do(e.release) }

// Wait runs the session connected to stream and blocks until it ended:
// the command exited, ctx ended (the caller went away), the actor's
// access changed, the control plane stopped or it ran past
// maxExecSeconds. Only the first call runs it.
func (e *Exec) Wait(ctx context.Context, stream *node.JobStream) apitypes.ExecEnd {
	end := apitypes.ExecEnd{Container: shortID(e.rel.ContainerID), Release: e.rel.Number, Error: "the session already ran"}
	e.once.Do(func() {
		defer e.release()
		end = e.wait(ctx, stream)
	})
	return end
}

func (e *Exec) wait(ctx context.Context, stream *node.JobStream) apitypes.ExecEnd {
	c, ss := e.c, e.ss
	end := apitypes.ExecEnd{Container: shortID(e.rel.ContainerID), Release: e.rel.Number}

	win := c.newShellWindow(ctx, e.actor, ss.env.ID)
	defer win.stop()

	var reading sync.Mutex
	check := func(ctx context.Context, now Actor) error {
		if err := now.requireScope(apitypes.ScopeAdmin, actionShell); err != nil {
			return err
		}
		reading.Lock()
		env, err := c.store.GetEnvironment(ctx, ss.env.ID)
		if err == nil {
			win.follow(env)
		}
		reading.Unlock()
		if err != nil {
			return err
		}
		return now.checkEnv(apitypes.ScopeAdmin, actionShell, ss.project, env)
	}
	win.check = check
	ctx, unwatch := c.watched(win.ctx, e.actor, ss.env.ID, check)
	defer unwatch()

	cur, deadline, expires, err := c.sessionActor(ctx, e.actor)
	if err == nil {
		err = check(ctx, cur)
	}
	if err == nil {
		if rel, rerr := c.execRelease(ctx, ss); rerr != nil {
			err = rerr
		} else if rel.ID != e.rel.ID {
			err = conflict("a deploy replaced %s's container since the session was opened; open it again", ss.svc.Name)
		}
	}
	if err != nil {
		end.Code, end.Error = CodeOf(err), err.Error()
		return end
	}

	sctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	stop := context.AfterFunc(c.ctx, cancel)
	defer stop()
	if stream.Cut != nil {

		defer context.AfterFunc(sctx, stream.Cut)()
	}

	code, err := caught(c.log, actionShell, func() (int, error) {
		rt, err := c.runtimeFor(ss.env.ServerID)
		if err != nil {
			return 0, err
		}
		return rt.Exec(sctx, node.ExecRequest{
			ContainerID: e.rel.ContainerID, Labels: c.labels(ss, e.rel.ID), Cmd: e.cmd, Session: rand.Text(), Stream: stream,
		})
	})
	switch {
	case err == nil:
		end.ExitCode = &code
		return end
	case errors.Is(context.Cause(ctx), ErrAccessChanged):
		err = errf(apitypes.CodeForbidden, "your access changed, or the environment was locked, while the session was open, so it was closed")
	case c.ctx.Err() != nil:
		err = errf(apitypes.CodeServerOffline, "the control plane stopped; open the session again once it is back")
	case ctx.Err() != nil:
		err = errors.New("the session's caller went away, so it was closed")
	case errors.Is(sctx.Err(), context.DeadlineExceeded) && expires:
		err = errf(apitypes.CodeForbidden, "your token or sign-in expired while the session was open, so it was closed")
	case errors.Is(sctx.Err(), context.DeadlineExceeded):
		err = fmt.Errorf("the session was open for %s, the longest one may be, and was closed", maxExecSeconds*time.Second)
	case errors.Is(err, node.ErrNotRunning):
		err = conflict("%s isn't running (stopped, asleep or restarting); start it, or use `dock run`, which starts a new container", ss.svc.Name)
	case errors.Is(err, node.ErrNotFound):
		err = conflict("%s's container is gone (a deploy may have replaced it); open the session again", ss.svc.Name)
	default:
		err = c.nodeErr(ss.env.ServerID, err)
	}
	if code := CodeOf(err); code != apitypes.CodeInternal {
		end.Code = code
	}
	end.Error = err.Error()
	return end
}

// sessionActor reads a shell session's actor as it is right before the
// session starts, and when it must end at the latest: after
// maxExecSeconds, or when the actor's token or browser sign-in expires
// before that (expires).
func (c *Core) sessionActor(ctx context.Context, a Actor) (cur Actor, deadline time.Time, expires bool, err error) {
	changed := errf(apitypes.CodeForbidden, "your access changed before the session started; open it again")
	cur, deadline = a, now().Add(maxExecSeconds*time.Second)
	if a.UserID != 0 || a.TokenID != 0 {
		if cur, err = c.actorNow(ctx, a); err != nil {
			return cur, deadline, false, changed
		}
	}
	if a.SessionID != 0 {
		ends, err := c.store.SessionExpiry(ctx, store.SessionExpiryParams{ID: a.SessionID, Now: now()})
		if err != nil {
			return cur, deadline, false, changed
		}
		if ends.Before(deadline) {
			deadline, expires = ends, true
		}
	}
	if a.TokenID != 0 {
		row, err := c.store.GetTokenByIDWithOwner(ctx, a.TokenID)
		if err != nil {
			return cur, deadline, false, changed
		}
		if t := row.Token.ExpiresAt; t != nil && t.Before(deadline) {
			deadline, expires = *t, true
		}
	}
	return cur, deadline, expires, nil
}

// shellWindow ends a session (ctx, with ErrAccessChanged) when the open
// window of its locked environment (ADR 0044: opened for a while) closes
// and the session's check refuses its actor then. Such a window ends with
// no write, so no lock change asks what is held open: a timer per
// session, armed only while a window is open, fires at its end. Every
// check (at the start and on each lock change) passes the environment as
// it read it to follow, so a window opened, extended or shortened while
// the session runs moves the timer too.
type shellWindow struct {
	c      *Core
	a      Actor
	envID  int64
	ctx    context.Context
	cancel context.CancelCauseFunc

	check func(context.Context, Actor) error
	mu    sync.Mutex
	timer *time.Timer
}

func (c *Core) newShellWindow(ctx context.Context, a Actor, envID int64) *shellWindow {
	w := &shellWindow{c: c, a: a, envID: envID}
	w.ctx, w.cancel = context.WithCancelCause(ctx)
	return w
}

func (w *shellWindow) follow(env store.Environment) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.timer != nil {
		w.timer.Stop()
		w.timer = nil
	}
	if w.ctx.Err() != nil || env.LockedAt == nil || env.OpenUntil == nil || !now().Before(*env.OpenUntil) {
		return
	}
	w.timer = w.c.afterCaught(windowWait(*env.OpenUntil), "checking a shell when its environment's open window closes", func() {

		if err := w.check(w.ctx, w.a); err != nil {
			w.cancel(ErrAccessChanged)
		}
	})
}

func (w *shellWindow) stop() {
	w.mu.Lock()
	if w.timer != nil {
		w.timer.Stop()
	}
	w.mu.Unlock()
	w.cancel(nil)
}

// Root shells on servers (`dock server shell`, ADR 2026-12-16-host-shell).
// Only a person who holds ServersShell opens one, only on a server whose
// switch is on (servers.shell). A session is audited as server.shell when
// it opens, keeps nothing of what was typed or shown, and ends with its
// actor's access, its server's switch, or after maxExecSeconds.

const actionHostShell = "opening a root shell"

var errHostShellOff = errf(apitypes.CodeConflict, "root shells were turned off on this server, so the session was closed")

// HostShell is a root shell session checked and audited, ready to run
// once: Wait runs it. OpenHostShell makes one.
type HostShell struct {
	c     *Core
	actor Actor
	srv   store.Server
	once  sync.Once

	release func()
}

// OpenHostShell checks that the actor may open a root shell on the
// server (a person holding servers.shell, recently confirmed in a
// browser) and that its switch is on, and audits the session.
func (c *Core) OpenHostShell(ctx context.Context, a Actor, server string) (*HostShell, error) {
	srv, err := c.hostShellServer(ctx, a, server)
	if err != nil {
		return nil, err
	}
	closed, err := c.streams.open(a)
	if err != nil {
		return nil, err
	}
	how := "with `dock login --platform`"
	if a.SessionID != 0 {
		how = "from the console"
	}
	c.audit(ctx, a.platform(), "server.shell", nil, nil, "server "+srv.Name, fmt.Sprintf("opened a root shell on server %s %s", srv.Name, how))
	return &HostShell{c: c, actor: a, srv: srv, release: closed}, nil
}

// HostShellTicket checks what OpenHostShell will and returns a ticket for
// the actor's browser to open the shell's WebSocket with.
func (c *Core) HostShellTicket(ctx context.Context, a Actor, server string) (apitypes.HostShellTicket, error) {
	srv, err := c.hostShellServer(ctx, a, server)
	if err != nil {
		return apitypes.HostShellTicket{}, err
	}
	ticket, expires, err := c.execTickets.issue(execTicket{actor: a, server: srv.ID})
	return apitypes.HostShellTicket{Ticket: ticket, ExpiresAt: expires}, err
}

// RedeemHostShellTicket returns the actor a ticket was made for, once, if
// it is for the server and hasn't expired. The session is then opened
// with OpenHostShell as that actor, which checks everything again.
func (c *Core) RedeemHostShellTicket(ctx context.Context, ticket, server string) (Actor, error) {
	found, ok := c.execTickets.take(ticket)
	if !ok || found.server == 0 {
		return Actor{}, errf(apitypes.CodeUnauthorized, "the shell's ticket is unknown, used or expired; open the shell again")
	}
	srv, err := c.loadServer(ctx, server)
	if err != nil || srv.ID != found.server {
		return Actor{}, errf(apitypes.CodeUnauthorized, "the shell's ticket is for another server; open the shell again")
	}
	return found.actor, nil
}

func (c *Core) hostShellServer(ctx context.Context, a Actor, name string) (store.Server, error) {
	if err := mayHostShell(a); err != nil {
		return store.Server{}, err
	}
	if err := a.requireRecent(actionHostShell); err != nil {
		return store.Server{}, err
	}
	srv, err := c.loadServer(ctx, name)
	if err != nil {
		return srv, err
	}
	return srv, hostShellOn(srv)
}

// mayHostShell: a person (a browser session or a platform login) whose
// platform role holds ServersShell. A token an operator made, an org
// token and an agent never are.
func mayHostShell(a Actor) error {
	if err := a.requirePlatform(ServersShell, actionHostShell); err != nil {
		return err
	}
	if a.SessionID == 0 && (!a.platformOnly || a.UserID == 0) {
		return errf(apitypes.CodeForbidden, "%s isn't a person's sign-in; a root shell opens only from the console or with a platform login (`dock login --platform`), never with a token or by an agent", a)
	}
	return nil
}

func hostShellOn(srv store.Server) error {
	if !srv.Shell {
		return conflict("root shells are off on server %s; an operator turns them on with `dock server update %s --shell`", srv.Name, srv.Name)
	}
	return nil
}

// Abandon gives up a session that never ran. It does nothing once Wait
// was called.
func (h *HostShell) Abandon() { h.once.Do(h.release) }

// Wait runs the session connected to stream and blocks until it ended:
// the shell exited, ctx ended (the caller went away), the actor's access
// or the server's switch changed, the control plane stopped or it ran
// past maxExecSeconds. Only the first call runs it.
func (h *HostShell) Wait(ctx context.Context, stream *node.JobStream) apitypes.HostShellEnd {
	end := apitypes.HostShellEnd{Server: h.srv.Name, Error: "the session already ran"}
	h.once.Do(func() {
		defer h.release()
		end = h.wait(ctx, stream)
	})
	return end
}

func (h *HostShell) wait(ctx context.Context, stream *node.JobStream) apitypes.HostShellEnd {
	c := h.c
	end := apitypes.HostShellEnd{Server: h.srv.Name}
	check := func(ctx context.Context, now Actor) error {
		if err := mayHostShell(now); err != nil {
			return err
		}
		srv, err := c.store.GetServer(ctx, h.srv.ID)
		if err != nil {
			return err
		}
		return hostShellOn(srv)
	}
	ctx, unhold := c.hostShells.hold(ctx, h.srv.ID)
	defer unhold()
	ctx, unwatch := c.watched(ctx, h.actor, 0, check)
	defer unwatch()

	cur, deadline, expires, err := c.sessionActor(ctx, h.actor)
	if err == nil {
		err = check(ctx, cur)
	}
	if err != nil {
		end.Code, end.Error = CodeOf(err), err.Error()
		return end
	}
	sctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	defer context.AfterFunc(c.ctx, cancel)()
	if stream.Cut != nil {
		defer context.AfterFunc(sctx, stream.Cut)()
	}

	code, err := caught(c.log, actionHostShell, func() (int, error) {
		rt, err := c.runtimeFor(h.srv.ID)
		if err != nil {
			return 0, err
		}
		image := c.cfg.Backup.ResticImage
		if err := c.jobrun.EnsureImage(sctx, h.srv.ID, rt, image); err != nil {
			return 0, err
		}
		return rt.HostShell(sctx, node.HostShellRequest{Image: image, Labels: node.Labels{ControlPlane: c.install}, Session: rand.Text(), Stream: stream})
	})
	cause := context.Cause(ctx)
	switch {
	case err == nil:
		end.ExitCode = &code
		return end
	case errors.Is(cause, ErrAccessChanged):
		err = errf(apitypes.CodeForbidden, "your access changed while the shell was open, so it was closed")
	case errors.Is(cause, errHostShellOff):
		err = errHostShellOff
	case c.ctx.Err() != nil:
		err = errf(apitypes.CodeServerOffline, "the control plane stopped; open the shell again once it is back")
	case ctx.Err() != nil:
		err = errors.New("the shell's caller went away, so it was closed")
	case errors.Is(sctx.Err(), context.DeadlineExceeded) && expires:
		err = errf(apitypes.CodeForbidden, "your token or sign-in expired while the shell was open, so it was closed")
	case errors.Is(sctx.Err(), context.DeadlineExceeded):
		err = fmt.Errorf("the shell was open for %s, the longest one may be, and was closed", maxExecSeconds*time.Second)
	default:
		err = c.nodeErr(h.srv.ID, err)
	}
	if code := CodeOf(err); code != apitypes.CodeInternal {
		end.Code = code
	}
	end.Error = err.Error()
	return end
}

// hostShells are the root shells open per server, so turning a server's
// switch off (or removing it) ends them at once.
type hostShells struct {
	mu sync.Mutex
	m  map[int64]map[*context.CancelCauseFunc]struct{}
}

func (s *hostShells) hold(ctx context.Context, serverID int64) (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(ctx)
	key := &cancel
	s.mu.Lock()
	if s.m == nil {
		s.m = map[int64]map[*context.CancelCauseFunc]struct{}{}
	}
	if s.m[serverID] == nil {
		s.m[serverID] = map[*context.CancelCauseFunc]struct{}{}
	}
	s.m[serverID][key] = struct{}{}
	s.mu.Unlock()
	return ctx, func() {
		s.mu.Lock()
		delete(s.m[serverID], key)
		if len(s.m[serverID]) == 0 {
			delete(s.m, serverID)
		}
		s.mu.Unlock()
		cancel(nil)
	}
}

func (s *hostShells) end(serverID int64) {
	s.mu.Lock()
	held := s.m[serverID]
	delete(s.m, serverID)
	s.mu.Unlock()
	for cancel := range held {
		(*cancel)(errHostShellOff)
	}
}
