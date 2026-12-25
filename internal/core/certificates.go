package core

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/acmedns"
	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/certificates"
	"github.com/NordTempo/tempoDock/internal/core/hostcerts"
	"github.com/NordTempo/tempoDock/internal/node/remote"
	"github.com/NordTempo/tempoDock/internal/store"
)

type certsHost struct{ c *Core }

var _ certificates.Host = certsHost{}

func (h certsHost) ServesUploads(s store.Server) (string, bool) {
	if !h.c.servesUploads(s) {
		return "", false
	}
	return h.c.ingressOf(s).baseDomain, true
}

func (h certsHost) TunnelOnly(host, status, base string) bool {
	return status != "" && (!atOrUnderBase(host, base) || recordReady(status))
}

func (h certsHost) ApplyServers(ctx context.Context, servers []store.Server) bool {
	return h.c.applyServers(ctx, servers)
}

func (h certsHost) KickWildcards() { h.c.kickWildcards() }

func (c *Core) servesUploads(srv store.Server) bool {
	ing := c.installedIngress(srv)
	return ing.mode == apitypes.IngressDirect && !ing.plainHTTP && c.takesUploads(srv.ID)
}

func (c *Core) takesUploads(serverID int64) bool {
	return serverID == c.localID || c.nodes != nil && c.nodes.State(serverID).Hello.Protocol >= remote.UploadedCertProtocol
}

// privateReason says why Dock's own name at a private address has no
// certificate, and how it gets one: over the server's base domain, as an
// upload serves apps' domains only.
func (c *Core) privateReason(host string, ing serverIngress) string {
	_, parent, _ := strings.Cut(host, ".")
	if !strings.Contains(parent, ".") {
		parent = host
	}
	connect := "connect the DNS provider that holds %s (`dock dns add --platform`)"
	way := fmt.Sprintf("make %s the server's base domain (`dock server update <server> --base-domain %s`)", parent, parent)
	switch {
	case wildcardCovers(ing.baseDomain, host):
		way = fmt.Sprintf(connect, ing.baseDomain)
	case !c.wildcardZoned(parent):
		way = fmt.Sprintf(connect, parent) + " and " + way
	}
	return "No certificate, so https fails: Let's Encrypt can't reach a private address. A platform operator can " + way + ", and Dock gets one for every name under it"
}

type hostCertsHost struct{ c *Core }

var _ hostcerts.Host = hostCertsHost{}

func (h hostCertsHost) Needs(ctx context.Context, d hostcerts.Domain) (bool, error) {
	srv, err := h.c.store.GetServer(ctx, d.ServerID)
	if err != nil {
		return false, err
	}
	ing := h.c.installedIngress(srv)
	return ing.mode == apitypes.IngressDirect && !ing.plainHTTP &&
		!h.c.certs.Covers(d.OrgID, d.Hostname) && !h.c.underWildcard(ing, d.Hostname), nil
}

func (h hostCertsHost) Zoned(org int64, host string) bool {
	cf, dz := h.c.certZone(org, strings.TrimPrefix(host, "*."))
	return cf != nil || dz != nil
}

func (h hostCertsHost) Order(ctx context.Context, org int64, names []string, attempts int64) (acmedns.Certificate, *hostcerts.Failure) {
	return h.c.orderCertificate(ctx, org, names, attempts)
}

func (h hostCertsHost) Serve(ctx context.Context, d hostcerts.Domain) {
	ss, err := h.c.scopeOf(ctx, d.ServiceID)
	if err != nil {
		h.c.log.Error("apply routes with a domain's certificate", "domain", d.Hostname, "err", err)
		return
	}
	h.c.applyRoutesOf(ctx, []int64{ss.env.ServerID}, d.ServiceID)
	h.c.routeReady(d.Hostname)
}

func (h hostCertsHost) Check(ctx context.Context, d hostcerts.Domain) {
	row, err := h.c.store.GetServiceDomain(ctx, store.GetServiceDomainParams{Hostname: d.Hostname, ServiceID: d.ServiceID})
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, domainServerTimeout)
	defer cancel()
	h.c.checkDomain(ctx, row, new(time.Time))
}

