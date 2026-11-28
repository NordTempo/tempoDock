package caddy

import (
	"context"
	"crypto/x509"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
)

// TestCheckDomainTunnel runs tunnel-mode CheckDomain against a local TLS
// server that answers like Cloudflare would in each situation. The
// httptest certificate is valid for example.com.
func TestCheckDomainTunnel(t *testing.T) {
	var answer http.HandlerFunc
	cf := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { answer(w, r) }))
	cf.Config.ErrorLog = log.New(io.Discard, "", 0) // the invalid certificate case fails a handshake on purpose
	cf.StartTLS()
	t.Cleanup(cf.Close)
	trusted := x509.NewCertPool()
	trusted.AddCert(cf.Certificate())

	cloudflare := func(status int, marker, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("CF-Ray", "8a1b2c3d4e5f-OSL")
			w.Header().Set("Server", "cloudflare")
			if marker != "" {
				w.Header().Set(MarkerHeader, marker)
			}
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		}
	}
	for name, tc := range map[string]struct {
		answer    http.HandlerFunc
		dialErr   error
		untrusted bool
		ok        bool
		errHas    string
	}{
		"this server":            {answer: cloudflare(200, "srv-1", "hi"), ok: true},
		"this server, redirect":  {answer: cloudflare(308, "srv-1", ""), ok: true},
		"this server, no route":  {answer: cloudflare(404, "srv-1", notFoundPage), ok: true},
		"another dock server":    {answer: cloudflare(200, "srv-2", ""), errHas: "served by another Dock server"},
		"tunnel down":            {answer: cloudflare(530, "", "error code: 1033"), errHas: "cloudflared is running"},
		"origin dns error page":  {answer: cloudflare(530, "", "<title>Error 1016</title>"), errHas: "error 1016"},
		"caddy down":             {answer: cloudflare(502, "", "Bad Gateway"), errHas: "forwards to http://127.0.0.1:8080"},
		"some other site on cf":  {answer: cloudflare(200, "", "<html>"), errHas: "not to this server"},
		"not through cloudflare": {answer: func(http.ResponseWriter, *http.Request) {}, errHas: "does not go through Cloudflare"},
		"no dns records":         {dialErr: &net.DNSError{Err: "no such host", Name: "example.com", IsNotFound: true}, errHas: "no DNS records yet; add a proxied CNAME record pointing at this server's tunnel, abc.cfargotunnel.com"},
		"invalid certificate":    {answer: cloudflare(200, "srv-1", ""), untrusted: true, errHas: "certificate served for example.com is not valid"},
	} {
		t.Run(name, func(t *testing.T) {
			answer = tc.answer
			p, err := New(Options{AdminSocket: "/x", Ingress: IngressCloudflareTunnel, HTTPPort: 8080, ServerMarker: "srv-1", TunnelHostname: "abc.cfargotunnel.com"})
			if err != nil {
				t.Fatal(err)
			}
			p.rootCAs = trusted
			if tc.untrusted {
				p.rootCAs = x509.NewCertPool()
			}
			p.dialPublic = func(ctx context.Context, network, _ string) (net.Conn, error) {
				if tc.dialErr != nil {
					return nil, tc.dialErr
				}
				var d net.Dialer
				return d.DialContext(ctx, network, cf.Listener.Addr().String())
			}

			dc, err := p.CheckDomain(context.Background(), "example.com", "")
			if err != nil {
				t.Fatal(err)
			}
			if dc.DNSOK != tc.ok || dc.CertificateOK != tc.ok {
				t.Errorf("DNSOK=%v CertificateOK=%v, want both %v (%+v)", dc.DNSOK, dc.CertificateOK, tc.ok, dc)
			}
			if tc.errHas == "" && dc.Error != "" || !strings.Contains(dc.Error, tc.errHas) {
				t.Errorf("Error = %q, want it to contain %q", dc.Error, tc.errHas)
			}
		})
	}
}

