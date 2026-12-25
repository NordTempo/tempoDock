package caddy

import (
	"cmp"
	"context"
	"crypto/x509"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestCheckDomainPrivate: a name on a private address works on that
// network when this server answers there, and is a mistake when it
// doesn't. A certificate that can't come is never asked for, and one
// that a public address or a proxy at home already gives still counts.
func TestCheckDomainPrivate(t *testing.T) {
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.UserAgent(), "dock-uptime/") {
			t.Errorf("visited as %q, which wakes a sleeping app", r.UserAgent())
		}
		w.Header().Set(MarkerHeader, "srv-1")
		w.WriteHeader(http.StatusPermanentRedirect)
	}))
	defer plain.Close()
	var handshakes atomic.Int32
	secure := httptest.NewUnstartedServer(http.NotFoundHandler())
	secure.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			handshakes.Add(1)
		}
	}
	secure.StartTLS()
	defer secure.Close()
	lan := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set(MarkerHeader, "srv-1")
	}))
	defer lan.Close()
	trusted := x509.NewCertPool()
	trusted.AddCert(secure.Certificate())
	own := func() ([]net.Addr, error) {
		return []net.Addr{&net.IPNet{IP: net.ParseIP("192.168.1.20"), Mask: net.CIDRMask(24, 32)}}, nil
	}

	for name, tc := range map[string]struct {
		host     string // home.example.com by default
		resolved []string
		world    string // what the zone's own name server answers; empty: none could be asked
		cname    string // what it names instead of an address; elsewhere.example.org is public
		ns       string // that name server's address, a public one by default
		covered  []string
		proxy    bool // another machine on the network answers https with its own certificate
		dnsOK    bool
		certOK   bool
		private  bool
		shakes   int
		errHas   string
	}{
		"home, no certificate":        {resolved: []string{"192.168.1.20"}, world: "192.168.1.20", dnsOK: true, private: true},
		"home, wildcard loaded":       {resolved: []string{"192.168.1.20"}, world: "192.168.1.20", covered: []string{"*.example.com"}, dnsOK: true, certOK: true, private: true, shakes: 1},
		"home, zone unknown":          {resolved: []string{"192.168.1.20"}, dnsOK: true, certOK: true, private: true, shakes: 1},
		"home, zone served at home":   {resolved: []string{"192.168.1.20"}, world: "192.168.1.20", ns: "192.168.1.1", dnsOK: true, certOK: true, private: true, shakes: 1},
		"home here, public abroad":    {resolved: []string{"192.168.1.20"}, world: "203.0.113.10", dnsOK: true, certOK: true, shakes: 1},
		"home here, proxied abroad":   {resolved: []string{"192.168.1.20"}, world: "198.51.100.7", dnsOK: true, certOK: true, shakes: 1},
		"home here, a name elsewhere": {resolved: []string{"192.168.1.20"}, cname: "elsewhere.example.org", dnsOK: true, certOK: true, shakes: 1},
		"a name that isn't there":     {resolved: []string{"192.168.1.20"}, cname: "gone.example.org", dnsOK: true, certOK: true, private: true, shakes: 1},
		"a zone's own name, abroad":   {host: "example.com", resolved: []string{"192.168.1.20"}, world: "203.0.113.10", dnsOK: true, certOK: true, shakes: 1},
		"a zone's own name, home":     {host: "example.com", resolved: []string{"192.168.1.20"}, world: "192.168.1.20", dnsOK: true, private: true},
		"behind a proxy at home":      {resolved: []string{"192.168.1.30"}, world: "192.168.1.30", proxy: true, dnsOK: true, certOK: true, private: true},
		"wrong private address":       {resolved: []string{"10.0.0.5"}, private: true, errHas: "10.0.0.5, a private address where this server doesn't answer"},
		"wrong at home, right abroad": {resolved: []string{"10.0.0.5"}, world: "203.0.113.10", errHas: "should point at 203.0.113.10"},
		"many wrong addresses":        {resolved: []string{"10.0.0.5", "10.0.0.6", "10.0.0.7", "10.0.0.8", "10.0.0.9"}, private: true, errHas: "doesn't answer"},
	} {
		t.Run(name, func(t *testing.T) {
			handshakes.Store(0)
			p, err := New(Options{
				AdminSocket: "/x", HTTPPort: 80, HTTPSPort: secure.Listener.Addr().(*net.TCPAddr).Port, AskURL: "http://127.0.0.1:1/ask",
				PublicIPs: []string{"203.0.113.10"}, ServerMarker: "srv-1",
			})
			if err != nil {
				t.Fatal(err)
			}
			p.rootCAs, p.interfaceAddrs = trusted, own
			host := cmp.Or(tc.host, "home.example.com")
			p.hosts.Store(&askSet{covered: tc.covered})
			p.lookupIP = func(_ context.Context, name string) ([]net.IPAddr, error) {
				if name == "ns1.example.net" {
					return []net.IPAddr{{IP: net.ParseIP(cmp.Or(tc.ns, "198.51.100.53"))}}, nil
				}
				if strings.HasSuffix(name, ".example.org") {
					if name != "elsewhere.example.org" {
						return nil, &net.DNSError{IsNotFound: true}
					}
					return []net.IPAddr{{IP: net.ParseIP("203.0.113.10")}}, nil
				}
				var addrs []net.IPAddr
				for _, ip := range tc.resolved {
					addrs = append(addrs, net.IPAddr{IP: net.ParseIP(ip)})
				}
				return addrs, nil
			}
			p.lookupNS = func(_ context.Context, zone string) ([]*net.NS, error) {
				if tc.world == "" && tc.cname == "" || zone != "example.com" {
					return nil, &net.DNSError{IsNotFound: true}
				}
				return []*net.NS{{Host: "ns1.example.net."}}, nil
			}
			p.cnameAt = func(context.Context, string, string) (string, error) { return tc.cname, nil }
			p.lookupAt = func(context.Context, string, string) ([]netip.Addr, error) {
				if tc.cname != "" {
					return nil, &net.DNSError{IsNotFound: true}
				}
				return []netip.Addr{netip.MustParseAddr(tc.world)}, nil
			}
			p.dialPublic = func(ctx context.Context, network, addr string) (net.Conn, error) {
				var d net.Dialer
				switch {
				case addr == "192.168.1.20:80":
					return d.DialContext(ctx, network, plain.Listener.Addr().String())
				case addr == "192.168.1.30:443" && tc.proxy:
					return d.DialContext(ctx, network, lan.Listener.Addr().String())
				case addr == "192.168.1.20:443":
					t.Error("visits this server itself over https")
				}
				return nil, &net.OpError{Op: "dial", Err: net.UnknownNetworkError(addr)}
			}

			start := time.Now()
			dc, err := p.CheckDomain(context.Background(), host, "")
			if err != nil {
				t.Fatal(err)
			}
			if dc.DNSOK != tc.dnsOK || dc.CertificateOK != tc.certOK || dc.Private != tc.private || int(handshakes.Load()) != tc.shakes {
				t.Errorf("DNSOK=%v CertificateOK=%v Private=%v after %d handshakes, want %v %v %v %d (%+v)",
					dc.DNSOK, dc.CertificateOK, dc.Private, handshakes.Load(), tc.dnsOK, tc.certOK, tc.private, tc.shakes, dc)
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
