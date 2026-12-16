// Package dnsprovider is the little of each DNS provider's API that Dock
// uses (ADR 2026-12-16-dns-providers): listing a connection's zones,
// reading the records at a name, and adding or removing single values.
// Hetzner, Route 53, DigitalOcean, OVH and Porkbun sit behind Provider;
// Cloudflare has its own package, since Dock uses much more of it.
//
// Values are added and removed one by one, never replaced as a set, so
// Dock never touches a value it didn't add, even in a record set it
// shares with someone else. Credentials go in headers or the request
// body only, never into errors or logs. Every call is bounded by the
// caller's context; there are no retries: the caller decides what a
// failure means.
package dnsprovider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/version"
)

// Kind names a provider; its Title and the credentials it needs
// (Credentials.Check) live in apitypes, which the client-only CLI links.
type Kind = apitypes.DNSProvider

// The providers Dock speaks to.
const (
	Hetzner      = apitypes.DNSHetzner
	Route53      = apitypes.DNSRoute53
	DigitalOcean = apitypes.DNSDigitalOcean
	OVH          = apitypes.DNSOVH
	Porkbun      = apitypes.DNSPorkbun
)

// Credentials are what a provider signs in with.
type Credentials = apitypes.DNSCredentials

// Zone is one of a connection's zones.
type Zone struct {
	// ID is the provider's handle for it; the name, for providers that
	// have no other.
	ID string
	// Name is its domain, lower case, without the trailing dot.
	Name string
}

// Record is the values of one type at a name.
type Record struct {
	// Type is A, AAAA, CNAME, TXT and so on.
	Type string
	// Values are the record's data: addresses, a target name, or a TXT
	// string without its quotes.
	Values []string
}

// Provider is one connection to a provider.
type Provider interface {
	// Zones lists the zones the credentials may change.
	Zones(ctx context.Context) ([]Zone, error)
	// Records lists the records at name (fully qualified, lower case,
	// without the trailing dot), by type.
	Records(ctx context.Context, z Zone, name string) ([]Record, error)
	// Add adds values to the type's records at name, next to the values
	// already there.
	Add(ctx context.Context, z Zone, name, typ string, values []string) error
	// Remove removes values from the type's records at name, keeping any
	// others. A value that isn't there is no error.
	Remove(ctx context.Context, z Zone, name, typ string, values []string) error
}

// Options are where a Provider sends its calls. Zero values are the
// providers' real APIs and a shared HTTP client.
type Options struct {
	// API is the base URL; tests point it at a fake.
	API string
	// HTTP sends the requests.
	HTTP *http.Client
}

// New returns the Provider for kind signed in with creds.
func New(kind Kind, creds Credentials, opts Options) (Provider, error) {
	if err := creds.Check(kind); err != nil {
		return nil, err
	}
	h := &httpClient{kind: kind, http: opts.HTTP}
	if h.http == nil {
		h.http = defaultHTTP
	}
	switch kind {
	case Hetzner:
		h.api = or(opts.API, "https://api.hetzner.cloud/v1")
		return &hetzner{h: h, token: creds.Token}, nil
	case DigitalOcean:
		h.api = or(opts.API, "https://api.digitalocean.com/v2")
		return &digitalOcean{h: h, token: creds.Token}, nil
	case Route53:
		h.api = or(opts.API, "https://route53.amazonaws.com/2013-04-01")
		return &route53{h: h, keyID: creds.KeyID, secret: creds.Secret}, nil
	case OVH:
		h.api = or(opts.API, ovhEndpoints[or(creds.Endpoint, "ovh-eu")])
		return &ovh{h: h, appKey: creds.KeyID, appSecret: creds.Secret, consumer: creds.ConsumerKey}, nil
	case Porkbun:
		h.api = or(opts.API, "https://api.porkbun.com/api/json/v3")
		return &porkbun{h: h, key: creds.KeyID, secret: creds.Secret}, nil
	}
	return nil, fmt.Errorf("unknown DNS provider %q", kind)
}

