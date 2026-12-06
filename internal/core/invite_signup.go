package core

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/store"
)

// SignUpWithInvite creates the account an open invite names, accepts the
// invite and signs the new user in, for someone without an account who
// opened the link (ADR 0060). The email is the invite's; the person gives
// a name and a password (checkNewPassword). The answer is a session as
// after a password login: an org that requires a second factor then asks
// for one to be added before acting in it. Refused when the email has an
// account already (sign in and accept instead) and when password sign-in
// is off (sign in through an identity provider: a new account's open
// invites are accepted then, ADR 0065). Attempts are rate limited like
// logins: per client IP, and per IP and email once the code is known.
// The account's email is not proven: whoever holds the code chose its
// password, so a single sign-on with the email later takes it over
// rather than joining it (ssoUser).
func (c *Core) SignUpWithInvite(ctx context.Context, code string, req apitypes.InviteSignUpRequest, clientIP string) (LoginResult, error) {
	// A rollback would lose the account (BeginChange).
	done, err := c.BeginChange()
	if err != nil {
		return LoginResult{}, err
	}
	defer done()
	t := now()
	row, err := c.openInvite(ctx, code)
	var allowed bool
	if err != nil {
		allowed = c.loginLimit.AllowIP(clientIP, t)
	} else {
		allowed = c.loginLimit.Allow(row.OrgInvite.Email, clientIP, t)
	}
	if !allowed {
		c.log.Warn("invite sign-up rate limited", "ip", clientIP)
		return LoginResult{}, errf(apitypes.CodeRateLimited, "too many attempts; wait a minute and try again")
	}
	if err != nil {
		return LoginResult{}, err
	}
	inv, org := row.OrgInvite, row.Org
	set, err := signInSettings(ctx, c.store.Queries)
	if err != nil {
		return LoginResult{}, err
	}
	if !set.PasswordSignIn {
		return LoginResult{}, errf(apitypes.CodeForbidden, "password sign-in is off on this Dock, so it makes no password accounts; continue with an identity provider as %s and the invite is accepted then", inv.Email)
	}
	name, err := displayName(req.Name)
	if err != nil {
		return LoginResult{}, err
	}
	if err := checkNewPassword(req.Password); err != nil {
		return LoginResult{}, err
	}
	errExists := conflict("an account with %s exists already; sign in with it to accept the invite", inv.Email)
	if _, err := c.store.GetUserByEmail(ctx, inv.Email); err == nil {
		return LoginResult{}, errExists
	} else if !store.IsNotFound(err) {
		return LoginResult{}, err
	}
	hash, err := c.hashPassword(ctx, req.Password)
	if err != nil {
		return LoginResult{}, err
	}
	var u store.User
	err = c.store.Tx(ctx, func(q *store.Queries) error {
		var err error
		if u, err = q.CreateUser(ctx, store.CreateUserParams{Email: inv.Email, Name: name, PasswordHash: hash, EmailProven: false}); err != nil {
			return err
		}
		return joinTx(ctx, q, org, &inv, u.ID, inv.Role)
	})
	if store.IsUnique(err) {
		return LoginResult{}, errExists
	}
	if err != nil {
		return LoginResult{}, err
	}
	c.audit(ctx, userActor(u), "user.create", nil, nil, u.Email, fmt.Sprintf("created user %s from an invite to %s, from %s", u.Email, org.Slug, clientIP))
	in := userActor(u).member(org, inv.Role, apitypes.ScopeAdmin)
	c.audit(ctx, in, "org.join", nil, nil, u.Email, fmt.Sprintf("%s joined as %s, creating their account from the invite", u.Email, inv.Role))
	return c.signIn(ctx, u, signInVia{}, clientIP)
}

// checkNewPassword is the rule for every password a person sets: at
// least 12 characters, and at most bcrypt's 72 bytes.
func checkNewPassword(p string) error {
	switch {
	case len(p) < 12:
		return invalid("password must be at least 12 characters")
	case len(p) > 72:
		return invalid("password must be at most 72 bytes; use a shorter one")
	}
	return nil
}

// hashPassword hashes a user's new password, sharing the bcrypt slots
// login attempts use so nothing that sets a password can starve them.
// Every hash core makes goes through it or hashAt
// (TestEveryPasswordHashTakesASlot).
func (c *Core) hashPassword(ctx context.Context, password string) (string, error) {
	return c.hashAt(ctx, password, c.passwordCost)
}

// hashAt hashes password at cost in one of the bcrypt slots (bcryptSlot):
// rate_limited when too many already wait for one.
func (c *Core) hashAt(ctx context.Context, password string, cost int) (string, error) {
	if err := c.bcryptSlot(ctx); err != nil {
		return "", err
	}
	defer func() { <-c.bcryptSem }()
	h, err := bcrypt.GenerateFromPassword([]byte(password), cost)
	if errors.Is(err, bcrypt.ErrPasswordTooLong) {
		return "", invalid("password must be at most 72 bytes; use a shorter one")
	}
	return string(h), err
}

// maxDisplayName is the longest display name, in characters.
const maxDisplayName = 64

// displayName checks a person's display name: trimmed, 1 to 64
// characters, no control characters.
func displayName(s string) (string, error) {
	s = strings.TrimSpace(s)
	switch n := utf8.RuneCountInString(s); {
	case n == 0:
		return "", invalid("enter a name")
	case n > maxDisplayName:
		return "", invalid("a name is at most %d characters; this one has %d", maxDisplayName, n)
	case strings.ContainsFunc(s, unicode.IsControl):
		return "", invalid("a name can't contain control characters like tabs or line breaks")
	}
	return s, nil
}
