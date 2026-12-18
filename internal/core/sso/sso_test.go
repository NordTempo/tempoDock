package sso

import (
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/store"
)

// A step-up's answer without an auth_time is refused for the kinds known
// to send one and taken on a new ID token for the others; an auth_time
// from before the step-up started is refused for every kind.
func TestSSOStepUpWithoutASignInTime(t *testing.T) {
	started := now()
	f := &Flow{Confirm: true, Started: started}
	old := started.Add(-time.Hour)
	for _, tc := range []struct {
		what             string
		kind             apitypes.SSOKind
		authAt, issuedAt time.Time
		reason           string
	}{
		{"okta without auth_time", apitypes.SSOOkta, time.Time{}, started, NoSignInTime},
		{"okta with a new auth_time", apitypes.SSOOkta, started, started, ""},
		{"microsoft without auth_time", apitypes.SSOMicrosoft, time.Time{}, started, ""},
		{"microsoft without auth_time, old ID token", apitypes.SSOMicrosoft, time.Time{}, old, NotConfirmed},
		{"microsoft with an old auth_time", apitypes.SSOMicrosoft, old, started, NotConfirmed},
		{"a provider's clock a little behind", apitypes.SSOOIDC, started.Add(-confirmSkew / 2), started, ""},
	} {
		err := f.confirmed(slog.New(slog.DiscardHandler), store.SsoProvider{Kind: string(tc.kind), Label: "X"}, tc.authAt, tc.issuedAt)
		got := ""
		if fail, ok := errors.AsType[*Failure](err); ok {
			got = fail.Reason
		}
		if got != tc.reason || (err != nil) != (tc.reason != "") {
			t.Errorf("%s: %v, want reason %q", tc.what, err, tc.reason)
		}
	}
	// Every OpenID Connect kind is in the table, so a new one is a choice.
	for kind := range apitypes.SSOKindNames {
		if _, ok := sendsAuthTime[kind]; !ok && kind != apitypes.SSOGitHub {
			t.Errorf("sendsAuthTime doesn't say whether %s sends auth_time", kind)
		}
	}
}
