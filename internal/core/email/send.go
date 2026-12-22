package email

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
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

var backoff = []time.Duration{30 * time.Second, 2 * time.Minute, 10 * time.Minute, 30 * time.Minute, 2 * time.Hour}

const (
	maxQueued    = 1000
	maxQueuedOrg = 100

	perAddress = 10

	perMinute = 60

	batch = 20

	timeout = time.Minute

	keep = 30 * 24 * time.Hour
)

// Outgoing is a mail to queue: Kind and Ref say what it is for (Ref is
// UserRef, InviteRef, ...), OrgID the org it is sent for (0 for none).
type Outgoing struct {
	Kind    apitypes.EmailKind
	OrgID   int64
	Ref     string
	To      string
	Content mail.Content
}

// UserRef is the Ref of mail about user id's account.
func UserRef(id int64) string { return "user:" + strconv.FormatInt(id, 10) }

// InviteRef is the Ref of invite id's mail.
func InviteRef(id int64) string { return "invite:" + strconv.FormatInt(id, 10) }

// Queue adds m to the outbox in q, the transaction of what caused it,
// unless a limit refuses it (Refused). Call Queued once q committed.
func (s *Service) Queue(ctx context.Context, q *store.Queries, m Outgoing) (store.EmailOutbox, error) {
	n := now()
	counts, err := q.CountQueuedEmail(ctx, orgRef(m.OrgID))
	if err != nil {
		return store.EmailOutbox{}, err
	}
	if counts.Total >= maxQueued || (m.OrgID != 0 && counts.Org >= maxQueuedOrg) {
		return store.EmailOutbox{}, refusedError{"too many emails are waiting to be sent; send the link yourself, and ask an operator to check the console's Email page"}
	}

	limited := m.Kind != apitypes.EmailNotice && m.Kind != apitypes.EmailAlert
	sent, err := q.CountEmailTo(ctx, store.CountEmailToParams{ToAddr: m.To, Since: n.Add(-time.Hour).Unix()})
	if err != nil {
		return store.EmailOutbox{}, err
	}
	if limited && sent >= perAddress {
		return store.EmailOutbox{}, refusedError{m.To + " got " + strconv.Itoa(perAddress) + " emails from Dock in the last hour; send the link yourself, or try again later"}
	}
	body, err := json.Marshal(m.Content)
	if err != nil {
		return store.EmailOutbox{}, err
	}
	nonce := newNonce()
	sealed, err := s.d.Box.Seal(body, s.d.SealedBody.AAD(nonce))
	if err != nil {
		return store.EmailOutbox{}, err
	}
	return q.AddEmail(ctx, store.AddEmailParams{
		Kind: string(m.Kind), OrgID: orgRef(m.OrgID), Ref: m.Ref, ToAddr: m.To, Subject: m.Content.Subject,
		Nonce: nonce, Body: sealed, Status: string(apitypes.EmailQueued), NextAt: n.Unix(), CreatedAt: n.Unix(),
	})
}

// Queued announces a mail Queue added and wakes the sender.
func (s *Service) Queued(ctx context.Context, row store.EmailOutbox) {
	s.publish(ctx, row.ID)
	s.kickSender()
}

// Start lets the sender run, and kicks it once for mail queued before.
func (s *Service) Start() {
	s.mu.Lock()
	s.started = true
	s.mu.Unlock()
	s.kickSender()
}

// Prune deletes mail done more than 30 days before n, and says how many.
func (s *Service) Prune(ctx context.Context, n time.Time) (int64, error) {
	return s.d.Store.DeleteOldEmail(ctx, new(n.Add(-keep).Unix()))
}

func newNonce() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func orgRef(org int64) *int64 {
	if org == 0 {
		return nil
	}
	return &org
}

func (s *Service) kickSender() {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case !s.started:
	case s.sending:
		select {
		case s.kick <- struct{}{}:
		default:
		}
	case s.d.Ctx.Err() == nil:
		s.sending = true
		s.d.Go("sending email", s.send)
	}
}

var errPassPanicked = errors.New("a pass of the email sender failed on a bug in Dock")

func (s *Service) send() {
	ctx := s.d.Ctx
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	for {
		next, err := time.Time{}, errPassPanicked
		s.d.Safely("a pass of the email sender", func() { next, err = s.pass(ctx) })
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			s.d.Log.Error("email: send", "err", err)
			next = now().Add(time.Minute)
		}
		if next.IsZero() {
			if s.stop() {
				return
			}
			continue
		}
		if wait := time.Until(next); wait > 0 {
			timer.Reset(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-s.kick:
				timer.Stop()
			case <-timer.C:
			}
		}
	}
}

func (s *Service) stop() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case <-s.kick:
		return false
	default:
		s.sending = false
		return true
	}
}

