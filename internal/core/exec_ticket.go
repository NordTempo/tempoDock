package core

import (
	"context"
	"crypto/rand"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// Exec tickets (ADR 0111): a browser can't send a bearer token with a
// WebSocket, and a WebSocket authenticated by the session cookie could be
// opened by any page (browsers don't apply CORS to them). So the UI asks
// for a ticket with an ordinary CSRF-guarded call, and the socket presents
// it: good once, for a short while, for the person and service it was
// made for. Tickets live in memory; a daemon restart drops them.

const maxExecTickets = 256

type execTickets struct {
	mu sync.Mutex
	m  map[string]execTicket
}

type execTicket struct {
	actor   Actor
	service int64
	// server is set instead of service for a root shell's ticket.
	server int64

	release int64
	expires time.Time
}

// ExecTicket checks what OpenExec will (admin on the environment, the
// lock, a running container) and returns a ticket for the actor's
// session in the service.
func (c *Core) ExecTicket(ctx context.Context, a Actor, ref ServiceRef) (apitypes.ExecTicket, error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeAdmin, "opening a shell")
	if err != nil {
		return apitypes.ExecTicket{}, err
	}
	rel, err := c.execRelease(ctx, ss)
	if err != nil {
		return apitypes.ExecTicket{}, err
	}
	ticket, expires, err := c.execTickets.issue(execTicket{actor: a, service: ss.svc.ID, release: rel.ID})
	if err != nil {
		return apitypes.ExecTicket{}, err
	}
	return apitypes.ExecTicket{Ticket: ticket, ExpiresAt: expires, Container: shortID(rel.ContainerID), Release: rel.Number}, nil
}

func (t *execTickets) issue(v execTicket) (string, time.Time, error) {
	at := now()
	t.mu.Lock()
	defer t.mu.Unlock()
	for k, old := range t.m {
		if !at.Before(old.expires) {
			delete(t.m, k)
		}
	}
	if len(t.m) >= maxExecTickets {
		return "", time.Time{}, errf(apitypes.CodeRateLimited, "too many shells are being opened at once; try again in a minute")
	}
	if t.m == nil {
		t.m = map[string]execTicket{}
	}
	ticket := rand.Text()
	v.expires = at.Add(apitypes.ExecTicketSeconds * time.Second)
	t.m[ticket] = v
	return ticket, v.expires, nil
}

func (t *execTickets) take(ticket string) (execTicket, bool) {
	t.mu.Lock()
	found, ok := t.m[ticket]
	delete(t.m, ticket)
	t.mu.Unlock()
	return found, ok && now().Before(found.expires)
}

// RedeemExecTicket returns the actor a ticket was made for, once, if it
// is for ref's service and hasn't expired, and the ID of the release it
// named. The session is then opened with OpenExec as that actor, which
// checks everything again; a session in another release (a deploy in
// between) is refused by the caller (Exec.Release).
func (c *Core) RedeemExecTicket(ctx context.Context, ticket string, ref ServiceRef) (Actor, int64, error) {
	found, ok := c.execTickets.take(ticket)
	if !ok || found.service == 0 {
		return Actor{}, 0, errf(apitypes.CodeUnauthorized, "the shell's ticket is unknown, used or expired; open the shell again")
	}
	ss, err := c.loadService(ctx, found.actor.OrgID, ref)
	if err != nil || ss.svc.ID != found.service {
		return Actor{}, 0, errf(apitypes.CodeUnauthorized, "the shell's ticket is for another service; open the shell again")
	}
	if rel, err := c.store.GetActiveRelease(ctx, ss.svc.ID); err != nil || rel.ID != found.release {
		return Actor{}, 0, conflict("a deploy replaced %s's container since the shell was asked for; open it again", ss.svc.Name)
	}
	return found.actor, found.release, nil
}
