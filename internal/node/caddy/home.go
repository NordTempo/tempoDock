package caddy

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/httpkit"
	"github.com/NordTempo/tempoDock/internal/node"
)

const (
	homeVisitTimeout = 3 * time.Second
	homeCertTimeout  = 3 * time.Second
	worldTimeout     = 6 * time.Second
)

func onlyPrivate(ips []string) bool {
	return len(ips) > 0 && !slices.ContainsFunc(ips, func(s string) bool {
		ip, err := netip.ParseAddr(s)
		return err != nil || httpkit.IsPublicAddr(ip) || httpkit.IsSelfAddr(ip)
	})
}

// checkPrivate checks a hostname that resolves to private addresses only.
// Where this server answers at one, it works for the people on that
// network: DNS is right, and dc.Private says so unless the rest of the
// world is told this server's public address. A certificate authority
// can't reach a private address, so only a certificate that is there
// already counts, and the check never waits for one to be issued.
func (p *Proxy) checkPrivate(ctx context.Context, hostname string, dc node.DomainCheck) (node.DomainCheck, error) {
	here := dc.DNSOK || slices.ContainsFunc(dc.ResolvedIPs, func(ip string) bool { return p.answersAt(ctx, hostname, ip) })
	if ctx.Err() != nil {
		return dc, ctx.Err()
	}
	if !here {
		dc.DNSOK, dc.Private, dc.LocalIP = false, true, localAddr(ctx)
		dc.Error = fmt.Sprintf("%s points at %s, a private address where this server doesn't answer", hostname, strings.Join(dc.ResolvedIPs, ", "))
		return dc, nil
	}
	world := p.worldSees(ctx, hostname)
	if ctx.Err() != nil {
		return dc, ctx.Err()
	}
	dc.DNSOK, dc.Private = true, world != seesServer
	s := p.hosts.Load()
	covered := s != nil && slices.ContainsFunc(s.covered, func(n string) bool { return covers(n, hostname) })
	if p.opts.DisableTLS || world == seesNoServer && !covered {
		return dc, nil
	}
	cctx, cancel := context.WithTimeout(ctx, homeCertTimeout)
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

func (p *Proxy) answersAt(ctx context.Context, hostname, ip string) bool {
	addr, err := netip.ParseAddr(ip)
	if err != nil || httpkit.IsInternalAddr(addr) || p.opts.ServerMarker == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, homeVisitTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+hostname+"/", nil)
	if err != nil {
		return false
	}
	req.Header.Set("User-Agent", "dock-domain-check")
	client := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return p.dialPublic(ctx, network, net.JoinHostPort(ip, "80"))
			},
			DisableKeepAlives: true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.Header.Get(MarkerHeader) == p.opts.ServerMarker
}

type worldView int

const (
	seesUnknown worldView = iota
	seesServer
	seesNoServer
)

func (p *Proxy) worldSees(ctx context.Context, hostname string) worldView {
	ctx, cancel := context.WithTimeout(ctx, worldTimeout)
	defer cancel()
	addrs, err := p.edgeAddrs(ctx, hostname, "")
	switch {
	case errors.Is(err, errNoAuthority) || ctx.Err() != nil:
		return seesUnknown
	case slices.ContainsFunc(addrs, func(a netip.Addr) bool {
		return httpkit.IsPublicAddr(a) && slices.Contains(p.opts.PublicIPs, a.String())
	}):
		return seesServer
	}
	return seesNoServer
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
