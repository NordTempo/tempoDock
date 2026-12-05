package core

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net"
	"slices"
	"strconv"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/config"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Dock's public address (ADR 0029): a hostname the control plane's Caddy
// serves the API and UI on, with a certificate like an app domain's,
// proxied to the loopback [public_listen]. The private [listen] address
// keeps working beside it. Operators set it from the console or with
// `dock address set`.

// publicHost is Dock's public address, "" when it has none.
func (c *Core) publicHost() string {
	if p := c.address.Load(); p != nil {
		return *p
	}
	return ""
}

// loadPublicHost reads the public address into memory, where routes and
// certificate checks read it.
func (c *Core) loadPublicHost(ctx context.Context) error {
	host, err := c.store.GetPublicHost(ctx)
	if store.IsNotFound(err) {
		host, err = "", nil
	}
	if err != nil {
		return fmt.Errorf("load public address: %w", err)
	}
	c.address.Store(&host)
	return nil
}

// controlURL is the URL of a hostname the control plane's Caddy serves:
// https://, or http:// when it serves plain HTTP, with the port when it
// isn't the default. A tunnel server is https:// at Cloudflare's edge.
func (c *Core) controlURL(host string) string {
	scheme, port := "https", c.cfg.Caddy.HTTPSPort
	switch {
	case c.cfg.Ingress.Mode == config.IngressCloudflareTunnel:
		port = 443
	case c.cfg.Caddy.DisableTLS:
		scheme, port = "http", c.cfg.Caddy.HTTPPort
	}
	if (scheme == "https" && port != 443) || (scheme == "http" && port != 80) {
		host = net.JoinHostPort(host, strconv.Itoa(port))
	}
	return scheme + "://" + host
}

// publicURL is Dock's public URL, "" without a public address. Links Dock
// hands out (invites, commit statuses) use it.
func (c *Core) publicURL() string {
	if host := c.publicHost(); host != "" {
		return c.controlURL(host)
	}
	return ""
}

// uiURL is where links to the UI point (commit statuses, Slack alerts):
// [hooks] ui_url, else Dock's public URL; "" with neither.
func (c *Core) uiURL() string { return cmp.Or(c.cfg.Hooks.UIURL, c.publicURL()) }

// Address describes where Dock is reached and checks the public address's
// DNS and certificate now. Operators only.
func (c *Core) Address(ctx context.Context, a Actor) (apitypes.Address, error) {
	if err := a.requirePlatform(PlatformView, "reading Dock's address"); err != nil {
		return apitypes.Address{}, err
	}
	return c.describeAddress(ctx)
}

// SetAddress makes host Dock's public address: the control plane's Caddy
// starts serving the API and UI there and gets it a certificate once its
// DNS points at the server. Operators only.
func (c *Core) SetAddress(ctx context.Context, a Actor, req apitypes.SetAddressRequest) (apitypes.Address, error) {
	if err := a.requirePlatform(PlatformSettings, "setting Dock's address"); err != nil {
		return apitypes.Address{}, err
	}
	host, err := normalizeHostname(req.Hostname)
	if err != nil {
		return apitypes.Address{}, err
	}
	if host == c.cfg.Hooks.PublicHost {
		return apitypes.Address{}, errf(apitypes.CodeHostnameTaken, "%s is this server's webhook hostname ([hooks] public_host); use another hostname", host)
	}
	d, err := c.store.GetDomainByHostname(ctx, host)
	switch {
	case err == nil:
		owner := "a service"
		if ss, err := c.scopeOf(ctx, d.ServiceID); err == nil {
			owner = ss.String()
		}
		return apitypes.Address{}, errf(apitypes.CodeHostnameTaken, "%s is a domain of %s; remove it there first, or use another hostname", host, owner)
	case !store.IsNotFound(err):
		return apitypes.Address{}, err
	}
	old := c.publicHost()
	if host != old {
		if err := c.storePublicHost(ctx, a, host); err != nil {
			return apitypes.Address{}, err
		}
		summary := "set Dock's public address to " + c.controlURL(host)
		if old != "" {
			summary = fmt.Sprintf("moved Dock's public address from %s to %s", old, host)
		}
		c.audit(ctx, a.platform(), "platform.address_set", nil, nil, host, summary)
	}
	return c.describeAddress(ctx)
}

