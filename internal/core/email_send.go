package core

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/egress"
	"github.com/NordTempo/tempoDock/internal/mail"
	"github.com/NordTempo/tempoDock/internal/store"
)

// The outbox (ADR 0079). A mail is a row in email_outbox, inserted with
// what caused it (an invite and its mail commit together), so the request
// never waits on SMTP. The sender is one goroutine that runs only while
// mail is due: an insert kicks it, it sends what is due over one
// connection, and with only retries left it waits on one timer for the
// earliest; with nothing queued it exits. Queued mail survives restarts:
// Start kicks it once.

var emailBackoff = []time.Duration{30 * time.Second, 2 * time.Minute, 10 * time.Minute, 30 * time.Minute, 2 * time.Hour}

const (
	emailMaxQueued    = 1000
	emailMaxQueuedOrg = 100

	emailPerAddress = 10

	emailPerMinute = 60

	emailBatch = 20

	emailTimeout = time.Minute

	emailKeep = 30 * 24 * time.Hour
)

type emailState struct {
	mu      sync.Mutex
	sending bool

	started bool
	kick    chan struct{}

	recent []time.Time

	guard *egress.Guard
	dial  mail.Dialer
}

func newEmailState() emailState {
	g := &egress.Guard{What: "email"}
	g.AllowLoopback(true)
	return emailState{
		kick:  make(chan struct{}, 1),
		guard: g,
		dial:  (&net.Dialer{Control: g.Control, Timeout: 15 * time.Second}).DialContext,
	}
}

type outgoing struct {
	kind    apitypes.EmailKind
	orgID   int64
	ref     string
	to      string
	content mail.Content
}

func (c *Core) queueEmail(ctx context.Context, q *store.Queries, m outgoing) (store.EmailOutbox, error) {
	n := now()
	counts, err := q.CountQueuedEmail(ctx, orgRef(m.orgID))
	if err != nil {
		return store.EmailOutbox{}, err
	}
	if counts.Total >= emailMaxQueued || (m.orgID != 0 && counts.Org >= emailMaxQueuedOrg) {
		return store.EmailOutbox{}, errEmailRefused{"too many emails are waiting to be sent; send the link yourself, and ask an operator to check the console's Email page"}
	}

	limited := m.kind != apitypes.EmailNotice && m.kind != apitypes.EmailAlert
	sent, err := q.CountEmailTo(ctx, store.CountEmailToParams{ToAddr: m.to, Since: n.Add(-time.Hour).Unix()})
	if err != nil {
		return store.EmailOutbox{}, err
	}
	if limited && sent >= emailPerAddress {
		return store.EmailOutbox{}, errEmailRefused{m.to + " got " + strconv.Itoa(emailPerAddress) + " emails from Dock in the last hour; send the link yourself, or try again later"}
	}
	body, err := json.Marshal(m.content)
	if err != nil {
		return store.EmailOutbox{}, err
	}
	nonce := newNonce()
	sealed, err := c.box.Seal(body, sealedEmailBody.AAD(nonce))
	if err != nil {
		return store.EmailOutbox{}, err
	}
	return q.AddEmail(ctx, store.AddEmailParams{
		Kind: string(m.kind), OrgID: orgRef(m.orgID), Ref: m.ref, ToAddr: m.to, Subject: m.content.Subject,
		Nonce: nonce, Body: sealed, Status: string(apitypes.EmailQueued), NextAt: n.Unix(), CreatedAt: n.Unix(),
	})
}

func (c *Core) emailQueued(ctx context.Context, row store.EmailOutbox) {
	c.publishEmail(ctx, row)
	c.kickEmail()
}

func newNonce() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func (c *Core) kickEmail() {
	c.email.mu.Lock()
	defer c.email.mu.Unlock()
	switch {
	case !c.email.started:
	case c.email.sending:
		select {
		case c.email.kick <- struct{}{}:
		default:
		}
	case c.ctx.Err() == nil:
		c.email.sending = true
		c.wg.Add(1)
		c.goCaught("sending email", func() { c.sendEmails() })
	}
}

func (c *Core) sendEmails() {
	defer c.wg.Done()
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	for {

		next, err := caught(c.log, "a pass of the email sender", func() (time.Time, error) { return c.emailPass(c.ctx) })
		if c.ctx.Err() != nil {
			return
		}
		if err != nil {
			c.log.Error("email: send", "err", err)
			next = now().Add(time.Minute)
		}
		if next.IsZero() {
			if c.stopEmail() {
				return
			}
			continue
		}
		if wait := time.Until(next); wait > 0 {
			timer.Reset(wait)
			select {
			case <-c.ctx.Done():
				timer.Stop()
				return
			case <-c.email.kick:
				timer.Stop()
			case <-timer.C:
			}
		}
	}
}

func (c *Core) stopEmail() bool {
	c.email.mu.Lock()
	defer c.email.mu.Unlock()
	select {
	case <-c.email.kick:
		return false
	default:
		c.email.sending = false
		return true
	}
}

