package email

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/alerts/channels"
	"github.com/NordTempo/tempoDock/internal/mail"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Mail that follows something already done (ADR 0079): security notices
// to an account's own address, access requests to the admins who decide
// them, and alerts to an email channel's recipients. Each goes through
// the outbox, outside the transaction of what caused it, and is skipped
// while email isn't set up: the action stands either way.

var errNotSetUp = errors.New("email isn't set up on this Dock; an operator sets it up with `dock email set` or the console's Email page")

func (s *Service) queueNow(ctx context.Context, m Outgoing) (store.EmailOutbox, error) {
	if _, err := s.d.Store.GetEmailSettings(ctx); store.IsNotFound(err) {
		return store.EmailOutbox{}, errNotSetUp
	} else if err != nil {
		return store.EmailOutbox{}, err
	}
	row, err := s.Queue(ctx, s.d.Store.Queries, m)
	if err != nil {
		return row, err
	}
	s.Queued(ctx, row)
	return row, nil
}

// Notice mails u a security notice: what happened to their account, and
// by whom when someone else did it (by, "" for u themself).
func (s *Service) Notice(ctx context.Context, u store.User, what, by string) {
	var account string
	if base := s.d.Host.PublicURL(); base != "" {
		account = base + "/account"
	}
	content, err := mail.NoticeMail(mail.Notice{What: what, By: by, When: now(), Email: u.Email, Account: account, Site: s.d.Host.SiteName()})
	if err == nil {
		_, err = s.queueNow(ctx, Outgoing{Kind: apitypes.EmailNotice, Ref: UserRef(u.ID), To: u.Email, Content: content})
	}
	if err != nil && !errors.Is(err, errNotSetUp) {
		s.d.Log.Warn("email: security notice not queued", "user", u.Email, "err", err)
	}
}

// RequestMail mails access request r, on environment project/environment,
// to the admins who decide it and want such mail.
func (s *Service) RequestMail(ctx context.Context, r store.AccessRequest, project, environment string) {
	base := s.d.Host.PublicURL()
	if base == "" {
		return
	}
	if _, err := s.d.Store.GetEmailSettings(ctx); err != nil {
		return
	}
	admins, err := s.d.Store.ListRequestDeciders(ctx, r.OrgID)
	if err != nil || len(admins) == 0 {
		return
	}
	o, err := s.d.Store.GetOrg(ctx, r.OrgID)
	if err != nil {
		return
	}
	content, err := mail.RequestMail(mail.Request{
		ID: r.ID, Title: r.Title, Org: cmp.Or(o.Name, o.Slug), Project: project, Environment: environment,
		RequestedBy: r.RequestedBy, Reason: r.Reason, Expires: r.ExpiresAt,
		URL: base + "/" + o.Slug + "/inbox", Account: base + "/account", Site: s.d.Host.SiteName(),
	})
	if err != nil {
		s.d.Log.Error("email: render an access request", "err", err)
		return
	}
	for _, u := range admins {
		if _, err := s.queueNow(ctx, Outgoing{Kind: apitypes.EmailAccessRequest, OrgID: r.OrgID, Ref: "request:" + strconv.FormatInt(r.ID, 10), To: u.Email, Content: content}); err != nil {
			s.d.Log.Warn("email: access request not queued", "to", u.Email, "err", err)
		}
	}
}

// MailChannel queues alert notification n to each of email channel ch's
// recipients. The channel's status is its mails' outcome.
func (s *Service) MailChannel(ctx context.Context, ch store.AlertChannel, n apitypes.AlertNotification) {
	cfg, err := s.d.Channels.Open(ch)
	if err == nil && len(cfg.To) == 0 {
		err = fmt.Errorf("alert channel %s has no recipients; remove it and add it again", ch.Name)
	}
	if err != nil {
		s.d.Channels.Failed(ctx, ch.ID, err)
		return
	}
	subject, text := channels.EmailText(n)
	var org int64
	if ch.OrgID != nil {
		org = *ch.OrgID
	}
	for _, to := range cfg.To {
		m := Outgoing{Kind: apitypes.EmailAlert, OrgID: org, Ref: "channel:" + strconv.FormatInt(ch.ID, 10), To: to, Content: mail.Content{Subject: subject, Text: text}}
		if _, err := s.queueNow(ctx, m); err != nil {
			s.d.Channels.Failed(ctx, ch.ID, err)
			return
		}
	}
}

// SendNow sends content to the addresses to at once, skipping the
// outbox, and returns how it went; the outcome is the server's status.
func (s *Service) SendNow(ctx context.Context, to []string, content mail.Content) error {
	srv, ok, err := s.server(ctx)
	if err != nil {
		return err
	}
	if !ok {
		return errNotSetUp
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	addrs := make([]mail.Address, len(to))
	for i, a := range to {
		addrs[i] = mail.Address{Address: a}
	}
	var sendErr error
	msg := mail.Message{From: srv.from, ReplyTo: srv.replyTo, To: addrs, Content: content}
	if err := mail.Send(ctx, s.dial, srv.server, []mail.Message{msg}, func(_ int, err error) { sendErr = err }); err != nil {
		s.serverFailed(ctx, err)
		return err
	}
	s.serverOK(ctx)
	return sendErr
}

// AdoptServer makes legacy, an email channel's own SMTP server from
// before ADR 0079, the platform's.
func (s *Service) AdoptServer(ctx context.Context, legacy channels.LegacySMTP) error {
	from, err := mail.ParseAddress(legacy.From)
	if err != nil {
		return err
	}
	sec, port := apitypes.EmailStartTLS, cmp.Or(legacy.Port, 587)
	if port == 465 {
		sec = apitypes.EmailTLS
	}
	password := []byte{}
	if legacy.Username != "" && legacy.Password != "" {
		if password, err = s.d.Box.Seal([]byte(legacy.Password), s.d.SealedPassword.AAD()); err != nil {
			return err
		}
	}
	return s.d.Store.SetEmailSettings(ctx, store.SetEmailSettingsParams{
		Host: legacy.Host, Port: int64(port), Security: string(sec), Username: legacy.Username, Password: password,
		FromAddr: from.Address, FromName: from.Name, UpdatedBy: "system", UpdatedAt: now(),
	})
}
