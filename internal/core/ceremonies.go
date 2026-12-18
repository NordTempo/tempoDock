package core

import (
	"sync"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/sso"
	"github.com/NordTempo/tempoDock/internal/httpkit"
)

// Ceremonies are sign-in steps in flight that hold a secret until the
// person answers (ADR 0057): a passkey challenge, an authenticator app's
// new key waiting for its first code, or a single sign-on waiting for the
// identity provider to send the browser back (ADR 0058). They live in
// memory for ceremonyTTL (SSOTTL), bound to the user and session that
// started them (a single sign-on to its browser instead), and are taken
// out when answered, so an answer works once. A restart forgets them; the
// person starts again.
//
// Anyone may start a passkey sign-in or a single sign-on, so those
// (userID 0) are held at most maxClientCeremonies per client
// (httpkit.ClientKey: an IPv4 address or an IPv6 /48), and a full store
// makes room by dropping one of them: the caller's own oldest, else the
// oldest of the client holding the most. A flood from a few clients
// replaces its own, never locks everyone out nor pushes out a sign-in
// someone else has in flight.

const (
	ceremonyTTL = 5 * time.Minute
	// SSOTTL is how long a person has at their identity provider; the
	// API's browser binding cookie lasts as long.
	SSOTTL = 10 * time.Minute

	maxCeremonies = 1000

	maxClientCeremonies = 20
)

const (
	ceremonyRegister = "register"
	ceremonyLogin    = "login"
	ceremonySecond   = "second"
	ceremonyReauth   = "reauth"
	ceremonyTOTP     = "totp"
	ceremonySSO      = "sso"
)

type ceremony struct {
	purpose   string
	userID    int64
	sessionID int64
	origin    string
	client    string
	webauthn  webauthn.SessionData
	totpKey   []byte
	sso       *sso.Flow
	attempts  int
	started   time.Time
	expires   time.Time
}

type ceremonies struct {
	mu sync.Mutex
	m  map[string]*ceremony
}

func newCeremonies() *ceremonies { return &ceremonies{m: map[string]*ceremony{}} }

var errTooManyCeremonies = errf(apitypes.CodeRateLimited, "too many sign-ins in progress; try again in a few minutes")

func (cs *ceremonies) put(cer *ceremony) (string, error) {
	t := now()
	cer.started, cer.expires = t, t.Add(ceremonyTTL)
	if cer.purpose == ceremonySSO {
		cer.expires = t.Add(SSOTTL)
	}
	anon := cer.userID == 0
	if anon {
		cer.client = httpkit.ClientKey(cer.client)
	}
	cs.mu.Lock()
	defer cs.mu.Unlock()
	var oldestOwn string
	own := 0
	for id, x := range cs.m {
		switch {
		case t.After(x.expires), !anon && x.userID == cer.userID && x.purpose == cer.purpose:
			delete(cs.m, id)
		case x.userID == 0 && anon && x.client == cer.client:
			own++
			if oldestOwn == "" || x.started.Before(cs.m[oldestOwn].started) {
				oldestOwn = id
			}
		}
	}
	switch {
	case own >= maxClientCeremonies:
		delete(cs.m, oldestOwn)
	case len(cs.m) < maxCeremonies:
	case oldestOwn != "":
		delete(cs.m, oldestOwn)
	default:
		drop := cs.busiestOldest()
		if drop == "" {
			return "", errTooManyCeremonies
		}
		delete(cs.m, drop)
	}
	id, _ := newSecret("")
	cs.m[id] = cer
	return id, nil
}

func (cs *ceremonies) busiestOldest() string {
	held := map[string]int{}
	for _, x := range cs.m {
		if x.userID == 0 {
			held[x.client]++
		}
	}
	var drop string
	for id, x := range cs.m {
		if x.userID != 0 {
			continue
		}
		if d := cs.m[drop]; d == nil || held[x.client] > held[d.client] ||
			held[x.client] == held[d.client] && x.started.Before(d.started) {
			drop = id
		}
	}
	return drop
}

func (cs *ceremonies) take(id, purpose string, userID, sessionID int64) (*ceremony, error) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	cer := cs.m[id]
	delete(cs.m, id)
	if cer == nil || now().After(cer.expires) || cer.purpose != purpose || cer.userID != userID || cer.sessionID != sessionID {
		return nil, errf(apitypes.CodeExpired, "this %s expired or was already used; start again", ceremonyWords(purpose))
	}
	return cer, nil
}

func (cs *ceremonies) retry(id string, cer *ceremony) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	cs.m[id] = cer
}

func ceremonyWords(purpose string) string {
	switch purpose {
	case ceremonyTOTP:
		return "authenticator app setup"
	case ceremonyRegister:
		return "passkey setup"
	}
	return "passkey prompt"
}
