// Package sso talks to the platform's identity providers (ADR 0058,
// 0065, 0081): OpenID Connect discovery, the named providers' issuers,
// the authorization code flow's URLs and the answers that say who signed
// in. Core keeps what a sign-in does to Dock's accounts and sessions.
package sso

import (
	"cmp"
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/datapanel"
	"github.com/NordTempo/tempoDock/internal/store"
)

func now() time.Time { return time.Now().UTC() }

func errf(code apitypes.ErrorCode, format string, args ...any) error {
	return datapanel.Errorf(code, format, args...)
}

func invalid(format string, args ...any) error {
	return errf(apitypes.CodeValidation, format, args...)
}

const (
	timeout = 10 * time.Second

	logoutTimeout = 3 * time.Second

	maxResponse = 1 << 20
)

// Client talks to identity providers. Tests point GitHub and Microsoft
// at fakes.
type Client struct {
	http      *http.Client
	GitHub    GitHubEndpoints
	Microsoft string
}

// New returns a Client for the real providers.
func New() Client {
	return Client{
		http:      &http.Client{Timeout: timeout, Transport: limitedTransport{http.DefaultTransport}},
		GitHub:    githubDotCom,
		Microsoft: microsoftDotCom,
	}
}

type limitedTransport struct{ next http.RoundTripper }

// RoundTrip sends r and limits the response's body.
func (t limitedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := t.next.RoundTrip(r)
	if err == nil {
		resp.Body = limitedBody{io.LimitReader(resp.Body, maxResponse), resp.Body}
	}
	return resp, err
}

type limitedBody struct {
	io.Reader
	io.Closer
}

// Flow is a sign-in waiting for the provider's answer: the provider it
// started with, its secrets, the hash of the browser's binding and where
// to land.
type Flow struct {
	ProviderID int64

	Kind   string
	Issuer string

	// Provider is nil for GitHub, which has no OpenID Connect.
	Provider *oidc.Provider
	Nonce    string
	Verifier string

	Binding string
	To      string

	// Confirm is a step-up: the answer must come from a new sign-in.
	Confirm bool
	Started time.Time
}

// Context carries the Client's HTTP client for oauth2 and oidc calls.
func (c Client) Context(ctx context.Context) context.Context {
	return oidc.ClientContext(ctx, c.http)
}

// Discover reads the issuer's OpenID Connect discovery document.
func (c Client) Discover(ctx context.Context, log *slog.Logger, issuer string) (*oidc.Provider, error) {
	p, err := oidc.NewProvider(oidc.ClientContext(ctx, c.http), issuer)
	if err != nil {
		log.Warn("sso: discovery failed", "issuer", issuer, "err", err)
		return nil, invalid("couldn't read the OpenID Connect discovery document of %s; check the issuer URL (Dock reads %s/.well-known/openid-configuration and its issuer must match exactly) and that Dock can reach it",
			issuer, strings.TrimSuffix(issuer, "/"))
	}
	return p, nil
}

// GitHubEndpoints are where GitHub's OAuth and API answer.
type GitHubEndpoints struct {
	AuthURL, TokenURL, API string
}

var githubDotCom = GitHubEndpoints{
	AuthURL: "https://github.com/login/oauth/authorize", TokenURL: "https://github.com/login/oauth/access_token", API: "https://api.github.com",
}

// ConfirmOptions ask the provider of kind to sign the person in again, for
// a step-up.
func ConfirmOptions(kind string) []oauth2.AuthCodeOption {
	var opts []oauth2.AuthCodeOption
	if kind != string(apitypes.SSOMicrosoft) {
		opts = append(opts, oauth2.SetAuthURLParam("max_age", "0"))
	}
	if kind != string(apitypes.SSOGoogle) {
		opts = append(opts, oauth2.SetAuthURLParam("prompt", "login"))
	}
	return opts
}

const confirmSkew = time.Minute

