package core

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/dbtemplates"
	"github.com/NordTempo/tempoDock/internal/core/scans"
	"github.com/NordTempo/tempoDock/internal/core/vulns"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

type scansHost struct{ c *Core }

var _ scans.Host = scansHost{}

func (h scansHost) Runtime(serverID int64) node.Runtime   { return h.c.connected(serverID) }
func (h scansHost) DiskFull(serverID int64) bool          { return h.c.diskFull(serverID) }
func (h scansHost) CanBuild(s store.Server) bool          { return h.c.builders.CanBuild(s) }
func (h scansHost) Registry() bool                        { return h.c.reg != nil }
func (h scansHost) RegistryRef(ref, digest string) string { return h.c.images.RegistryRef(ref, digest) }
func (h scansHost) DockNamed(ref string) bool             { return h.c.images.DockNamed(ref) }
func (h scansHost) NodeErr(serverID int64, err error) error {
	return h.c.nodeErr(serverID, err)
}
func (h scansHost) AutoUpdate(ctx context.Context) { h.c.autoUpdateImages(ctx) }

func (h scansHost) PullOptions(ctx context.Context, orgID int64, ref string, srv store.Server) (node.PullOptions, error) {
	return h.c.pullOptionsFor(ctx, orgID, ref, srv)
}

func (h scansHost) HoldRegistry(ctx context.Context, ref string) (release func(), err error) {
	if _, ok := h.c.images.InRegistry(ref); !ok {
		return func() {}, nil
	}
	return h.c.regUpkeep.Use(ctx)
}

func (h scansHost) VulnAlerts(ctx context.Context, scan store.ImageScan, rematched bool, fresh map[scans.FindingKey]bool, serviceID int64) {
	check := vulns.NewImage
	if rematched {
		check = vulns.Rematched
	}
	h.c.vulns.Alert(ctx, scan, check, fresh, serviceID)
}

func (h scansHost) PublishScan(ctx context.Context, row store.ImageScan) { h.c.publishScan(ctx, row) }
func (h scansHost) PublishScans(ctx context.Context, rows []store.ImageScan) {
	h.c.publishScans(ctx, rows)
}

// ImportScanDatabase keeps archive (a Grype database archive) for every
// builder to import at the next quiet minute, replacing one imported
// before. Operators only.
func (c *Core) ImportScanDatabase(ctx context.Context, a Actor, archive io.Reader) (apitypes.ScanningStatus, error) {
	if err := a.requirePlatform(PlatformSettings, "importing a vulnerability database"); err != nil {
		return apitypes.ScanningStatus{}, err
	}
	n, digest, err := c.scans.Import(ctx, archive, a.String())
	if err != nil {
		return apitypes.ScanningStatus{}, err
	}
	c.audit(ctx, a.platform(), "scanning.import", nil, nil, "scanning", fmt.Sprintf("imported a vulnerability database archive (%d MB, %s)", n>>20, digest[:19]))
	return c.ScanningStatus(ctx, a)
}

func (c *Core) publishScan(ctx context.Context, row store.ImageScan) {
	uses, err := c.store.ListImageScanLiveUses(context.WithoutCancel(ctx), &row.ID)
	if err != nil {
		return
	}
	for _, u := range uses {
		scan := vulns.ToImageScan(row, c.imageName(u.ImageRef, apitypes.ImageUse{Project: u.Project, Service: u.Service, Release: u.Number}))
		c.bus.publish(busEvent{orgID: u.OrgID, projectID: u.ProjectID, envID: u.EnvironmentID, serviceID: u.ServiceID, ev: apitypes.Event{
			Type: apitypes.EventScan, Time: now(), Project: u.Project, Environment: u.Environment, Service: u.Service, Scan: &scan,
		}})
	}
}

func (c *Core) publishScans(ctx context.Context, rows []store.ImageScan) {
	if len(rows) == 0 {
		return
	}
	ids := make([]*int64, len(rows))
	byID := make(map[int64]store.ImageScan, len(rows))
	for i, row := range rows {
		ids[i] = &row.ID
		byID[row.ID] = row
	}
	uses, err := c.store.ListImageScansLiveUses(context.WithoutCancel(ctx), ids)
	if err != nil {
		return
	}
	for _, u := range uses {
		row, ok := byID[*u.ImageScanID]
		if !ok {
			continue
		}
		scan := vulns.ToImageScan(row, c.imageName(u.ImageRef, apitypes.ImageUse{Project: u.Project, Service: u.Service, Release: u.Number}))
		c.bus.publish(busEvent{orgID: u.OrgID, projectID: u.ProjectID, envID: u.EnvironmentID, serviceID: u.ServiceID, ev: apitypes.Event{
			Type: apitypes.EventScan, Time: now(), Project: u.Project, Environment: u.Environment, Service: u.Service, Scan: &scan,
		}})
	}
}

const tagCheckFresh = 48 * time.Hour

func (c *Core) templateImage(ctx context.Context, q *store.Queries, t dbtemplates.Template) string {
	tag := scans.ImageTag(t.Image)
	if tag == "" {
		return t.Image
	}
	d, err := q.GetTagDigest(ctx, store.GetTagDigestParams{BaseImage: tag, CheckedAfter: new(now().Add(-tagCheckFresh).Unix())})
	if err != nil {
		if !store.IsNotFound(err) {
			c.log.Warn("read a template tag's digest", "image", tag, "err", err)
		}
		return t.Image
	}
	return tag + "@" + d
}

// pullOptionsFor are the credentials a server uses for ref on behalf of
// an org: a token for the platform registry, else the org's credential
// for ref's registry (ADR 0051), else none.
func (c *Core) pullOptionsFor(ctx context.Context, orgID int64, ref string, srv store.Server) (node.PullOptions, error) {
	if repo, ok := c.images.InRegistry(ref); ok {
		return node.PullOptions{Token: c.reg.Token("server "+srv.Name, repo, false)}, nil
	}
	login, _, err := c.registryLogin(ctx, orgID, ref)
	return login, err
}

func boolInt(b bool) int64 {
	if b {
		return 1
	}
	return 0
}