// RemoveAddress stops serving Dock on its public address; it stays
// reachable at its private one. Operators only.
func (c *Core) RemoveAddress(ctx context.Context, a Actor) (apitypes.Address, error) {
	if err := a.requirePlatform(PlatformSettings, "removing Dock's address"); err != nil {
		return apitypes.Address{}, err
	}
	if old := c.publicHost(); old != "" {
		if err := c.storePublicHost(ctx, a, ""); err != nil {
			return apitypes.Address{}, err
		}
		c.audit(ctx, a.platform(), "platform.address_removed", nil, nil, old, "removed Dock's public address "+old)
	}
	return c.describeAddress(ctx)
}

// storePublicHost saves the public address and routes it. Every online
// server is rerouted too: login-protected services send visitors to
// Dock's address (ADR 0030); offline ones pick it up when they reconnect.
// A failed route apply leaves Caddy as it was; the address's status shows
// it, and the next apply (any deploy, or a restart) retries.
func (c *Core) storePublicHost(ctx context.Context, a Actor, host string) error {
	if err := c.store.SetPublicHost(ctx, store.SetPublicHostParams{PublicHost: host, UpdatedBy: a.Name, UpdatedAt: now()}); err != nil {
		return err
	}
	c.address.Store(&host)
	servers, err := c.store.ListServers(ctx)
	if err != nil {
		return err
	}
	for _, s := range servers {
		if s.ID != c.localID && !c.online(s.ID) {
			continue
		}
		if err := c.applyRoutes(ctx, s.ID); err != nil {
			c.log.Error("apply routes for the public address", "host", host, "server", s.Name, "err", err)
		}
	}
	return nil
}

// hostRecords are the DNS records that point host at a server with ing:
// its tunnel's CNAME, or an A or AAAA record per public address.
func hostRecords(host string, ing serverIngress) []apitypes.DNSRecord {
	out := []apitypes.DNSRecord{}
	if ing.mode == apitypes.IngressCloudflareTunnel {
		if ing.tunnel != "" {
			out = append(out, apitypes.DNSRecord{Type: "CNAME", Name: host, Value: ing.tunnel})
		}
		return out
	}
	for _, ip := range ing.publicIPs {
		out = append(out, apitypes.DNSRecord{Type: ipRecordType(ip), Name: host, Value: ip})
	}
	return out
}

// checkHost is a hostname of the control plane's own, like Dock's address
// or a public dashboard, as it works now: DNS, then its certificate. One
// DNS lookup and one TLS handshake with the local Caddy; the first
// handshake is what makes Caddy issue the certificate.
func (c *Core) checkHost(ctx context.Context, host string, ing serverIngress) (apitypes.DomainStatus, string, node.DomainCheck) {
	check, err := c.rt.CheckDomain(ctx, host, "")
	switch {
	case err != nil:
		return apitypes.DomainError, "could not check: " + err.Error(), check
	case !check.DNSOK:
		reason := check.Error
		if reason == "" {
			reason = fmt.Sprintf("%s resolves to %v; expected %v", host, check.ResolvedIPs, check.ExpectedIPs)
		}
		return apitypes.DomainWaitingForDNS, reason, check
	case ing.plainHTTP || check.CertificateOK:
		return apitypes.DomainActive, "", check
	case check.Error != "":
		return apitypes.DomainError, check.Error, check
	default:
		return apitypes.DomainIssuingCertificate, "DNS is right and Caddy is getting a certificate. If this lasts more than a few minutes, check that ports 80 and 443 reach this server.", check
	}
}

