package core

import (
	"cmp"
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"strings"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/sso"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Signing in through one of the platform's identity providers (ADR 0058,
// 0065): the OAuth 2.0 authorization code flow with PKCE (S256) and
// state; OpenID Connect providers (google, oidc) add a nonce and an ID
// token, GitHub's OAuth (github) has none, so Dock reads the account and
// its primary verified email from GitHub's API instead.
//
//  1. StartSSO returns the authorization URL of the provider named. The
//     flow waits in memory (ceremonies, SSOTTL), bound to the browser by
//     a random value the API keeps in a cookie.
//  2. The provider sends the browser back to SSOCallbackPath. FinishSSO
//     takes the flow out by its state (once), checks the browser's value,
//     exchanges the code with the PKCE verifier and learns who the person
//     is: for OpenID Connect the verified ID token (signature, issuer,
//     audience, expiry, nonce), for GitHub its API. Either way it needs a
//     verified email.
//  3. ssoUser maps the person to a Dock account (see there). The session
//     then starts as after a password, with factor sso and the provider
//     recorded, and a user with an authenticator app still gives a code.
//     It counts as confirmed when the provider last had the person sign
//     in (auth_time), so a step-up (SSOStartRequest.Confirm) asks the
//     provider to sign them in again and, for OpenID Connect, takes only
//     an answer from since the step-up started (sso.Flow.confirmed).

// SSOStart is where StartSSO sends the browser, with Binding for the
// browser's cookie.
type SSOStart struct {
	apitypes.SSOStart
	Binding string
}

// StartSSO starts signing in through the provider req names.
// Unauthenticated, so it is rate limited per client IP.
func (c *Core) StartSSO(ctx context.Context, req apitypes.SSOStartRequest, clientIP string) (SSOStart, error) {
	if !c.loginLimit.AllowIP(clientIP, now()) {
		return SSOStart{}, errf(apitypes.CodeRateLimited, "too many sign-ins from %s; wait a minute and try again", clientIP)
	}
	to, err := sso.LandingPath(req.To)
	if err != nil {
		return SSOStart{}, err
	}
	p, err := c.store.GetSSOProviderByName(ctx, req.Provider)
	if store.IsNotFound(err) {
		return SSOStart{}, notFound("this Dock has no identity provider %q; reload the sign-in page", req.Provider)
	}
	if err != nil {
		return SSOStart{}, err
	}
	var prov *oidc.Provider
	if p.Kind != string(apitypes.SSOGitHub) {
		if prov, err = c.sso.Discover(ctx, c.log, p.Issuer); err != nil {
			return SSOStart{}, errf(apitypes.CodeServerOffline, "%s isn't answering; try again in a minute, or sign in another way", p.Label)
		}
	}
	nonce, _ := newSecret("")
	binding, bindingHash := newSecret("")
	verifier := oauth2.GenerateVerifier()
	state, err := c.ssoFlows.put(&ceremony{purpose: ceremonySSO, client: clientIP, sso: &sso.Flow{
		ProviderID: p.ID, Kind: p.Kind, Issuer: p.Issuer, Provider: prov, Nonce: nonce, Verifier: verifier, Binding: bindingHash, To: to,
		Confirm: req.Confirm, Started: now(),
	}})
	if err != nil {
		return SSOStart{}, err
	}
	opts := []oauth2.AuthCodeOption{oauth2.S256ChallengeOption(verifier)}
	if prov != nil {
		opts = append(opts, oidc.Nonce(nonce))
		if req.Confirm {
			opts = append(opts, sso.ConfirmOptions(p.Kind)...)
		}
	}
	authURL := c.sso.OAuthConfig(p, prov, "", c.ssoRedirectURL()).AuthCodeURL(state, opts...)
	return SSOStart{URL: authURL, Binding: binding}, nil
}

// SSOLogoutRedirectPath is where a provider sends the browser after
// signing out there (post_logout_redirect_uri): Dock's sign-in page.
const SSOLogoutRedirectPath = "/login"

func (c *Core) ssoLogoutRedirectURL() string { return c.dockURL() + SSOLogoutRedirectPath }

func (c *Core) endSessionURL(ctx context.Context, providerID int64, idToken string) string {
	p, err := c.store.GetSSOProvider(ctx, providerID)
	if err != nil {
		return ""
	}
	return c.sso.EndSessionURL(ctx, c.log, p, idToken, c.ssoLogoutRedirectURL())
}

func (c *Core) openIDToken(s store.Session) string {
	if len(s.SsoIDToken) == 0 {
		return ""
	}
	b, err := c.box.Open(s.SsoIDToken, sealedSessionIDToken.AAD(s.Hash))
	if err != nil {
		c.log.Warn("sso: session ID token doesn't open", "session", s.ID, "err", err)
		return ""
	}
	return string(b)
}

// SSOCallback is what a provider sent the browser back with, and the
// value of the browser's binding cookie.
type SSOCallback struct {
	State, Code string
	// Error is the provider's error code (access_denied when the person
	// cancelled).
	Error   string
	Binding string
}

// SSOResult is a finished single sign-on: a session or a pending second
// factor and the path to land on, or, on an invite-only Dock, Blocked:
// the person has no account and no invite.
type SSOResult struct {
	LoginResult
	To      string
	Blocked *SSOBlocked
}

// SSOBlocked is a person a provider signed in whom an invite-only Dock
// has no account for: the provider's name and their email.
type SSOBlocked struct {
	Provider, Email string
}

var errInviteOnly = errf(apitypes.CodeForbidden, "this Dock is invite only, and you have no account and no open invite; ask an organization's admin for an invite")

// FinishSSO finishes a single sign-on the provider sent the browser back
// from. Every refusal after the flow is found is audited; error messages
// are for the person and never carry what the provider answered.
func (c *Core) FinishSSO(ctx context.Context, cb SSOCallback, clientIP string) (SSOResult, error) {
	cer, err := c.ssoFlows.take(cb.State, ceremonySSO, 0, 0)
	if err != nil {
		c.log.Warn("sso: unknown, used or expired state", "ip", clientIP)
		return SSOResult{}, sso.Fail(sso.Expired, errf(apitypes.CodeExpired, "this sign-in expired or was used already; start again"))
	}
	f := cer.sso
	p, err := c.store.GetSSOProvider(ctx, f.ProviderID)
	if store.IsNotFound(err) || err == nil && (p.Issuer != f.Issuer || p.Kind != f.Kind) {
		return SSOResult{}, sso.Fail(sso.ProviderChanged, errf(apitypes.CodeExpired, "the identity provider changed during the sign-in; start again"))
	}
	if err != nil {
		return SSOResult{}, err
	}
	email := ""
	res, err := c.finishSSO(ctx, p, f, cb, clientIP, &email)
	if errors.Is(err, errInviteOnly) {
		c.audit(ctx, Actor{Kind: "user", Name: email}, "user.sso_refused", nil, nil, "sso "+p.Name,
			fmt.Sprintf("refused a sign-in through %s from %s: no account and no open invite, and sign-up is invite only", p.Name, clientIP))
		return SSOResult{Blocked: &SSOBlocked{Provider: p.Name, Email: email}}, nil
	}
	if err != nil {
		reason := err.Error()
		if CodeOf(err) == apitypes.CodeInternal {
			reason = "internal error"
		}
		c.audit(ctx, Actor{Kind: "user", Name: cmp.Or(email, "unknown")}, "user.sso_refused", nil, nil, "sso "+p.Name,
			fmt.Sprintf("refused a sign-in through %s from %s: %s", p.Name, clientIP, reason))
		f, ok := errors.AsType[*sso.Failure](err)
		if !ok {
			f = sso.Fail(sso.Failed, err)
		}
		f.Provider = p.Name
		return SSOResult{}, f
	}
	return SSOResult{LoginResult: res, To: c.ssoLanding(ctx, f.To)}, nil
}

func (c *Core) ssoLanding(ctx context.Context, to string) string {
	code, ok := strings.CutPrefix(to, "/invite/")
	if !ok {
		return to
	}
	if _, err := c.openInvite(ctx, code); err != nil {
		return "/"
	}
	return to
}

func (c *Core) finishSSO(ctx context.Context, p store.SsoProvider, f *sso.Flow, cb SSOCallback, clientIP string, email *string) (LoginResult, error) {
	log := c.log.With("provider", p.Name, "ip", clientIP)
	if cb.Binding == "" || subtle.ConstantTimeCompare([]byte(hashSecret(cb.Binding)), []byte(f.Binding)) != 1 {
		return LoginResult{}, sso.Fail(sso.OtherBrowser, errf(apitypes.CodeUnauthorized, "this sign-in was started in another browser, or its cookie was lost; start again here"))
	}
	switch {
	case cb.Error == "access_denied":
		return LoginResult{}, sso.Fail(sso.Cancelled, errf(apitypes.CodeDenied, "the sign-in was cancelled at %s", p.Label))
	case cb.Error != "":
		log.Warn("sso: provider refused", "error", cb.Error)
		return LoginResult{}, sso.Fail(sso.Refused, errf(apitypes.CodeDenied, "%s refused the sign-in; ask an operator to check the %s provider in the console", p.Label, p.Label))
	case cb.Code == "":
		return LoginResult{}, sso.Fail(sso.NoCode, invalid("%s sent no sign-in code; start again", p.Label))
	}
	secret, err := c.box.Open(p.ClientSecret, ssoSecretAAD(p.Name))
	if err != nil {
		return LoginResult{}, fmt.Errorf("open client secret of %s: %w", p.Name, err)
	}
	hctx := c.sso.Context(ctx)
	tok, err := c.sso.OAuthConfig(p, f.Provider, string(secret), c.ssoRedirectURL()).Exchange(hctx, cb.Code, oauth2.VerifierOption(f.Verifier))
	if err != nil {
		log.Warn("sso: code exchange failed", "err", err)
		return LoginResult{}, sso.Fail(sso.NotAccepted, errf(apitypes.CodeUnauthorized, "%s didn't accept the sign-in; start again, or ask an operator to check the %s provider's client ID and secret", p.Label, p.Label))
	}
	var who sso.Person
	if f.Provider == nil {
		who, err = c.sso.GitHubPerson(hctx, log, p, tok)
	} else {
		who, err = sso.OIDCPerson(hctx, log, p, f, tok)
	}
	*email = who.Email
	if err != nil {
		return LoginResult{}, err
	}
	u, err := c.ssoUser(ctx, p, who)
	if err != nil {
		return LoginResult{}, err
	}
	via := signInVia{factor: factorSSO, ssoProviderID: p.ID, ssoProvider: p.Name, ssoLabel: p.Label, authAt: who.AuthAt, idToken: who.IDToken}
	n, err := c.store.CountUserFactors(ctx, u.ID)
	if err != nil {
		return LoginResult{}, err
	}
	if n > 0 {
		return c.startSecondFactor(ctx, u, via)
	}
	return c.signIn(ctx, u, via, clientIP)
}

func (c *Core) ssoUser(ctx context.Context, p store.SsoProvider, who sso.Person) (store.User, error) {
	var u store.User
	id, err := c.store.GetSSOIdentity(ctx, store.GetSSOIdentityParams{ProviderID: p.ID, Subject: who.Subject})
	linked := err == nil
	switch {
	case linked:
		u, err = c.store.GetUser(ctx, id.UserID)
	case store.IsNotFound(err):
		u, err = c.store.GetUserByEmail(ctx, who.Email)
		if store.IsNotFound(err) {
			return c.ssoNewUser(ctx, p, who)
		}
	}
	if err != nil {
		return store.User{}, err
	}
	if u.DisabledAt != nil {
		return store.User{}, sso.Fail(sso.Disabled, errf(apitypes.CodeForbidden, "your Dock account is disabled; ask an operator"))
	}
	if linked {
		return u, nil
	}
	if !u.EmailProven {
		return c.takeOver(ctx, p, who, u)
	}
	err = c.store.CreateSSOIdentity(ctx, store.CreateSSOIdentityParams{ProviderID: p.ID, Subject: who.Subject, UserID: u.ID, Email: who.Email, CreatedAt: now()})
	if err != nil && !store.IsUnique(err) {
		return store.User{}, err
	}
	c.audit(ctx, userActor(u), "user.sso_link", nil, nil, u.Email, fmt.Sprintf("linked %s to their %s identity (%s)", u.Email, p.Label, p.Name))
	return u, nil
}

func (c *Core) takeOver(ctx context.Context, p store.SsoProvider, who sso.Person, u store.User) (store.User, error) {
	hash, err := c.hashPassword(ctx, generatePassword())
	if err != nil {
		return store.User{}, err
	}
	var factors, logins int64
	var tokens []int64
	took := false
	err = c.store.Tx(ctx, func(q *store.Queries) error {

		n, err := q.ProveUserEmail(ctx, u.ID)
		if err != nil || n == 0 {
			return err
		}
		took = true
		if err := q.SetUserPassword(ctx, store.SetUserPasswordParams{PasswordHash: hash, ID: u.ID}); err != nil {
			return err
		}
		if err := q.DeleteUnusedPasswordResets(ctx, u.ID); err != nil {
			return err
		}
		if logins, err = endUserAccess(ctx, q, u.ID, 0); err != nil {
			return err
		}
		if factors, tokens, err = dropSetUp(ctx, q, u.ID); err != nil {
			return err
		}
		err = q.CreateSSOIdentity(ctx, store.CreateSSOIdentityParams{ProviderID: p.ID, Subject: who.Subject, UserID: u.ID, Email: who.Email, CreatedAt: now()})
		if store.IsUnique(err) {
			return nil
		}
		return err
	})
	if err != nil {
		return store.User{}, err
	}
	c.accessChanged(accessChange{userID: u.ID})
	c.tokensEnded(tokens)
	if !took {
		return c.ssoUser(ctx, p, who)
	}
	u.EmailProven = true
	c.endOrphanedRequests(ctx)
	c.audit(ctx, userActor(u), "user.sso_takeover", nil, nil, u.Email, fmt.Sprintf(
		"gave %s to the owner of its email, who signed in through %s (%s): the account was made from an invite and its email never proven, so its sessions ended, its password was replaced, %d second factors and its recovery codes were removed and %d tokens revoked%s",
		u.Email, p.Label, p.Name, factors, len(tokens), revokedNote(logins)))
	return u, nil
}

func dropSetUp(ctx context.Context, q *store.Queries, userID int64) (factors int64, tokens []int64, err error) {
	if factors, err = q.DeleteUserFactors(ctx, userID); err != nil {
		return 0, nil, err
	}
	if err := q.DeleteRecoveryCodes(ctx, userID); err != nil {
		return 0, nil, err
	}
	if err := q.ClearFactorFailures(ctx, userID); err != nil {
		return 0, nil, err
	}
	tokens, err = q.RevokeUserTokens(ctx, store.RevokeUserTokensParams{Now: new(now()), UserID: &userID})
	return factors, tokens, err
}

func (c *Core) tokensEnded(ids []int64) {
	for _, id := range ids {
		c.accessChanged(accessChange{tokenID: id})
	}
}

func (c *Core) ssoNewUser(ctx context.Context, p store.SsoProvider, who sso.Person) (store.User, error) {
	invites, err := c.store.ListOpenInvitesByEmail(ctx, store.ListOpenInvitesByEmailParams{Email: who.Email, Now: now()})
	if err != nil {
		return store.User{}, err
	}
	if len(invites) == 0 {
		set, err := signInSettings(ctx, c.store.Queries)
		if err != nil {
			return store.User{}, err
		}
		if set.InviteOnly {
			return store.User{}, errInviteOnly
		}
	}
	hash, err := c.hashPassword(ctx, generatePassword())
	if err != nil {
		return store.User{}, err
	}
	name := clean(who.Name, maxDisplayName, strings.Split(who.Email, "@")[0])
	var u store.User
	var joined []store.ListOpenInvitesByEmailRow
	err = c.store.Tx(ctx, func(q *store.Queries) error {
		var err error
		if u, err = q.CreateUser(ctx, store.CreateUserParams{Email: who.Email, Name: name, PasswordHash: hash, EmailProven: true}); err != nil {
			return err
		}
		if err := q.CreateSSOIdentity(ctx, store.CreateSSOIdentityParams{ProviderID: p.ID, Subject: who.Subject, UserID: u.ID, Email: who.Email, CreatedAt: now()}); err != nil {
			return err
		}
		seen := map[int64]bool{}
		for _, r := range invites {
			if seen[r.Org.ID] {
				continue
			}
			seen[r.Org.ID] = true
			if err := joinTx(ctx, q, r.Org, &r.OrgInvite, u.ID, r.OrgInvite.Role); err != nil {
				return err
			}
			joined = append(joined, r)
		}
		return nil
	})
	if store.IsUnique(err) {
		return store.User{}, sso.Fail(sso.StartAgain, conflict("another sign-in created your account meanwhile; start again"))
	}
	if err != nil {
		return store.User{}, err
	}
	c.audit(ctx, userActor(u), "user.create", nil, nil, u.Email, fmt.Sprintf("created user %s on their first sign-in with %s (%s)", u.Email, p.Label, p.Name))
	for _, r := range joined {
		in := userActor(u).member(r.Org, r.OrgInvite.Role, apitypes.ScopeAdmin)
		c.audit(ctx, in, "org.join", nil, nil, u.Email, fmt.Sprintf("%s joined as %s, accepting their invite on their first sign-in with %s", u.Email, r.OrgInvite.Role, p.Label))
	}
	return u, nil
}
