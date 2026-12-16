// Package egress guards and sends what Dock posts and dials out to
// addresses someone configured: alert channels, status page hooks, log
// drains, git hosts, registries, tracking checks and email. A Guard says
// which addresses one kind of traffic may reach; Post, Retry and Queue
// deliver JSON to a receiver in order, with backoff.
package egress

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"

	"github.com/NordTempo/tempoDock/internal/httpkit"
	"github.com/NordTempo/tempoDock/internal/node/firewall"
)

// Guard refuses the addresses one kind of outbound traffic may not reach.
// Set What (named in refusals, like "alerts"), and Private and Allow for
// what an org configures; use Control as a net.Dialer's Control so names
// are judged by the addresses they resolve to, and HostErr to refuse a
// literal address up front. The zero Guard refuses only this server
// itself and link-local addresses.
type Guard struct {
	What string
	// Private also refuses what the app firewall keeps apps from (RFC 1918,
	// CGNAT and the tailnet, unique local IPv6, the Docker bridges): set
	// for everything an org configures (log drains, its alert channels,
	// status page hooks), which would otherwise reach the LAN and other
	// orgs' containers. Only the platform's alert channels, which the
	// operator configures, may reach a homelab's LAN (ADR 0020).
	Private bool
	// Allow is what the operator lets apps reach despite Private
	// ([network] allow_private).
	Allow []netip.Prefix

	loopback atomic.Bool
}

// AllowLoopback lets the guarded traffic reach this server's own
// addresses, which it never may in production. For tests whose receivers
// listen on 127.0.0.1, and email, whose server may be local.
func (g *Guard) AllowLoopback(allow bool) { g.loopback.Store(allow) }

// Loopback says whether AllowLoopback let the traffic reach this server.
func (g *Guard) Loopback() bool { return g.loopback.Load() }

// AddrErr says why nothing can be sent to ip, or nil. Loopback would
// reach the daemon's own loopback-only services (the internal listener,
// the registry) past the app firewall; link-local holds cloud metadata
// (169.254.169.254). Private, CGNAT and tailnet addresses are fine for
// the platform's alerts, where a homelab's ntfy or chat bridge lives (ADR
// 0020), and refused for what orgs configure (Private, ADR 0046, ADR
// 0062) unless the operator allows them for apps (Allow). Uptime probes
// refuse the same addresses (httpkit.IsSelfAddr, IsInternalAddr). An IPv6
// address that carries an IPv4 one (NAT64, 6to4) is judged, and named, as
// that IPv4 address.
func (g *Guard) AddrErr(ip netip.Addr) error {
	ip = httpkit.EffectiveAddr(ip)
	switch {
	case httpkit.IsSelfAddr(ip):
		if g.loopback.Load() {
			return nil
		}
		return Refused(fmt.Sprintf("%s is this server itself; %s go to other hosts (use the receiver's LAN, tailnet or public address)", ip, g.What))
	case httpkit.IsInternalAddr(ip):
		return Refused(fmt.Sprintf("%s is a link-local, multicast or cloud metadata address; %s can't go there", ip, g.What))
	case g.Private && firewall.Blocked(ip) && !slices.ContainsFunc(g.Allow, func(p netip.Prefix) bool { return p.Contains(ip) }):
		return Refused(fmt.Sprintf("%s is a private address (LAN, tailnet or container network); %s go only to public addresses, so use the receiver's public address", ip, g.What))
	}
	return nil
}

// Refused is AddrErr's answer: a sentence for whoever configured the
// address.
type Refused string

func (e Refused) Error() string { return string(e) }

// HostErr is AddrErr for a URL's host when it is a literal address
// (localhost counts as one), and nil for a name, which Control judges
// once it resolves.
func (g *Guard) HostErr(host string) error {
	host = strings.ToLower(host)
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		host = "127.0.0.1"
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		return g.AddrErr(ip)
	}
	return nil
}

// Control is a net.Dialer's Control that refuses what AddrErr does.
func (g *Guard) Control(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return err
	}
	return g.AddrErr(ap.Addr())
}