func or(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// Error is a call the provider refused, or one that didn't reach it
// (Status 0).
type Error struct {
	// Kind is the provider.
	Kind Kind
	// Op names the call, like "list zones".
	Op string
	// Status is the HTTP status; 0 when the provider wasn't reached.
	Status int
	// Message is the provider's error message, or the network error.
	Message string
	// RetryAfter is how long the provider asked to wait, on a rate limit.
	RetryAfter time.Duration
	// denied marks a refusal of the credentials that came without 401 or
	// 403 (Porkbun answers 400).
	denied bool
}

func (e *Error) Error() string {
	if e.Status == 0 {
		return fmt.Sprintf("%s: could not reach %s: %s", e.Op, e.Kind.Title(), e.Message)
	}
	return fmt.Sprintf("%s: %s answered %d: %s", e.Op, e.Kind.Title(), e.Status, e.Message)
}

// Temporary reports a failure worth retrying: the provider unreachable,
// failing, throttling or too slow.
func (e *Error) Temporary() bool {
	return e.Status == 0 || e.Status == http.StatusTooManyRequests || e.Status >= 500
}

// RateLimited reports that the provider asked Dock to slow down.
func (e *Error) RateLimited() bool { return e.Status == http.StatusTooManyRequests }

// Denied reports that the provider refused the credentials or what
// they may do.
func (e *Error) Denied() bool {
	return e.denied || e.Status == http.StatusUnauthorized || e.Status == http.StatusForbidden
}

// AsError returns err's *Error, if it holds one.
func AsError(err error) (*Error, bool) {
	var e *Error
	ok := errors.As(err, &e)
	return e, ok
}

const maxBody = 4 << 20

var defaultHTTP = &http.Client{}

type httpClient struct {
	kind Kind
	api  string
	http *http.Client
}

// do sends one call and decodes a 2xx body into out (JSON unless xml is
// set by the caller through decode). auth adds the credentials.
func (h *httpClient) do(ctx context.Context, op, method, path string, body []byte, auth func(*http.Request, []byte), decode func([]byte) error) error {
	req, err := http.NewRequestWithContext(ctx, method, h.api+path, bytes.NewReader(body))
	if err != nil {
		return &Error{Kind: h.kind, Op: op, Message: err.Error()}
	}
	req.Header.Set("User-Agent", "dock/"+version.Version)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	auth(req, body)
	resp, err := h.http.Do(req)
	if err != nil {
		msg := err.Error()
		if ctx.Err() != nil {
			msg = ctx.Err().Error()
		}
		return &Error{Kind: h.kind, Op: op, Message: msg}
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return &Error{Kind: h.kind, Op: op, Message: err.Error()}
	}
	if resp.StatusCode/100 != 2 {
		return &Error{Kind: h.kind, Op: op, Status: resp.StatusCode, Message: errorMessage(data, resp.Status), RetryAfter: retryAfter(resp.Header)}
	}
	if decode == nil || len(data) == 0 {
		return nil
	}
	if err := decode(data); err != nil {
		return &Error{Kind: h.kind, Op: op, Status: resp.StatusCode, Message: "unreadable answer: " + err.Error()}
	}
	return nil
}

func jsonInto(out any) func([]byte) error {
	return func(b []byte) error { return json.Unmarshal(b, out) }
}

// errorMessage pulls the message out of the shapes providers answer
// errors with, or falls back to the HTTP status.
func errorMessage(body []byte, status string) string {
	var j struct {
		Message string `json:"message"`
		Error   struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &j) == nil {
		if m := or(j.Error.Message, j.Message); m != "" {
			return m
		}
	}
	if m := xmlMessage(body); m != "" {
		return m
	}
	return status
}

func retryAfter(h http.Header) time.Duration {
	for _, k := range []string{"Retry-After", "RateLimit-Reset", "Ratelimit-Reset"} {
		v := h.Get(k)
		if v == "" {
			continue
		}
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			continue
		}
		// RateLimit-Reset is a Unix time on Hetzner and DigitalOcean.
		if n > 1e9 {
			return time.Until(time.Unix(n, 0)).Round(time.Second)
		}
		return time.Duration(n) * time.Second
	}
	return 0
}

// relative is name below zone: "" for the zone itself.
func relative(name, zone string) string {
	if name == zone {
		return ""
	}
	return strings.TrimSuffix(name, "."+zone)
}

// Same reports whether two values of typ are the same record: addresses
// compared as addresses, names without case or trailing dot, TXT
// without quotes.
func Same(typ, a, b string) bool {
	return Normal(typ, a) == Normal(typ, b)
}

// Normal is v as Same compares it.
func Normal(typ, v string) string {
	v = strings.TrimSpace(v)
	switch typ {
	case "A", "AAAA":
		if ip, err := netip.ParseAddr(v); err == nil {
			return ip.String()
		}
	case "TXT":
		return unquote(v)
	case "CNAME", "NS", "MX":
		return strings.ToLower(strings.TrimSuffix(v, "."))
	}
	return v
}

// unquote joins a TXT value's quoted strings ("a" "b" is ab).
func unquote(v string) string {
	if !strings.HasPrefix(v, `"`) {
		return v
	}
	var b strings.Builder
	in, esc := false, false
	for _, r := range v {
		switch {
		case esc:
			b.WriteRune(r)
			esc = false
		case r == '\\' && in:
			esc = true
		case r == '"':
			in = !in
		case in:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// quote is a TXT value as the zone-file form some APIs want.
func quote(v string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(v) + `"`
}

// missing is values not among have (compared with Same).
func missing(typ string, values, have []string) []string {
	var out []string
	for _, v := range values {
		found := false
		for _, h := range have {
			if Same(typ, v, h) {
				found = true
				break
			}
		}
		if !found {
			out = append(out, v)
		}
	}
	return out
}

// group turns flat (type, value) pairs into Records, in first-seen order.
func group(pairs [][2]string) []Record {
	var out []Record
	idx := map[string]int{}
	for _, p := range pairs {
		i, ok := idx[p[0]]
		if !ok {
			i = len(out)
			idx[p[0]] = i
			out = append(out, Record{Type: p[0]})
		}
		out[i].Values = append(out[i].Values, Normal(p[0], p[1]))
	}
	return out
}
