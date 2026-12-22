// Package email is Dock's own email (ADR 0079). Operators set the
// platform's SMTP server once (`dock email set`, the console's Email
// page); every mail Dock sends goes through it, by the outbox. Orgs don't
// set a sender of their own.
//
// Core authorizes and audits; a Service never sees an Actor.
package email

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/alerts/channels"
	"github.com/NordTempo/tempoDock/internal/datapanel"
	"github.com/NordTempo/tempoDock/internal/egress"
	"github.com/NordTempo/tempoDock/internal/mail"
	"github.com/NordTempo/tempoDock/internal/secrets"
	"github.com/NordTempo/tempoDock/internal/store"
)

const defaultFromName = "Tempo Dock"

// Host is what a Service needs from the rest of Dock.
type Host interface {
	// PublicURL is the console's address, "" while it has none.
	PublicURL() string
	// SiteName names this Dock in a mail's text.
	SiteName() string
	// Publish sends an event to the operators, and to orgID's admins
	// when it is set.
	Publish(orgID *int64, ev apitypes.Event)
}

// Deps is what New needs.
type Deps struct {
	Store *store.Store
	Log   *slog.Logger
	Host  Host
	// Box, SealedPassword and SealedBody seal the SMTP password and each
	// queued mail (ADR 0041).
	Box            *secrets.Box
	SealedPassword secrets.Column
	SealedBody     secrets.Column
	// Channels gets the outcome of each alert channel's mail.
	Channels *channels.Service
	// Ctx is the daemon's life: the sender stops with it. Go starts the
	// sender and Safely runs each of its passes, both recovering a panic.
	Ctx    context.Context
	Go     func(what string, fn func())
	Safely func(what string, fn func())
}

// Service is Dock's email. Build it with New; it sends once Start ran.
type Service struct {
	d Deps

	mu      sync.Mutex
	sending bool
	started bool
	kick    chan struct{}

	recent []time.Time

	pubMu sync.Mutex

	guard *egress.Guard
	dial  mail.Dialer
}

// New returns a Service that queues mail but doesn't send it yet.
func New(d Deps) *Service {
	g := &egress.Guard{What: "email"}
	g.AllowLoopback(true)
	return &Service{
		d:     d,
		kick:  make(chan struct{}, 1),
		guard: g,
		dial:  (&net.Dialer{Control: g.Control, Timeout: 15 * time.Second}).DialContext,
	}
}

type smtpServer struct {
	server  mail.Server
	from    mail.Address
	replyTo *mail.Address
}

func (s *Service) smtp(ctx context.Context) (out smtpServer, ok bool, err error) {
	st, err := s.d.Store.GetEmailSettings(ctx)
	if store.IsNotFound(err) {
		return out, false, nil
	}
	if err != nil {
		return out, false, err
	}
	out.server = mail.Server{Host: st.Host, Port: int(st.Port), Security: mail.Security(st.Security), Username: st.Username}
	if len(st.Password) > 0 {
		pw, err := s.d.Box.Open(st.Password, s.d.SealedPassword.AAD())
		if err != nil {
			return out, false, fmt.Errorf("open the SMTP password: %w; set it again with `dock email set`", err)
		}
		out.server.Password = string(pw)
	}
	out.from = mail.Address{Name: cmp.Or(st.FromName, defaultFromName), Address: st.FromAddr}
	if st.ReplyTo != "" {
		if out.replyTo, err = mail.ParseAddress(st.ReplyTo); err != nil {
			return out, false, err
		}
	}
	return out, true, nil
}