// TestCheckDomainAtZoneServers looks a hostname up at its zone's own name
// servers, not the server's resolver, and visits the address they give
// with the hostname as SNI and Host. The zone comes from the control
// plane, or is found above the hostname; without name servers to ask, or
// for an unmanaged hostname they know no address of, the server's
// resolver is used as before.
func TestCheckDomainAtZoneServers(t *testing.T) {
	var seen struct{ host, sni string }
	edge := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.host, seen.sni = r.Host, r.TLS.ServerName
		w.Header().Set("CF-Ray", "8a1b2c3d4e5f-OSL")
		w.Header().Set(MarkerHeader, "srv-1")
	}))
	edge.StartTLS()
	t.Cleanup(edge.Close)
	trusted := x509.NewCertPool()
	trusted.AddCert(edge.Certificate()) // valid for *.example.com
	notFound := &net.DNSError{Err: "no such host", Name: "web.example.com.", IsNotFound: true}

	for name, tc := range map[string]struct {
		ingress   Ingress
		zone      string
		ns        error        // from the NS lookup
		addrs     []netip.Addr // from the zone's name server
		lookupErr error
		dialed    string // "" for no visit
		ok        bool
		errHas    string
	}{
		"zone from the control plane": {ingress: IngressDirect, zone: "example.com", addrs: []netip.Addr{netip.MustParseAddr("2606:4700::1"), netip.MustParseAddr("104.16.0.1")}, dialed: "104.16.0.1:443", ok: true},
		"zone found above it":         {ingress: IngressCloudflareTunnel, addrs: []netip.Addr{netip.MustParseAddr("104.16.0.1")}, dialed: "104.16.0.1:443", ok: true},
		"no such name yet":            {ingress: IngressCloudflareTunnel, zone: "example.com", lookupErr: notFound, errHas: "no DNS records yet"},
		"only a private address":      {ingress: IngressCloudflareTunnel, zone: "example.com", addrs: []netip.Addr{netip.MustParseAddr("10.0.0.5")}, errHas: "no public address"},
		"no name servers found":       {ingress: IngressCloudflareTunnel, ns: notFound, dialed: "web.example.com:443", ok: true},
		"unmanaged, no address there": {ingress: IngressCloudflareTunnel, lookupErr: notFound, dialed: "web.example.com:443", ok: true}, // a CNAME out of the zone
	} {
		t.Run(name, func(t *testing.T) {
			p, err := New(Options{AdminSocket: "/x", Ingress: tc.ingress, HTTPPort: 8080, HTTPSPort: 8443, DisableTLS: true, ServerMarker: "srv-1", PublicIPs: []string{"203.0.113.1"}})
			if err != nil {
				t.Fatal(err)
			}
			p.rootCAs = trusted
			p.lookupIP = func(context.Context, string) ([]net.IPAddr, error) {
				t.Error("looked up through the server's resolver")
				return nil, notFound
			}
			p.lookupNS = func(_ context.Context, name string) ([]*net.NS, error) {
				if name != "example.com" {
					t.Errorf("NS lookup of %s, want example.com", name)
				}
				if tc.ns != nil {
					return nil, tc.ns
				}
				return []*net.NS{{Host: "ada.ns.cloudflare.com."}}, nil
			}
			p.lookupAt = func(_ context.Context, ns, host string) ([]netip.Addr, error) {
				if ns != "ada.ns.cloudflare.com" || host != "web.example.com" {
					t.Errorf("asked %s about %s", ns, host)
				}
				return tc.addrs, tc.lookupErr
			}
			var dialed string
			p.dialPublic = func(ctx context.Context, network, addr string) (net.Conn, error) {
				if dialed == "" {
					dialed = addr
				}
				var d net.Dialer
				return d.DialContext(ctx, network, edge.Listener.Addr().String())
			}
			seen.host, seen.sni = "", ""

			dc, err := p.CheckDomain(context.Background(), "web.example.com", tc.zone)
			if err != nil {
				t.Fatal(err)
			}
			if dc.DNSOK != tc.ok || dc.CertificateOK != tc.ok || !strings.Contains(dc.Error, tc.errHas) {
				t.Errorf("check = %+v; want ok %v, error with %q", dc, tc.ok, tc.errHas)
			}
			if dialed != tc.dialed {
				t.Errorf("dialed %q, want %q", dialed, tc.dialed)
			}
			if tc.ok && (seen.host != "web.example.com" || seen.sni != "web.example.com") {
				t.Errorf("edge saw Host %q, SNI %q", seen.host, seen.sni)
			}
		})
	}
}