func (c *Core) emailPass(ctx context.Context) (time.Time, error) {
	n := now()
	room := c.email.room(n)
	if room == 0 {
		return c.email.recent[0].Add(time.Minute), nil
	}
	rows, err := c.store.ListDueEmail(ctx, store.ListDueEmailParams{Now: n.Unix(), Lim: int64(min(room, emailBatch))})
	if err != nil {
		return time.Time{}, err
	}
	if len(rows) == 0 {
		next, err := c.store.NextEmailAt(ctx)
		if err != nil || next == 0 {
			return time.Time{}, err
		}
		return time.Unix(next, 0), nil
	}
	srv, ok, err := c.loadEmailServer(ctx)
	if err != nil {
		return time.Time{}, err
	}
	if !ok {
		for _, r := range rows {
			c.emailDone(ctx, r, apitypes.EmailFailed, "email isn't set up on this Dock any more")
		}
		return n, nil
	}
	msgs := make([]mail.Message, 0, len(rows))
	sending := make([]store.EmailOutbox, 0, len(rows))
	for _, r := range rows {
		var content mail.Content
		plain, err := c.box.Open(r.Body, sealedEmailBody.AAD(r.Nonce))
		if err == nil {
			err = json.Unmarshal(plain, &content)
		}
		if err != nil {
			c.emailDone(ctx, r, apitypes.EmailFailed, "its body doesn't open: "+err.Error())
			continue
		}
		msgs = append(msgs, mail.Message{From: srv.from, ReplyTo: srv.replyTo, To: []mail.Address{{Address: r.ToAddr}}, Content: content})
		sending = append(sending, r)
	}
	if len(msgs) == 0 {
		return n, nil
	}
	sctx, cancel := context.WithTimeout(ctx, emailTimeout)
	defer cancel()
	tried, ok := 0, false
	connErr := mail.Send(sctx, c.email.dial, srv.server, msgs, func(i int, err error) {
		tried = i + 1
		c.email.recent = append(c.email.recent, now())
		if !ok {

			ok = true
			c.emailServerOK(ctx)
		}
		c.emailOutcome(ctx, sending[i], err)
	})
	if connErr != nil {
		c.emailServerFailed(ctx, connErr)
		for _, r := range sending[tried:] {
			c.emailOutcome(ctx, r, connErr)
		}
	}
	return n, nil
}

func (e *emailState) room(n time.Time) int {
	i := 0
	for i < len(e.recent) && n.Sub(e.recent[i]) >= time.Minute {
		i++
	}
	e.recent = e.recent[i:]
	return max(emailPerMinute-len(e.recent), 0)
}

func (c *Core) emailOutcome(ctx context.Context, r store.EmailOutbox, err error) {
	if err == nil {
		c.emailDone(ctx, r, apitypes.EmailSent, "")
		return
	}
	msg := oneLine(err.Error())
	if mail.Permanent(err) || int(r.Attempts) >= len(emailBackoff) {
		c.emailDone(ctx, r, apitypes.EmailFailed, msg)
		return
	}
	row, rerr := c.store.RetryEmail(ctx, store.RetryEmailParams{Error: msg, NextAt: now().Add(emailBackoff[r.Attempts]).Unix(), ID: r.ID})
	if rerr != nil {
		if !store.IsNotFound(rerr) {
			c.log.Error("email: record a retry", "id", r.ID, "err", rerr)
		}
		return
	}
	c.publishEmail(ctx, row)
}

func (c *Core) emailDone(ctx context.Context, r store.EmailOutbox, status apitypes.EmailState, msg string) {
	row, err := c.store.FinishEmail(ctx, store.FinishEmailParams{Status: string(status), Error: msg, DoneAt: new(now().Unix()), ID: r.ID})
	if err != nil {
		if !store.IsNotFound(err) {
			c.log.Error("email: record the outcome", "id", r.ID, "err", err)
		}
		return
	}
	if status == apitypes.EmailFailed {
		c.log.Warn("email: gave up", "id", r.ID, "kind", r.Kind, "err", msg)
	}

	if id, ok := strings.CutPrefix(r.Ref, "channel:"); ok {
		if ch, err := strconv.ParseInt(id, 10, 64); err == nil {
			if status == apitypes.EmailSent {
				c.channels.Sent(ctx, ch)
			} else {
				c.channels.Failed(ctx, ch, errors.New(msg))
			}
		}
	}
	c.publishEmail(ctx, row)
}

func (c *Core) publishEmail(ctx context.Context, r store.EmailOutbox) {
	var org string
	if r.OrgID != nil {
		if o, err := c.store.GetOrg(ctx, *r.OrgID); err == nil {
			org = o.Slug
		}
	}
	d := toDelivery(r, org)
	ev := apitypes.Event{Type: apitypes.EventEmail, Email: &d}
	if r.OrgID != nil {
		c.bus.publish(busEvent{orgID: *r.OrgID, adminsOnly: true, ev: ev})
	}
	c.bus.publish(busEvent{serverStats: true, ev: ev})
}

func toDelivery(r store.EmailOutbox, org string) apitypes.EmailDelivery {
	d := apitypes.EmailDelivery{
		ID: r.ID, Kind: apitypes.EmailKind(r.Kind), To: r.ToAddr, Subject: r.Subject, Org: org,
		Status: apitypes.EmailState(r.Status), Attempts: int(r.Attempts), Error: r.Error, CreatedAt: time.Unix(r.CreatedAt, 0).UTC(),
	}
	if id, ok := strings.CutPrefix(r.Ref, "invite:"); ok {
		d.Invite, _ = strconv.ParseInt(id, 10, 64)
	}
	if r.Status == string(apitypes.EmailQueued) {
		d.NextAt = new(time.Unix(r.NextAt, 0).UTC())
	}
	if r.DoneAt != nil {
		d.DoneAt = new(time.Unix(*r.DoneAt, 0).UTC())
	}
	return d
}

func (c *Core) pruneEmail(ctx context.Context, n time.Time) (int64, error) {
	return c.store.DeleteOldEmail(ctx, new(n.Add(-emailKeep).Unix()))
}