// Settings is the platform's SMTP server and how sending goes.
func (s *Service) Settings(ctx context.Context) (apitypes.EmailSettings, error) {
	out := apitypes.EmailSettings{LinksURL: s.d.Host.PublicURL()}
	st, err := s.d.Store.GetEmailSettings(ctx)
	switch {
	case store.IsNotFound(err):
	case err != nil:
		return out, err
	default:
		out.Configured = true
		out.Host, out.Port, out.Security, out.Username = st.Host, int(st.Port), apitypes.EmailSecurity(st.Security), st.Username
		out.PasswordSet = len(st.Password) > 0
		out.From, out.FromName, out.ReplyTo = st.FromAddr, cmp.Or(st.FromName, defaultFromName), st.ReplyTo
		out.UpdatedBy, out.UpdatedAt = st.UpdatedBy, &st.UpdatedAt
		out.Status.LastOKAt, out.Status.LastError, out.Status.LastErrorAt = st.LastOkAt, st.LastError, st.LastErrorAt
	}
	n, err := s.d.Store.EmailCounts(ctx, new(now().Add(-24*time.Hour).Unix()))
	if err != nil {
		return out, err
	}
	out.Status.Queued, out.Status.FailedDay = int(n.Queued), int(n.Failed)
	if n.Queued > 0 {
		next, err := s.d.Store.NextEmailAt(ctx)
		if err != nil {
			return out, err
		}
		out.Status.NextAt = new(time.Unix(next, 0).UTC())
	}
	return out, nil
}

// Set sets the platform's SMTP server, recorded as set by by, and says
// what changed for the audit log. Mail waiting for a retry is tried again
// at once, as the fix may be this.
func (s *Service) Set(ctx context.Context, by string, req apitypes.SetEmailRequest) (summary string, err error) {
	host := strings.TrimSpace(req.Host)
	if host == "" || strings.ContainsAny(host, " \t\r\n/:@") && net.ParseIP(host) == nil {
		return "", invalid("SMTP host %q isn't a hostname or an IP address", req.Host)
	}
	if err := s.guard.HostErr(host); err != nil {
		return "", invalid("%s", err.Error())
	}
	sec := req.Security
	switch {
	case sec == "" && req.Port == 465:
		sec = apitypes.EmailTLS
	case sec == "":
		sec = apitypes.EmailStartTLS
	case sec != apitypes.EmailTLS && sec != apitypes.EmailStartTLS:
		return "", invalid("security must be starttls or tls")
	}
	port := req.Port
	if port == 0 {
		port = 587
		if sec == apitypes.EmailTLS {
			port = 465
		}
	}
	from, err := mail.ParseAddress(req.From)
	if err != nil {
		return "", invalid("the From address %q isn't an email address", req.From)
	}
	fromName := strings.TrimSpace(req.FromName)
	if fromName == "" {
		fromName = from.Name
	}
	if strings.ContainsAny(fromName, "\r\n") || len(fromName) > 64 {
		return "", invalid("the From name must be one line of at most 64 characters")
	}
	var replyTo string
	if r := strings.TrimSpace(req.ReplyTo); r != "" {
		addr, err := mail.ParseAddress(r)
		if err != nil {
			return "", invalid("the Reply-To address %q isn't an email address", req.ReplyTo)
		}
		replyTo = addr.Address
	}
	username := strings.TrimSpace(req.Username)
	if strings.ContainsAny(username, "\r\n") {
		return "", invalid("the username must be one line")
	}

	var password []byte
	switch {
	case username == "" || (req.Password != nil && *req.Password == ""):
		password = []byte{}
	case req.Password != nil:
		if password, err = s.d.Box.Seal([]byte(*req.Password), s.d.SealedPassword.AAD()); err != nil {
			return "", err
		}
	}
	n := now()
	err = s.d.Store.Tx(ctx, func(q *store.Queries) error {
		if err := q.SetEmailSettings(ctx, store.SetEmailSettingsParams{
			Host: host, Port: int64(port), Security: string(sec), Username: username, Password: password,
			FromAddr: from.Address, FromName: fromName, ReplyTo: replyTo, UpdatedBy: by, UpdatedAt: n,
		}); err != nil {
			return err
		}
		return q.RetryEmailNow(ctx, store.RetryEmailNowParams{NextAt: n.Unix(), Now: n.Unix()})
	})
	if err != nil {
		return "", err
	}
	s.kickSender()
	return fmt.Sprintf("set Dock's email to send through %s (%s) from %s", net.JoinHostPort(host, fmt.Sprint(port)), sec, from.Address), nil
}

// Remove turns Dock's email off: the settings go, and mail still queued
// is given up on. removed is false when it was off already.
func (s *Service) Remove(ctx context.Context) (removed bool, err error) {
	n, err := s.d.Store.DeleteEmailSettings(ctx)
	if err != nil || n == 0 {
		return false, err
	}
	s.kickSender()
	return true, nil
}

