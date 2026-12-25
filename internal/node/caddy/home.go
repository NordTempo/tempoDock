package caddy

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/httpkit"
	"github.com/NordTempo/tempoDock/internal/node"
)

const (
	homeVisitTimeout = 5 * time.Second
	homeCertTimeout  = 3 * time.Second
	worldTimeout     = 6 * time.Second
	homeVisits       = 4

	// homeAgent is an uptime probe's: a visit with it wakes no sleeping app
	// and counts as nobody's.
	homeAgent = "dock-uptime/domain-check"
)

func onlyPrivate(ips []string) bool {
	return len(ips) > 0 && !slices.ContainsFunc(ips, func(s string) bool {
		ip, err := netip.ParseAddr(s)
		return err != nil || httpkit.IsPublicAddr(ip) || httpkit.IsSelfAddr(ip)
	})
}

// checkPrivate checks a hostname that resolves to private addresses only.
// Where this server answers at one, it works for the people on that
// network: DNS is right, and dc.Private says so unless the zone gives the
// rest of the world a public address. A proxy on that network may hold
// the certificate, so an https visit that ends at this server counts. A
// certificate authority can't reach a name without a public address:
// there only a certificate Dock loaded counts, and none is asked for.
func (p *Proxy) checkPrivate(ctx context.Context, hostname string, dc node.DomainCheck) (node.DomainCheck, error) {
	var world worldView
	var wg sync.WaitGroup
	wg.Go(func() { world = p.worldSees(ctx, hostname) })
	secure, plain := p.homeVisit(ctx, hostname, dc)
	wg.Wait()
	if ctx.Err() != nil {
		return dc, ctx.Err()
	}
	dc.Private = world != seesPublic
	switch {
	case secure != nil:
		secure.Private = dc.Private
		return *secure, nil
	case !plain && !dc.DNSOK && dc.Private:
		dc.LocalIP = localAddr(ctx)
		dc.Error = fmt.Sprintf("%s points at %s, a private address where this server doesn't answer", hostname, strings.Join(dc.ResolvedIPs, ", "))
		return dc, nil
	case !plain && !dc.DNSOK:
		dc.Error = p.wrongAddress(hostname, dc)
		return dc, nil
	}
	dc.DNSOK = true
	if p.opts.DisableTLS {
		return dc, nil
	}
	if world == seesPrivate {
		s, err := p.knownHosts(ctx)
		if err != nil {
			return dc, err
		}
		if !slices.ContainsFunc(s.covered, func(n string) bool { return covers(n, hostname) }) {
			return dc, nil
		}
	}
	cctx, cancel := ctx, context.CancelFunc(func() {})
	if dc.Private {
		cctx, cancel = context.WithTimeout(ctx, homeCertTimeout)
	}
	defer cancel()
	switch err := p.checkCertificate(cctx, hostname); {
	case ctx.Err() != nil:
		return dc, ctx.Err()
	case err == nil:
		dc.CertificateOK = true
	case !errors.Is(err, errNoCertYet):
		dc.Error = err.Error()
	}
	return dc, nil
}

// homeVisit visits hostname at its private addresses, all at once. It
// returns what an https answer from this server makes of dc, nil without
// one, and whether a plain answer came from it. An address of this server itself gets no https
// visit: Caddy would ask a certificate authority there.
func (p *Proxy) homeVisit(ctx context.Context, hostname string, dc node.DomainCheck) (secure *node.DomainCheck, plain bool) {
	if p.opts.ServerMarker == "" {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(ctx, homeVisitTimeout)
	defer cancel()
	own := p.ownAddrs()
	var mu sync.Mutex
	var wg sync.WaitGroup
	visit := func(scheme string, addr netip.Addr) {
		wg.Go(func() {
			resp, err := p.visit(ctx, homeAgent, scheme, hostname, []netip.Addr{addr})
			if err != nil {
				return
			}
			_ = resp.Body.Close()
			if resp.Header.Get(MarkerHeader) != p.opts.ServerMarker {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if scheme == "https" {
				seen := p.proxied(resp, hostname, dc)
				secure = &seen
			} else {
				plain = true
			}
		})
	}
	for _, ip := range dc.ResolvedIPs[:min(len(dc.ResolvedIPs), homeVisits)] {
		addr, err := netip.ParseAddr(ip)
		if err != nil || httpkit.IsInternalAddr(addr) {
			continue
		}
		visit("http", addr)
		if !slices.Contains(own, addr.Unmap()) {
			visit("https", addr)
		}
	}
	wg.Wait()
	return secure, plain
}

func (p *Proxy) ownAddrs() []netip.Addr {
	var own []netip.Addr
	for _, s := range p.opts.PublicIPs {
		if a, err := netip.ParseAddr(s); err == nil {
			own = append(own, a.Unmap())
		}
	}
	addrs, _ := p.interfaceAddrs()
	for _, a := range addrs {
		if ip, err := netip.ParsePrefix(a.String()); err == nil {
			own = append(own, ip.Addr().Unmap())
		}
	}
	return own
}

type worldView int

const (
	seesUnknown worldView = iota
	seesPublic
	seesPrivate
)

// worldSees asks hostname's zone what it tells the rest of the world. A
// name server on a private address is this network's own and can't say,
// nor can one that only names another zone's host with no public address
// here.
func (p *Proxy) worldSees(ctx context.Context, hostname string) worldView {
	ctx, cancel := context.WithTimeout(ctx, worldTimeout)
	defer cancel()
	zone := ""
	if nss, err := p.lookupNS(ctx, hostname); err == nil && len(nss) > 0 {
		zone = hostname
	}
	nss, err := p.zoneServers(ctx, hostname, zone)
	if err != nil {
		return seesUnknown
	}
	for _, ns := range nss {
		at, err := p.lookupIP(ctx, ns)
		if err != nil || !anyPublic(at) {
			continue
		}
		addrs, err := p.lookupAt(ctx, ns, hostname)
		var dnsErr *net.DNSError
		switch {
		case err == nil && slices.ContainsFunc(addrs, httpkit.IsPublicAddr):
			return seesPublic
		case err == nil:
			return seesPrivate
		case errors.As(err, &dnsErr) && dnsErr.IsNotFound:
			target, err := p.cnameAt(ctx, ns, hostname)
			if err != nil || target == "" || strings.EqualFold(target, hostname) {
				return seesPrivate
			}
			if at, err := p.lookupIP(ctx, target); err == nil && anyPublic(at) {
				return seesPublic
			}
			return seesUnknown
		}
	}
	return seesUnknown
}

func anyPublic(addrs []net.IPAddr) bool {
	return slices.ContainsFunc(addrs, func(a net.IPAddr) bool {
		ip, ok := netip.AddrFromSlice(a.IP)
		return ok && httpkit.IsPublicAddr(ip)
	})
}

// localAddr is this server's private address on its own network, the one
// its traffic leaves from, or empty. Nothing is sent to find it.
func localAddr(ctx context.Context) string {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "udp4", "192.0.2.1:9")
	if err != nil {
		return ""
	}
	defer func() { _ = conn.Close() }()
	if a, err := netip.ParseAddrPort(conn.LocalAddr().String()); err == nil && a.Addr().IsPrivate() {
		return a.Addr().String()
	}
	return ""
}