func (h hostCertsHost) Audit(ctx context.Context, d hostcerts.Domain, action, summary string) {
	ss, err := h.c.scopeOf(ctx, d.ServiceID)
	if err != nil {
		return
	}
	h.c.audit(ctx, System.InOrg(d.OrgID), action, &ss.project, &ss.env, ss.String(), summary)
}

const platformZoneBroken = "the platform's DNS connection that holds its zone isn't working, and a platform operator has to fix it"

// privateCertificate says where the certificate of a domain at a private
// address is, one no certificate authority can visit: on its way over a
// connected DNS zone, or what is in the way.
func (c *Core) privateCertificate(ctx context.Context, org int64, d store.Domain, ing serverIngress) (apitypes.DomainStatus, string) {
	const why = "No certificate, so https fails: "
	var failed string
	var err error
	switch {
	case c.underWildcard(ing, d.Hostname):
		if failed, err = c.store.GetWildcardCertificateError(ctx, ing.baseDomain); failed != "" {
			failed = platformZoneBroken
		}
	case hostCertsHost{c}.Zoned(org, d.Hostname):
		failed, err = c.store.GetDomainCertificateError(ctx, d.ID)
	default:
		return apitypes.DomainError, why + "Let's Encrypt can't reach a private address. Connect its DNS provider (`dock dns add`, or `dock cloudflare add`) and Dock gets one, or upload one that names it (`dock certificate add`)"
	}
	switch {
	case err != nil && !store.IsNotFound(err):
		return apitypes.DomainError, "could not check: " + err.Error()
	case failed != "":
		return apitypes.DomainError, why + failed
	}
	return apitypes.DomainIssuingCertificate, ""
}

// underWildcard reports whether host gets its certificate from the
// wildcard of its server's base domain, held or on its way.
func (c *Core) underWildcard(ing serverIngress, host string) bool {
	if !wildcardCovers(ing.baseDomain, host) {
		return false
	}
	c.wild.mu.Lock()
	_, held := c.wild.certs[ing.baseDomain]
	c.wild.mu.Unlock()
	return held || c.wildcardZoned(ing.baseDomain)
}

// AddCertificate uploads a certificate for the org's domains
// (certificates.Service.Add). It takes certificates.manage, which only a
// grant on the whole org holds (domains edit there): it changes how
// every project's domains are served.
func (c *Core) AddCertificate(ctx context.Context, a Actor, req apitypes.AddCertificateRequest) (apitypes.Certificate, error) {
	if err := a.requireUnlimited(apitypes.ScopeDeploy, "uploading a certificate"); err != nil {
		return apitypes.Certificate{}, err
	}
	out, err := c.certs.Add(ctx, a.OrgID, a.Name, req)
	if err != nil {
		return out, err
	}
	c.audit(ctx, a, "certificate.upload", nil, nil, out.Names[0],
		fmt.Sprintf("uploaded a certificate for %s from %s, valid until %s", strings.Join(out.Names, ", "), out.Issuer, out.NotAfter.UTC().Format(time.DateOnly)))
	return out, nil
}

// ListCertificates returns the org's uploaded certificates, newest first,
// with the domains each serves, in every project: for those who manage
// them. Everyone else sees a domain's certificate on the domain.
func (c *Core) ListCertificates(ctx context.Context, a Actor) ([]apitypes.Certificate, error) {
	if err := a.requireUnlimited(apitypes.ScopeDeploy, "listing certificates"); err != nil {
		return nil, err
	}
	return c.certs.List(ctx, a.OrgID)
}

// RemoveCertificate deletes an uploaded certificate. Its domains get
// another upload that covers them, or on-demand certificates again.
func (c *Core) RemoveCertificate(ctx context.Context, a Actor, id int64) error {
	if err := a.requireUnlimited(apitypes.ScopeDeploy, "removing a certificate"); err != nil {
		return err
	}
	row, err := c.certs.Remove(ctx, a.OrgID, id)
	if err != nil {
		return err
	}
	c.audit(ctx, a, "certificate.remove", nil, nil, strings.Fields(row.Names)[0],
		fmt.Sprintf("removed the certificate for %s from %s", strings.ReplaceAll(row.Names, " ", ", "), row.Issuer))
	return nil
}