// Test sends a test mail now, from sentBy to to, and says how it went;
// the outcome is the server's status too. It skips the outbox's queue and
// its limits, but is listed with the rest. summary, for the audit log, is
// set once a mail was tried.
func (s *Service) Test(ctx context.Context, sentBy, to string) (out apitypes.EmailTest, summary string, err error) {
	if to == "" {
		return out, "", invalid("say who to send the test to (`dock email test --to ADDRESS`)")
	}
	addr, err := mail.ParseAddress(to)
	if err != nil {
		return out, "", invalid("%q isn't an email address", to)
	}
	st, err := s.d.Store.GetEmailSettings(ctx)
	if store.IsNotFound(err) {
		return out, "", invalid("email isn't set up; set a server first (`dock email set`, or the console's Email page)")
	}
	if err != nil {
		return out, "", err
	}
	content, err := mail.TestMail(mail.Test{SentBy: sentBy, Server: net.JoinHostPort(st.Host, strconv.FormatInt(st.Port, 10)), Site: s.d.Host.SiteName()})
	if err != nil {
		return out, "", err
	}
	sendErr := s.SendNow(ctx, []string{addr.Address}, content)
	out = apitypes.EmailTest{To: addr.Address, OK: sendErr == nil}
	status, summary := apitypes.EmailSent, "sent a test email to "+addr.Address
	if sendErr != nil {
		out.Error, status, summary = sendErr.Error(), apitypes.EmailFailed, fmt.Sprintf("sent a test email to %s; it failed: %s", addr.Address, oneLine(sendErr.Error()))
	}
	n := now().Unix()
	if row, err := s.d.Store.AddEmail(ctx, store.AddEmailParams{
		Kind: string(apitypes.EmailTestKind), ToAddr: addr.Address, Subject: content.Subject, Nonce: newNonce(),
		Status: string(status), NextAt: n, Error: out.Error, CreatedAt: n, DoneAt: &n,
	}); err == nil {
		s.publish(ctx, row.ID)
	} else {
		s.d.Log.Error("email: record a test", "err", err)
	}
	out.Settings, err = s.Settings(ctx)
	return out, summary, err
}

// Log is the latest limit mails, newest first; limit is 50 when out of
// 1 to 200.
func (s *Service) Log(ctx context.Context, limit int) (apitypes.EmailLog, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.d.Store.ListEmail(ctx, int64(limit))
	if err != nil {
		return apitypes.EmailLog{}, err
	}
	out := apitypes.EmailLog{Deliveries: make([]apitypes.EmailDelivery, len(rows))}
	for i, r := range rows {
		out.Deliveries[i] = toDelivery(store.EmailOutbox{
			ID: r.ID, Kind: r.Kind, Ref: r.Ref, ToAddr: r.ToAddr, Subject: r.Subject, Status: r.Status,
			Attempts: r.Attempts, NextAt: r.NextAt, Error: r.Error, CreatedAt: r.CreatedAt, DoneAt: r.DoneAt,
		}, r.Org)
	}
	return out, nil
}

func (s *Service) serverOK(ctx context.Context) {
	if err := s.d.Store.SetEmailOK(ctx, new(now())); err != nil {
		s.d.Log.Error("email: record the server's status", "err", err)
	}
}

func (s *Service) serverFailed(ctx context.Context, cause error) {
	if err := s.d.Store.SetEmailError(ctx, store.SetEmailErrorParams{LastError: oneLine(cause.Error()), LastErrorAt: new(now())}); err != nil {
		s.d.Log.Error("email: record the server's status", "err", err)
	}
}

type refusedError struct{ why string }

func (e refusedError) Error() string { return e.why }

// Refused reports whether Queue turned a mail down for a limit; its
// message says what to do instead.
func Refused(err error) bool {
	_, ok := errors.AsType[refusedError](err)
	return ok
}

func invalid(format string, args ...any) error {
	return datapanel.Errorf(apitypes.CodeValidation, format, args...)
}

func oneLine(s string) string { return strings.NewReplacer("\r", " ", "\n", " ").Replace(s) }

func now() time.Time { return time.Now().UTC() }