func (f *Flow) confirmed(log *slog.Logger, p store.SsoProvider, authAt, issuedAt time.Time) error {
	if !f.Confirm {
		return nil
	}
	since := f.Started.Add(-confirmSkew)
	stale := Fail(NotConfirmed, errf(apitypes.CodeDenied, "%s answered from the session you already had there instead of signing you in again, so this didn't confirm it's you; sign out at %s and try again, or ask an operator why it doesn't ask", p.Label, p.Label))
	switch {
	case !authAt.IsZero() && authAt.Before(since):
		return stale
	case !authAt.IsZero():
		return nil
	case sendsAuthTime[apitypes.SSOKind(p.Kind)]:
		return Fail(NoSignInTime, errf(apitypes.CodeForbidden, "%s didn't say when you signed in there (its answer has no auth_time), so this couldn't confirm it's you; ask an operator to have %s send the auth_time claim in Dock's ID tokens", p.Label, p.Label))
	case issuedAt.Before(since):
		return stale
	}
	log.Warn("sso: step-up answer has no auth_time; accepted on a new ID token for a request that asked for a new sign-in", "kind", p.Kind)
	return nil
}

// OAuthConfig is p's OAuth client, sending the browser back to redirect;
// prov is nil for GitHub.
func (c Client) OAuthConfig(p store.SsoProvider, prov *oidc.Provider, secret, redirect string) *oauth2.Config {
	cfg := &oauth2.Config{ClientID: p.ClientID, ClientSecret: secret, RedirectURL: redirect}
	if prov == nil {
		gh := c.GitHub
		cfg.Endpoint = oauth2.Endpoint{AuthURL: gh.AuthURL, TokenURL: gh.TokenURL, AuthStyle: oauth2.AuthStyleInParams}
		cfg.Scopes = []string{"read:user", "user:email"}
		return cfg
	}
	cfg.Endpoint = prov.Endpoint()
	cfg.Scopes = []string{oidc.ScopeOpenID, "email", "profile"}
	return cfg
}

// Failure is why a single sign-on ended without a session. The browser
// is sent back to the sign-in page with Reason and the provider's name,
// never with the sentence: the page has its own words for each reason, so
// what it shows can't be written by whoever made the link. The error it
// wraps keeps the sentence, for the audit log and the tests.
type Failure struct {
	// Reason is one of the reasons below.
	Reason string
	// Provider is the provider's name, "" before the flow was found.
	Provider string
	err      error
}

func (f *Failure) Error() string { return f.err.Error() }

// Unwrap is the coded error with the sentence.
func (f *Failure) Unwrap() error { return f.err }

// Why a single sign-on fails, as the sign-in page knows them
// (web/src/features/sso/failures.ts has the words; keep the two in step).
const (
	Expired             = "expired"
	ProviderChanged     = "provider_changed"
	OtherBrowser        = "other_browser"
	Cancelled           = "cancelled"
	Refused             = "refused"
	NoCode              = "no_code"
	NotAccepted         = "not_accepted"
	BadAnswer           = "bad_answer"
	NoEmail             = "no_email"
	NoEmailGitHub       = "no_email_github"
	Unverified          = "unverified"
	UnverifiedGitHub    = "unverified_github"
	UnverifiedMicrosoft = "unverified_microsoft"
	Disabled            = "disabled"
	// NotConfirmed and NoSignInTime refuse a step-up (confirmed).
	NotConfirmed = "not_confirmed"
	NoSignInTime = "no_sign_in_time"
	StartAgain   = "start_again"
	// Failed is every other failure: the page says only that it failed.
	Failed = "failed"
)

// Reasons are the reasons above, for the test that the sign-in page
// has words for each.
var Reasons = []string{
	Expired, ProviderChanged, OtherBrowser, Cancelled, Refused, NoCode, NotAccepted, BadAnswer,
	NoEmail, NoEmailGitHub, Unverified, UnverifiedGitHub, UnverifiedMicrosoft, Disabled, NotConfirmed, NoSignInTime, StartAgain, Failed,
}

