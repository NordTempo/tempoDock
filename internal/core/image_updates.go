package core

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/scans"
	"github.com/NordTempo/tempoDock/internal/core/vulns"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Image updates (ADR 0074, amendment 2026-11-26). A service deployed by
// tag (postgres:17-alpine@sha256:...) follows the tag: the daily check
// (checkTags) records when it points at a newer image, and the service
// offers Update. With auto_update on, the check updates it itself: the
// service's volumes are snapshotted first, then the newer image deploys
// by digest like any image deploy, so a release that doesn't come up
// leaves the previous one serving (a stateful service's is started
// again). The tag never changes, so 17-alpine stays on Postgres 17.

const tagCheckAgain = time.Minute

const tagCheckTimeout = 30 * time.Second

const autoUpdateActor = "image updates"

// CheckImageTag asks the registry now what the tag the service's live
// image follows points at, instead of waiting for the daily check: the
// image's own tag when it was deployed by tag, else the base image a
// Dockerfile build was built on. The answer is recorded for every image
// on that tag. Scope: deploy.
func (c *Core) CheckImageTag(ctx context.Context, a Actor, ref ServiceRef) (apitypes.ImageScan, error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeDeploy, "checking for a newer image")
	if err != nil {
		return apitypes.ImageScan{}, err
	}
	r, err := c.scanRelease(ctx, ss, 0)
	if err != nil {
		return apitypes.ImageScan{}, err
	}
	if r.ImageScanID == nil {
		return apitypes.ImageScan{}, conflict("%s's live image isn't scanned yet, so Dock doesn't know which tag it follows; check again once it is (`dock vulns %s`)", ss, ss.svc.Name)
	}
	row, err := c.store.GetImageScan(ctx, *r.ImageScanID)
	if err != nil {
		return apitypes.ImageScan{}, err
	}
	use := apitypes.ImageUse{Project: ss.project.Name, Environment: ss.env.Name, Service: ss.svc.Name, Release: r.Number}
	if row.BaseImage == "" || row.BaseDigest == "" {
		return apitypes.ImageScan{}, invalid("%s's image follows no tag: it was deployed by digest, or built without a base image Dock knows; deploy it by tag (--image name:tag) to have it followed", ss)
	}
	if row.BaseCheckedAt != nil && now().Sub(time.Unix(*row.BaseCheckedAt, 0)) < tagCheckAgain {
		return vulns.ToImageScan(row, c.imageName(r.ImageRef, use)), nil
	}
	srv, err := c.store.GetServer(ctx, ss.env.ServerID)
	if err != nil {
		return apitypes.ImageScan{}, err
	}
	rt, err := c.runtimeFor(srv.ID)
	if err != nil {
		return apitypes.ImageScan{}, err
	}
	cctx, cancel := context.WithTimeout(ctx, tagCheckTimeout)
	defer cancel()
	rows, err := c.scans.CheckTag(cctx, srv, rt, ss.project.OrgID, row.BaseImage)
	if err != nil {
		if CodeOf(err) == apitypes.CodeServerOffline {
			return apitypes.ImageScan{}, err
		}
		return apitypes.ImageScan{}, invalid("Dock couldn't ask the registry about %s: %v; check the org's credentials for its registry, or wait for the daily check", row.BaseImage, c.nodeErr(srv.ID, err))
	}
	for _, s := range rows {
		if s.ID == row.ID {
			row = s
		}
	}
	return vulns.ToImageScan(row, c.imageName(r.ImageRef, use)), nil
}