// describeAddress is Address without the permission check. The check is
// one DNS lookup and one TLS handshake with the local Caddy; the first
// handshake is what makes Caddy issue the certificate.
func (c *Core) describeAddress(ctx context.Context) (apitypes.Address, error) {
	out := apitypes.Address{PrivateURL: "http://" + c.cfg.Listen, DNSRecords: []apitypes.DNSRecord{}}
	var err error
	if out.Wildcards, err = c.wildcards(ctx); err != nil {
		return out, err
	}
	host := c.publicHost()
	if host == "" {
		return out, nil
	}
	srv, err := c.store.GetLocalServer(ctx)
	if err != nil {
		return out, err
	}
	ing := c.ingressOf(srv)
	out.Hostname, out.URL = host, c.controlURL(host)
	out.DNSRecords = hostRecords(host, ing)
	var check node.DomainCheck
	out.Status, out.StatusReason, check = c.checkHost(ctx, host, ing)
	at := now()
	out.CheckedAt, out.ResolvedIPs = &at, slices.Clone(check.ResolvedIPs)
	return out, nil
}

// withControlRoutes adds the control plane's own routes to its server's
// routing table: Dock's public address, proxied to [public_listen] with
// the client's address; the webhook route on [hooks] public_host, only
// paths under gitHookPath, to the loopback hooks listener; sites'
// public dashboards to [analytics] stats_listen and published status
// pages to [status] listen, both with the client's address. A domain
// with the same hostname (added before the setting) keeps it, and that
// route is left out. All of them hold requests while the daemon
// restarts (an update), instead of answering 502.
func (c *Core) withControlRoutes(serverID int64, routes []node.Route) []node.Route {
	if serverID != c.localID {
		return routes
	}
	taken := func(host string) bool {
		for _, r := range routes {
			if slices.Contains(r.Hostnames, host) {
				c.log.Warn("a control plane hostname is also a domain; it is not routed", "host", host)
				return true
			}
		}
		return false
	}
	var own []node.Route
	if host := c.publicHost(); host != "" && !taken(host) {
		own = append(own, node.Route{Hostnames: []string{host}, Upstream: c.cfg.PublicListen, ClientIPHeader: ClientIPHeader})
	}
	if host := c.cfg.Hooks.PublicHost; host != "" && !taken(host) {
		own = append(own, node.Route{Hostnames: []string{host}, Upstream: c.cfg.Hooks.Listen, PathPrefix: gitHookPath})
	}
	// Sites' public dashboards (ADR 0037), on a listener of their own.
	if m := c.analytics.public.hosts.Load(); m != nil && len(*m) > 0 {
		var hosts []string
		for _, h := range slices.Sorted(maps.Keys(*m)) {
			if !taken(h) {
				hosts = append(hosts, h)
			}
		}
		if len(hosts) > 0 {
			own = append(own, node.Route{Hostnames: hosts, Upstream: c.cfg.Analytics.StatsListen, ClientIPHeader: ClientIPHeader})
		}
	}
	// Published status pages (ADR 0073), on a listener of their own.
	if listen := c.cfg.Status.Listen; listen != "" {
		var hosts []string
		for _, h := range slices.Sorted(slices.Values(c.publishedStatusHosts())) {
			if !taken(h) {
				hosts = append(hosts, h)
			}
		}
		if len(hosts) > 0 {
			own = append(own, node.Route{Hostnames: hosts, Upstream: listen, ClientIPHeader: ClientIPHeader})
		}
	}
	for i := range own {
		own[i].Hold = true
	}
	return append(routes, own...)
}

// ClientIPHeader is the request header Caddy sets to the client's address
// on Dock's public address, overwriting whatever the client sent. The
// public listener reads it, and nothing else does (api.Public).
const ClientIPHeader = "X-Dock-Client-Ip"
