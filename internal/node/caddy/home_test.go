package caddy

import (
	"context"
	"crypto/x509"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"
)

// TestCheckDomainPrivate: a name on a private address works on that
// network when this server answers there, and is a mistake when it
// doesn't. Neither visits https the way a stranger would, and nothing is
// asked to issue a certificate that can't come.
func TestCheckDomainPrivate(t *testing.T) {
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set(MarkerHeader, "srv-1")
		w.WriteHeader(http.StatusPermanentRedirect)
	}))
	defer plain.Close()
	handshakes := 0
	secure := httptest.NewUnstartedServer(http.NotFoundHandler())
	secure.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			handshakes++
		}
	}
	secure.StartTLS()
	defer secure.Close()
	trusted := x509.NewCertPool()
	trusted.AddCert(secure.Certificate())

	for name, tc := range map[string]struct {
		resolved []string
		world    string // what the zone's own name server answers; empty: none could be asked
		covered  []string
		dnsOK    bool
		certOK   bool
		private  bool
		shakes   int
		errHas   string
	}{
		"home, no certificate":     {resolved: []string{"192.168.1.20"}, world: "192.168.1.20", dnsOK: true, private: true},
		"home, wildcard loaded":    {resolved: []string{"192.168.1.20"}, world: "192.168.1.20", covered: []string{"*.example.com"}, dnsOK: true, certOK: true, private: true, shakes: 1},
		"home, zone unknown":       {resolved: []string{"192.168.1.20"}, dnsOK: true, certOK: true, private: true, shakes: 1},
		"home here, public abroad": {resolved: []string{"192.168.1.20"}, world: "203.0.113.10", dnsOK: true, certOK: true, shakes: 1},
		"wrong private address":    {resolved: []string{"10.0.0.5"}, private: true, errHas: "10.0.0.5, a private address where this server doesn't answer"},
	} {
		t.Run(name, func(t *testing.T) {
			handshakes = 0
			p, err := New(Options{
				AdminSocket: "/x", HTTPPort: 80, HTTPSPort: secure.Listener.Addr().(*net.TCPAddr).Port, AskURL: "http://127.0.0.1:1/ask",
				PublicIPs: []string{"203.0.113.10"}, ServerMarker: "srv-1",
			})
			if err != nil {
				t.Fatal(err)
			}
			p.rootCAs = trusted
			p.hosts.Store(&askSet{covered: tc.covered})
			p.lookupIP = func(context.Context, string) ([]net.IPAddr, error) {
				var addrs []net.IPAddr
				for _, ip := range tc.resolved {
					addrs = append(addrs, net.IPAddr{IP: net.ParseIP(ip)})
				}
				return addrs, nil
			}
			p.lookupNS = func(context.Context, string) ([]*net.NS, error) {
				if tc.world == "" {
					return nil, &net.DNSError{IsNotFound: true}
				}
				return []*net.NS{{Host: "ns1.example.net."}}, nil
			}
			p.lookupAt = func(context.Context, string, string) ([]netip.Addr, error) {
				return []netip.Addr{netip.MustParseAddr(tc.world)}, nil
			}
			p.dialPublic = func(ctx context.Context, network, addr string) (net.Conn, error) {
				if addr != "192.168.1.20:80" {
					return nil, &net.OpError{Op: "dial", Err: net.UnknownNetworkError(addr)}
				}
				var d net.Dialer
				return d.DialContext(ctx, network, plain.Listener.Addr().String())
			}

			start := time.Now()
			dc, err := p.CheckDomain(context.Background(), "home.example.com", "")
			if err != nil {
				t.Fatal(err)
			}
			if dc.DNSOK != tc.dnsOK || dc.CertificateOK != tc.certOK || dc.Private != tc.private || handshakes != tc.shakes {
				t.Errorf("DNSOK=%v CertificateOK=%v Private=%v after %d handshakes, want %v %v %v %d (%+v)",
					dc.DNSOK, dc.CertificateOK, dc.Private, handshakes, tc.dnsOK, tc.certOK, tc.private, tc.shakes, dc)
			}
			if tc.errHas == "" && dc.Error != "" || !strings.Contains(dc.Error, tc.errHas) {
				t.Errorf("Error = %q, want it to contain %q", dc.Error, tc.errHas)
			}
			if took := time.Since(start); took > 2*time.Second {
				t.Errorf("took %s", took)
			}
		})
	}
}