// SetAutoUpdate turns a service's automatic image updates on or off.
// Only a service whose live image follows a tag can turn them on. It
// applies at once: never staged, never a release. Scope: deploy.
func (c *Core) SetAutoUpdate(ctx context.Context, a Actor, ref ServiceRef, req apitypes.AutoUpdateRequest) (apitypes.Service, error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeDeploy, "changing image updates")
	if err != nil {
		return apitypes.Service{}, err
	}
	if req.AutoUpdate {

		r, err := c.store.GetActiveRelease(ctx, ss.svc.ID)
		switch {
		case store.IsNotFound(err):
			return apitypes.Service{}, invalid("%s has no live release; deploy an image by tag first, then turn image updates on", ss)
		case err != nil:
			return apitypes.Service{}, err
		case c.images.DockNamed(r.ImageRef):
			return apitypes.Service{}, invalid("Dock builds %s's image, so there is no tag to follow; deploying it again builds on the newest base image", ss)
		case scans.ImageTag(r.ImageRef) == "":
			return apitypes.Service{}, invalid("%s's live image %s names no tag to follow; deploy it by tag (like postgres:17-alpine), then turn image updates on", ss, r.ImageRef)
		}
	}
	if err := c.store.SetServiceAutoUpdate(ctx, store.SetServiceAutoUpdateParams{AutoUpdate: boolInt(req.AutoUpdate), ID: ss.svc.ID}); err != nil {
		return apitypes.Service{}, err
	}
	summary := "image updates are manual"
	if req.AutoUpdate {
		summary = "image updates are automatic"
	}
	c.audit(ctx, a, "service.auto_update", &ss.project, &ss.env, ss.String(), summary)
	return c.GetService(ctx, a, ref)
}

func (c *Core) autoUpdateImages(ctx context.Context) {
	rows, err := c.store.ListImageAutoUpdates(ctx)
	if err != nil {
		c.log.Error("list automatic image updates", "err", err)
		return
	}
	for _, row := range rows {
		if ctx.Err() != nil {
			return
		}

		if scans.ImageTag(row.ImageRef) != row.BaseImage {
			continue
		}
		c.safely("updating a service's image", func() {
			c.autoUpdate(ctx, row.ServiceID, row.BaseImage+"@"+row.BaseLatest)
		})
	}
}

func (c *Core) autoUpdate(ctx context.Context, serviceID int64, image string) {
	ss, err := c.scopeOf(ctx, serviceID)
	if err != nil {
		c.log.Warn("load a service to update its image", "service", serviceID, "err", err)
		return
	}

	if ss.svc.AutoUpdate == 0 || ss.svc.ArchivedAt != nil || ss.svc.StoppedAt != nil {
		return
	}
	if lockHolds(ss.env, now()) && ss.env.LockPeople {
		return
	}
	if last, err := c.store.ListReleases(ctx, store.ListReleasesParams{ServiceID: ss.svc.ID, Limit: 1}); err == nil && len(last) == 1 {
		switch l := last[0]; {
		case !apitypes.ReleaseStatus(l.Status).Done():
			return
		case l.Status == string(apitypes.ReleaseFailed) && l.ImageRef == image:
			return
		}
	}

	if pc, err := c.pendingChanges(ctx, c.store.Queries, ss.envScope, false); err != nil || pc.CountFor(ss.svc.Name) > 0 {
		return
	}

	live, err := c.store.GetActiveRelease(ctx, ss.svc.ID)
	if err != nil || scans.ImageTag(live.ImageRef) != scans.ImageTag(image) || live.ImageRef == image {
		return
	}
	actor := Actor{Kind: "system", Name: autoUpdateActor, Scope: apitypes.ScopeDeploy}.InOrg(ss.project.OrgID)
	short := shortImage(image)
	if _, err := c.SnapshotBefore(ctx, actor, ss, apitypes.SnapshotBeforeDeploy, "before the automatic update to "+short); err != nil {
		c.audit(ctx, actor, "service.auto_update_skipped", &ss.project, &ss.env, ss.String(),
			fmt.Sprintf("didn't update to %s: the snapshot before it failed: %s", short, c.errorLine(err)))
		return
	}

	rel, err := c.startRelease(ctx, actor, ss, releaseSpec{source: apitypes.SourceImage, imageRef: image, autoFrom: live.ImageRef})
	if err != nil {
		c.audit(ctx, actor, "service.auto_update_skipped", &ss.project, &ss.env, ss.String(),
			fmt.Sprintf("didn't update to %s: %s", short, c.errorLine(err)))
		return
	}
	c.audit(ctx, actor, "release.deploy", &ss.project, &ss.env, ss.String(),
		fmt.Sprintf("release %d from image %s, an automatic image update", rel.Number, rel.ImageRef))
}

func shortImage(ref string) string {
	name, digest, ok := strings.Cut(ref, "@sha256:")
	if !ok {
		return ref
	}
	return name + "@" + digest[:min(7, len(digest))]
}