// Fail is a failure for reason, wrapping the coded error with the
// sentence.
func Fail(reason string, err error) *Failure { return &Failure{Reason: reason, err: err} }

func errAnswer(label string) error {
	return Fail(BadAnswer, errf(apitypes.CodeUnauthorized, "%s's answer didn't check out; try again, or ask an operator to check the %s provider in the console", label, label))
}

// Person is who a provider signed in: its subject, a verified email, a
// name, when they signed in there (zero when it didn't say) and the raw ID
// token for signing out there later ("" for GitHub).
type Person struct {
	Subject, Email, Name string
	AuthAt               time.Time

	IDToken string
}

// OIDCPerson checks an OpenID Connect provider's ID token in tok (its
// signature, issuer, audience, expiry and the flow's nonce) and reads who
// it names; the email must be verified, and a step-up's answer new.
func OIDCPerson(ctx context.Context, log *slog.Logger, p store.SsoProvider, f *Flow, tok *oauth2.Token) (Person, error) {
	raw, _ := tok.Extra("id_token").(string)
	if raw == "" {
		log.Warn("sso: no id_token in the token response")
		return Person{}, errAnswer(p.Label)
	}
	idt, err := f.Provider.Verifier(&oidc.Config{ClientID: p.ClientID, Now: now}).Verify(ctx, raw)
	if err != nil {
		log.Warn("sso: ID token rejected", "err", err)
		return Person{}, errAnswer(p.Label)
	}
	if subtle.ConstantTimeCompare([]byte(idt.Nonce), []byte(f.Nonce)) != 1 {
		log.Warn("sso: ID token nonce mismatch")
		return Person{}, errAnswer(p.Label)
	}
	var claims struct {
		Email         string `json:"email"`
		EmailVerified any    `json:"email_verified"`

		EmailDomainVerified any    `json:"xms_edov"`
		Name                string `json:"name"`
		PreferredUsername   string `json:"preferred_username"`

		AuthTime float64 `json:"auth_time"`
	}
	if err := idt.Claims(&claims); err != nil {
		log.Warn("sso: ID token claims", "err", err)
		return Person{}, errAnswer(p.Label)
	}
	who := Person{Subject: idt.Subject, Email: strings.TrimSpace(claims.Email), IDToken: raw}
	if claims.AuthTime > 0 {
		who.AuthAt = time.Unix(int64(claims.AuthTime), 0)
	}
	if who.Email == "" {
		return who, Fail(NoEmail, errf(apitypes.CodeForbidden, "%s sent no email address; ask an operator to let Dock read it (the email scope)", p.Label))
	}
	switch {
	case p.Kind == string(apitypes.SSOMicrosoft):
		// Entra ID sends no email_verified, and a tenant's admins may set
		// any address; only xms_edov vouches for it (ADR 0081).
		if !emailVerified(claims.EmailDomainVerified) && !emailVerified(claims.EmailVerified) {
			return who, Fail(UnverifiedMicrosoft, errf(apitypes.CodeForbidden, "Microsoft didn't say %s is verified; ask an operator to add the optional claims email and xms_edov to the ID token of Dock's app registration (Token configuration)", who.Email))
		}
	case !emailVerified(claims.EmailVerified):
		return who, Fail(Unverified, errf(apitypes.CodeForbidden, "%s hasn't verified %s; verify it there and try again", p.Label, who.Email))
	}
	who.Name = cmp.Or(strings.TrimSpace(claims.Name), strings.TrimSpace(claims.PreferredUsername))
	return who, f.confirmed(log, p, who.AuthAt, idt.IssuedAt)
}

