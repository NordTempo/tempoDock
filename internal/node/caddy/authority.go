package caddy

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/sorted"
)

// authLookupTimeout bounds one question to one name server.
const authLookupTimeout = 5 * time.Second

// errNoAuthority means hostname's zone or its name servers couldn't be
// found, or none of them answered: the check visits through the server's
// resolver instead, as before.
var errNoAuthority = errors.New("no answer from the zone's name servers")

// edgeAddrs looks hostname up at its zone's own name servers instead of
// the server's caching resolver. A lookup made before Cloudflare had the
// record is cached there as "no such name" for the zone's negative TTL
// (up to 30 minutes on Cloudflare zones), and every check until then
// would see it. zone is hostname's zone when the control plane knows it,
// "" to find it among the names above hostname.
//
// It returns the public addresses, IPv4 first; a *net.DNSError with
// IsNotFound when the zone has no such name yet; errNoAuthority when no
// name server could be asked.
func (p *Proxy) edgeAddrs(ctx context.Context, hostname, zone string) ([]netip.Addr, error) {
	nss, err := p.zoneServers(ctx, hostname, zone)
	if err != nil {
		return nil, err
	}
	var errs []error
	for _, ns := range nss {
		addrs, err := p.lookupAt(ctx, ns, hostname)
		var dnsErr *net.DNSError
		switch {
		case err == nil:
			return publicAddrs(hostname, addrs)
		case errors.As(err, &dnsErr) && dnsErr.IsNotFound:
			return nil, err
		case ctx.Err() != nil:
			return nil, ctx.Err()
		}
		errs = append(errs, err)
	}
	return nil, fmt.Errorf("%w: %w", errNoAuthority, errors.Join(errs...))
}

// zoneServers returns the name servers of zone, or with zone "" of the
// nearest name above hostname that has some. The search starts above
// hostname: asking about hostname itself through the caching resolver
// would cache its "no such name" all the same.
func (p *Proxy) zoneServers(ctx context.Context, hostname, zone string) ([]string, error) {
	names := []string{zone}
	if zone == "" {
		names = nil
		for rest := hostname; ; {
			_, parent, ok := strings.Cut(rest, ".")
			if !ok || !strings.Contains(parent, ".") {
				break
			}
			names, rest = append(names, parent), parent
		}
	}
	for _, name := range names {
		nss, err := p.lookupNS(ctx, name)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err == nil && len(nss) > 0 {
			out := make([]string, len(nss))
			for i, ns := range nss {
				out[i] = strings.TrimSuffix(ns.Host, ".")
			}
			return out, nil
		}
	}
	return nil, errNoAuthority
}

// lookupAt asks the name server ns for host's addresses, as a rooted
// name so the resolver's search domains aren't tried.
func lookupAt(ctx context.Context, ns, host string) ([]netip.Addr, error) {
	ctx, cancel := context.WithTimeout(ctx, authLookupTimeout)
	defer cancel()
	return resolverAt(ns).LookupNetIP(ctx, "ip", host+".")
}

func cnameAt(ctx context.Context, ns, host string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, authLookupTimeout)
	defer cancel()
	name, err := resolverAt(ns).LookupCNAME(ctx, host+".")
	return strings.TrimSuffix(name, "."), err
}

func resolverAt(ns string) *net.Resolver {
	var d net.Dialer
	return &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return d.DialContext(ctx, network, net.JoinHostPort(ns, "53"))
	}}
}

// publicAddrs keeps the public unicast addresses of addrs, IPv4 first: a
// check visits only an address a visitor could reach, never a private
// or loopback one a zone happens to name.
func publicAddrs(hostname string, addrs []netip.Addr) ([]netip.Addr, error) {
	var out []netip.Addr
	for _, a := range addrs {
		if a = a.Unmap(); a.IsGlobalUnicast() && !a.IsPrivate() {
			out = append(out, a)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s resolves to no public address (%v)", hostname, addrs)
	}
	sorted.StableBy(out, func(a, b netip.Addr) int {
		switch {
		case a.Is4() == b.Is4():
			return 0
		case a.Is4():
			return -1
		}
		return 1
	})
	return out, nil
}
