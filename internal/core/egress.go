package core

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

type egressGuard struct {
	what string
	// private also refuses what the app firewall keeps apps from (RFC 1918,
	// CGNAT and the tailnet, unique local IPv6, the Docker bridges): set
	// for everything an org configures (log drains, its alert channels,
	// status page hooks), which would otherwise reach the LAN and other
	// orgs' containers. Only the platform's alert channels, which the
	// operator configures, may reach a homelab's LAN (ADR 0020).
	private bool

	allow []netip.Prefix

	loopback atomic.Bool
}

// addrErr says why nothing can be sent to ip, or nil. Loopback would
// reach the daemon's own loopback-only services (the internal listener,
// the registry) past the app firewall; link-local holds cloud metadata
// (169.254.169.254). Private, CGNAT and tailnet addresses are fine for
// the platform's alerts, where a homelab's ntfy or chat bridge lives (ADR
// 0020), and refused for what orgs configure (g.private, ADR 0046, ADR
// 0062) unless the operator allows them for apps (g.allow). Uptime probes refuse the
// same addresses (httpkit.IsSelfAddr, IsInternalAddr). An IPv6 address
// that carries an IPv4 one (NAT64, 6to4) is judged, and named, as that
// IPv4 address.
func (g *egressGuard) addrErr(ip netip.Addr) error {
	ip = httpkit.EffectiveAddr(ip)
	switch {
	case httpkit.IsSelfAddr(ip):
		if g.loopback.Load() {
			return nil
		}
		return egressRefused(fmt.Sprintf("%s is this server itself; %s go to other hosts (use the receiver's LAN, tailnet or public address)", ip, g.what))
	case httpkit.IsInternalAddr(ip):
		return egressRefused(fmt.Sprintf("%s is a link-local, multicast or cloud metadata address; %s can't go there", ip, g.what))
	case g.private && firewall.Blocked(ip) && !slices.ContainsFunc(g.allow, func(p netip.Prefix) bool { return p.Contains(ip) }):
		return egressRefused(fmt.Sprintf("%s is a private address (LAN, tailnet or container network); %s go only to public addresses, so use the receiver's public address", ip, g.what))
	}
	return nil
}

type egressRefused string

func (e egressRefused) Error() string { return string(e) }

func (g *egressGuard) hostErr(host string) error {
	host = strings.ToLower(host)
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		host = "127.0.0.1"
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		return g.addrErr(ip)
	}
	return nil
}

func (g *egressGuard) control(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return err
	}
	return g.addrErr(ap.Addr())
}