// GitHubPerson reads who GitHub signed in from its API: the account and
// its primary email, which must be verified.
func (c Client) GitHubPerson(ctx context.Context, log *slog.Logger, p store.SsoProvider, tok *oauth2.Token) (Person, error) {
	var user struct {
		ID    int64  `json:"id"`
		Login string `json:"login"`
		Name  string `json:"name"`
	}
	var emails []struct {
		Email    string `json:"email"`
		Primary  bool   `json:"primary"`
		Verified bool   `json:"verified"`
	}
	if err := c.githubGet(ctx, tok, "/user", &user); err != nil || user.ID == 0 {
		log.Warn("sso: github user", "err", err)
		return Person{}, errAnswer(p.Label)
	}
	if err := c.githubGet(ctx, tok, "/user/emails", &emails); err != nil {
		log.Warn("sso: github emails", "err", err)
		return Person{}, errAnswer(p.Label)
	}
	who := Person{Subject: strconv.FormatInt(user.ID, 10), Name: cmp.Or(strings.TrimSpace(user.Name), user.Login)}
	for _, e := range emails {
		if e.Primary {
			who.Email = strings.TrimSpace(e.Email)
			if !e.Verified {
				return who, Fail(UnverifiedGitHub, errf(apitypes.CodeForbidden, "GitHub hasn't verified %s, your primary email; verify it at GitHub and try again", who.Email))
			}
		}
	}
	if who.Email == "" {
		return who, Fail(NoEmailGitHub, errf(apitypes.CodeForbidden, "GitHub sent no primary email address; ask an operator to check the %s provider asks for the user:email scope", p.Label))
	}
	return who, nil
}

func (c Client) githubGet(ctx context.Context, tok *oauth2.Token, path string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.GitHub.API+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: %s", path, resp.Status)
	}
	return json.NewDecoder(resp.Body).Decode(v)
}

// LandingPath checks where a sign-in lands: a path on Dock, "/" when
// empty.
func LandingPath(to string) (string, error) {
	if to == "" {
		return "/", nil
	}
	u, err := url.Parse(to)
	if err != nil || !strings.HasPrefix(to, "/") || strings.HasPrefix(to, "//") || strings.ContainsAny(to, "\\\r\n\t") || u.Scheme != "" || u.Host != "" {
		return "", invalid("to must be a path on Dock, like /acme/shop")
	}
	return to, nil
}

func emailVerified(v any) bool {
	switch v := v.(type) {
	case bool:
		return v
	case string:
		return v == "true"
	}
	return false
}

// ValidIssuer checks an issuer URL: https, or http on a loopback host
// for trying a provider out.
func ValidIssuer(s string) (string, error) {
	s = strings.TrimSpace(s)
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", invalid("issuer %q is not a URL like https://accounts.example.com", s)
	}
	switch {
	case u.Scheme == "https":
	case u.Scheme == "http" && loopbackHost(u.Hostname()):
	default:
		return "", invalid("issuer %q must use https (http only on localhost, for trying a provider out)", s)
	}
	return s, nil
}

func loopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// EndSessionURL is where to send the browser to sign out at p as well
// (RP-initiated logout), which then sends it on to back. It is "" for
// GitHub, and when p can't be discovered in time or has no end-session
// endpoint on https (http only on a loopback host).
func (c Client) EndSessionURL(ctx context.Context, log *slog.Logger, p store.SsoProvider, idToken, back string) string {
	if p.Kind == string(apitypes.SSOGitHub) {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, logoutTimeout)
	defer cancel()
	prov, err := c.Discover(ctx, log, p.Issuer)
	if err != nil {
		return ""
	}
	var doc struct {
		EndSession string `json:"end_session_endpoint"`
	}
	if err := prov.Claims(&doc); err != nil || doc.EndSession == "" {
		return ""
	}

	u, err := url.Parse(doc.EndSession)
	if err != nil || u.Host == "" || u.Scheme != "https" && (u.Scheme != "http" || !loopbackHost(u.Hostname())) {
		log.Warn("sso: end_session_endpoint is not an https URL", "provider", p.Name, "endpoint", doc.EndSession)
		return ""
	}
	q := u.Query()
	if idToken != "" {
		q.Set("id_token_hint", idToken)
	}
	q.Set("client_id", p.ClientID)
	q.Set("post_logout_redirect_uri", back)
	u.RawQuery = q.Encode()
	return u.String()
}
