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