func (s *Service) pass(ctx context.Context) (time.Time, error) {
	n := now()
	room := s.room(n)
	if room == 0 {
		return s.recent[0].Add(time.Minute), nil
	}
	rows, err := s.d.Store.ListDueEmail(ctx, store.ListDueEmailParams{Now: n.Unix(), Lim: int64(min(room, batch))})
	if err != nil {
		return time.Time{}, err
	}
	if len(rows) == 0 {
		next, err := s.d.Store.NextEmailAt(ctx)
		if err != nil || next == 0 {
			return time.Time{}, err
		}
		return time.Unix(next, 0), nil
	}
	srv, ok, err := s.smtp(ctx)
	if err != nil {
		return time.Time{}, err
	}
	if !ok {
		for _, r := range rows {
			s.done(ctx, r, apitypes.EmailFailed, "email isn't set up on this Dock any more")
		}
		return n, nil
	}
	msgs := make([]mail.Message, 0, len(rows))
	sending := make([]store.EmailOutbox, 0, len(rows))
	for _, r := range rows {
		var content mail.Content
		plain, err := s.d.Box.Open(r.Body, s.d.SealedBody.AAD(r.Nonce))
		if err == nil {
			err = json.Unmarshal(plain, &content)
		}
		if err != nil {
			s.done(ctx, r, apitypes.EmailFailed, "its body doesn't open: "+err.Error())
			continue
		}
		msgs = append(msgs, mail.Message{From: srv.from, ReplyTo: srv.replyTo, To: []mail.Address{{Address: r.ToAddr}}, Content: content})
		sending = append(sending, r)
	}
	if len(msgs) == 0 {
		return n, nil
	}
	sctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	tried, ok := 0, false
	connErr := mail.Send(sctx, s.dial, srv.server, msgs, func(i int, err error) {
		tried = i + 1
		s.recent = append(s.recent, now())
		if !ok {
			ok = true
			s.serverOK(ctx)
		}
		s.outcome(ctx, sending[i], err)
	})
	if connErr != nil {
		s.serverFailed(ctx, connErr)
		for _, r := range sending[tried:] {
			s.outcome(ctx, r, connErr)
		}
	}
	return n, nil
}

func (s *Service) room(n time.Time) int {
	i := 0
	for i < len(s.recent) && n.Sub(s.recent[i]) >= time.Minute {
		i++
	}
	s.recent = s.recent[i:]
	return max(perMinute-len(s.recent), 0)
}

func (s *Service) outcome(ctx context.Context, r store.EmailOutbox, err error) {
	if err == nil {
		s.done(ctx, r, apitypes.EmailSent, "")
		return
	}
	msg := oneLine(err.Error())
	if mail.Permanent(err) || int(r.Attempts) >= len(backoff) {
		s.done(ctx, r, apitypes.EmailFailed, msg)
		return
	}
	row, rerr := s.d.Store.RetryEmail(ctx, store.RetryEmailParams{Error: msg, NextAt: now().Add(backoff[r.Attempts]).Unix(), ID: r.ID})
	if rerr != nil {
		if !store.IsNotFound(rerr) {
			s.d.Log.Error("email: record a retry", "id", r.ID, "err", rerr)
		}
		return
	}
	s.publish(ctx, row.ID)
}

func (s *Service) done(ctx context.Context, r store.EmailOutbox, status apitypes.EmailState, msg string) {
	row, err := s.d.Store.FinishEmail(ctx, store.FinishEmailParams{Status: string(status), Error: msg, DoneAt: new(now().Unix()), ID: r.ID})
	if err != nil {
		if !store.IsNotFound(err) {
			s.d.Log.Error("email: record the outcome", "id", r.ID, "err", err)
		}
		return
	}
	if status == apitypes.EmailFailed {
		s.d.Log.Warn("email: gave up", "id", r.ID, "kind", r.Kind, "err", msg)
	}

	if id, ok := strings.CutPrefix(r.Ref, "channel:"); ok {
		if ch, err := strconv.ParseInt(id, 10, 64); err == nil {
			if status == apitypes.EmailSent {
				s.d.Channels.Sent(ctx, ch)
			} else {
				s.d.Channels.Failed(ctx, ch, errors.New(msg))
			}
		}
	}
	s.publish(ctx, row.ID)
}

// publish announces mail id as the outbox has it now. Subscribers keep the
// last state they get, and the request that queued a mail and the sender
// announce it in either order: read under pubMu, no event is older than
// the one before it. The mail is queued or sent by then, so it is announced
// even if ctx is canceled.
func (s *Service) publish(ctx context.Context, id int64) {
	ctx = context.WithoutCancel(ctx)
	s.pubMu.Lock()
	defer s.pubMu.Unlock()
	r, err := s.d.Store.GetEmail(ctx, id)
	if err != nil {
		if !store.IsNotFound(err) {
			s.d.Log.Error("email: announce a mail", "id", id, "err", err)
		}
		return
	}
	var org string
	if r.OrgID != nil {
		if o, err := s.d.Store.GetOrg(ctx, *r.OrgID); err == nil {
			org = o.Slug
		}
	}
	d := toDelivery(r, org)
	s.d.Host.Publish(r.OrgID, apitypes.Event{Type: apitypes.EventEmail, Email: &d})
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
