package core

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/certificates"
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

// privateReason says why a name at a private address has no certificate,
// and the ways to one on its server. An upload serves apps' domains, not
// Dock's own address.
func (c *Core) privateReason(host string, ing serverIngress, upload bool) string {
	const why = "No certificate, so https fails: Let's Encrypt can't reach a private address. "
	const uploads = "pload one that names it (`dock certificate add`)"
	_, parent, _ := strings.Cut(host, ".")
	apex := !strings.Contains(parent, ".")
	if apex {
		parent = host
	}
	connect := "connect the DNS provider that holds %s (`dock dns add --platform`)"
	var way string
	switch covered := wildcardCovers(ing.baseDomain, host); {
	case covered:
		way = fmt.Sprintf(connect, ing.baseDomain)
	case upload && (ing.baseDomain != "" || apex):
		return why + "U" + uploads
	default:
		way = fmt.Sprintf("make %s the server's base domain (`dock server update <server> --base-domain %s`)", parent, parent)
		if !c.wildcardZoned(parent) {
			way = fmt.Sprintf(connect, parent) + " and " + way
		}
	}
	out := why + "A platform operator can " + way + ", and Dock gets one for every name under it"
	if upload {
		out += ". Or u" + uploads
	}
	return out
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
