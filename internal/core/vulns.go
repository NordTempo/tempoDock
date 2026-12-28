package core

import (
	"cmp"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/scans"
	"github.com/NordTempo/tempoDock/internal/core/vulns"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/sbom"
	"github.com/NordTempo/tempoDock/internal/sorted"
	"github.com/NordTempo/tempoDock/internal/store"
	"github.com/NordTempo/tempoDock/internal/version"
)

// Reading image scans (ADR 0074): the org's Images page, one image's
// page, a service's live image, and what is vulnerable across the org.
// Everything takes scope read and shows only images of releases the
// actor can see; a scan shared with another org reveals nothing beyond
// what the reader's own releases run.

const maxOrgFindings = 2000

// ListImages is the org's Images page: every image its live releases
// run, one row per image, worst first. production limits it to
// production environments. Scope: read.
func (c *Core) ListImages(ctx context.Context, a Actor, production bool) (apitypes.ImageList, error) {
	if err := a.require(apitypes.ScopeRead, "reading images"); err != nil {
		return apitypes.ImageList{}, err
	}
	rows, err := c.visibleReleases(ctx, a, production)
	if err != nil {
		return apitypes.ImageList{}, err
	}
	return c.imageList(ctx, a.OrgID, rows)
}

func (c *Core) visibleReleases(ctx context.Context, a Actor, production bool) ([]store.ListOrgImagesRow, error) {
	rows, err := c.store.ListOrgImages(ctx, a.OrgID)
	return slices.DeleteFunc(rows, func(r store.ListOrgImagesRow) bool {
		return !a.canSee(a.OrgID, r.ProjectID, r.EnvironmentID) || production && r.EnvKind != string(apitypes.KindProduction)
	}), err
}

func (c *Core) imageList(ctx context.Context, org int64, rows []store.ListOrgImagesRow) (apitypes.ImageList, error) {
	var ids []int64
	for _, r := range rows {
		if r.ImageScanID != nil && !slices.Contains(ids, *r.ImageScanID) {
			ids = append(ids, *r.ImageScanID)
		}
	}
	scans := map[int64]store.ImageScan{}
	if len(ids) > 0 {
		list, err := c.store.ListImageScansByID(ctx, ids)
		if err != nil {
			return apitypes.ImageList{}, err
		}
		for _, s := range list {
			scans[s.ID] = s
		}
		if err := c.netOrgScans(ctx, org, scans, rows); err != nil {
			return apitypes.ImageList{}, err
		}
	}
	waiting := c.scanWaitReason(ctx)
	out := apitypes.ImageList{Images: []apitypes.ImageListItem{}}
	byScan := map[int64]int{}
	for _, r := range rows {
		use := apitypes.ImageUse{Project: r.Project, Environment: r.Environment, Service: r.Service, Release: r.Number,
			Production: r.EnvKind == string(apitypes.KindProduction), Live: true, AutoUpdate: r.AutoUpdate != 0,
			Follows: c.followedTag(r.ImageRef)}
		if r.ImageScanID != nil {
			if i, ok := byScan[*r.ImageScanID]; ok {
				out.Images[i].UsedBy = append(out.Images[i].UsedBy, use)
				continue
			}
		}
		name := c.imageName(r.ImageRef, use)
		item := apitypes.ImageListItem{Image: name, UsedBy: []apitypes.ImageUse{use}}
		if r.ImageScanID != nil {
			if s, ok := scans[*r.ImageScanID]; ok {
				scan := vulns.ToImageScan(s, name)
				if scan.State == apitypes.ScanQueued && scan.Error == "" {
					scan.Error = waiting(s.Production != 0)
				}
				item.Scan = &scan
				if scan.DatabaseBuilt != nil && (out.DatabaseBuilt == nil || scan.DatabaseBuilt.After(*out.DatabaseBuilt)) {
					out.DatabaseBuilt = scan.DatabaseBuilt
				}
			}
			byScan[*r.ImageScanID] = len(out.Images)
		}
		out.Images = append(out.Images, item)
	}
	sorted.StableBy(out.Images, func(x, y apitypes.ImageListItem) int {
		return cmp.Or(-cmp.Compare(vulns.ScanRank(x.Scan), vulns.ScanRank(y.Scan)), cmp.Compare(x.Image, y.Image))
	})
	return out, nil
}

func (c *Core) netOrgScans(ctx context.Context, org int64, scans map[int64]store.ImageScan, rows []store.ListOrgImagesRow) error {
	ig, err := c.vulns.Ignores(ctx, org)
	if err != nil || len(ig) == 0 {
		return err
	}
	uses := map[int64][]vulns.Use{}
	for _, r := range rows {
		if r.ImageScanID != nil {
			uses[*r.ImageScanID] = append(uses[*r.ImageScanID], vulns.Use{Project: r.ProjectID, Service: r.ServiceID})
		}
	}
	items := make([]vulns.Net, 0, len(scans))
	copies := make([]store.ImageScan, 0, len(scans))
	for _, s := range scans {
		copies = append(copies, s)
	}
	for i := range copies {
		items = append(items, vulns.Net{Scan: &copies[i], Uses: uses[copies[i].ID]})
	}
	if err := c.vulns.Net(ctx, ig, items); err != nil {
		return err
	}
	for _, s := range copies {
		scans[s.ID] = s
	}
	return nil
}

func (c *Core) netServiceScans(ctx context.Context, p store.Project, scanOf map[int64]store.ImageScan) error {
	if len(scanOf) == 0 {
		return nil
	}
	ig, err := c.vulns.Ignores(ctx, p.OrgID)
	if err != nil || len(ig) == 0 {
		return err
	}
	items := make([]vulns.Net, 0, len(scanOf))
	copies := make([]store.ImageScan, 0, len(scanOf))
	services := make([]int64, 0, len(scanOf))
	for id, s := range scanOf {
		copies, services = append(copies, s), append(services, id)
	}
	for i := range copies {
		items = append(items, vulns.Net{Scan: &copies[i], Uses: []vulns.Use{{Project: p.ID, Service: services[i]}}})
	}
	if err := c.vulns.Net(ctx, ig, items); err != nil {
		return err
	}
	for i, id := range services {
		scanOf[id] = copies[i]
	}
	return nil
}

func (c *Core) scanWaitReason(ctx context.Context) func(production bool) string {
	if !c.scans.Enabled() {
		return func(bool) string { return "Scanning is off: an operator turns it on with `dock scanning on`" }
	}
	servers, err := c.store.ListServers(ctx)
	if err != nil {
		return func(bool) string { return "" }
	}
	return c.scanWaitFor(servers)
}

func (c *Core) scanWaitFor(servers []store.Server) func(production bool) string {
	anyBuilder := slices.ContainsFunc(servers, c.builders.CanBuild)
	prod, nonProd := false, false
	for s := range c.scans.Roles(servers) {
		prod, nonProd = prod || s.ScansProduction, nonProd || s.ScansNonProduction
	}
	onlineProd, onlineNonProd := c.scans.Kinds(servers)
	return func(production bool) string {
		switch {
		case !anyBuilder:
			return "No server builds images, and only builders scan; make one a builder with `dock server update NAME --builder`"
		case production && !prod:
			return "No builder scans production images; let one with `dock server update NAME --scans all`"
		case !production && !nonProd:
			return "No builder scans non-production images; let one with `dock server update NAME --scans all`"
		case production && !onlineProd, !production && !onlineNonProd:
			return "Waiting for a builder that scans these images to come back online, or for its disk to have room"
		}
		return "Waiting for a quiet minute: builds and deploys come first"
	}
}

func (c *Core) followedTag(ref string) string {
	if c.images.DockNamed(ref) {
		return ""
	}
	return scans.ImageTag(ref)
}

func (c *Core) imageName(ref string, use apitypes.ImageUse) string {
	if c.images.DockNamed(ref) {
		return fmt.Sprintf("%s/%s r%d", use.Project, use.Service, use.Release)
	}
	return ref
}

// GetImage is one image's page: its scan, the org's releases that run
// it, its findings grouped by fix and all of them. An image none of the
// actor's releases runs is not found. Scope: read.
func (c *Core) GetImage(ctx context.Context, a Actor, scanID int64) (apitypes.ImageDetail, error) {
	if err := a.require(apitypes.ScopeRead, "reading images"); err != nil {
		return apitypes.ImageDetail{}, err
	}
	return c.imageDetail(ctx, a, scanID, "", nil)
}

const maxImageUses = 200

func (c *Core) imageDetail(ctx context.Context, a Actor, scanID int64, name string, at []vulns.Use) (apitypes.ImageDetail, error) {
	rels, err := c.store.ListImageScanReleases(ctx, store.ListImageScanReleasesParams{ScanID: &scanID, OrgID: a.OrgID})
	if err != nil {
		return apitypes.ImageDetail{}, err
	}
	rels = slices.DeleteFunc(rels, func(r store.ListImageScanReleasesRow) bool { return !a.canSee(a.OrgID, r.ProjectID, r.EnvironmentID) })
	if len(rels) == 0 {
		return apitypes.ImageDetail{}, notFound("image %d not found; `dock images` lists the images your releases run", scanID)
	}
	rels = rels[:min(len(rels), maxImageUses)]
	row, err := c.store.GetImageScan(ctx, scanID)
	if err != nil {
		return apitypes.ImageDetail{}, err
	}
	findings, err := c.store.ListImageFindings(ctx, store.ListImageFindingsParams{ScanID: scanID, MaxRows: node.MaxFindings})
	if err != nil {
		return apitypes.ImageDetail{}, err
	}
	ignores, err := c.store.ListVulnIgnores(ctx, store.ListVulnIgnoresParams{OrgID: a.OrgID, Cutoff: new(now().Unix())})
	if err != nil {
		return apitypes.ImageDetail{}, err
	}
	out := apitypes.ImageDetail{UsedBy: make([]apitypes.ImageUse, 0, len(rels)), Findings: make([]apitypes.Finding, 0, len(findings)), Ignores: []apitypes.VulnIgnore{}}
	var live, ran []vulns.Use
	for _, r := range rels {
		u := apitypes.ImageUse{Project: r.Project, Environment: r.Environment, Service: r.Service, Release: r.Number,
			Production: r.EnvKind == string(apitypes.KindProduction), Live: r.Status == string(apitypes.ReleaseActive)}
		u.AutoUpdate = u.Live && r.AutoUpdate != 0
		u.Follows = c.followedTag(r.ImageRef)
		out.UsedBy = append(out.UsedBy, u)
		vu := vulns.Use{Project: r.ProjectID, Service: r.ServiceID}
		if u.Live && !slices.Contains(live, vu) {
			live = append(live, vu)
		}
		if !slices.Contains(ran, vu) {
			ran = append(ran, vu)
		}
	}
	if at == nil {
		at = live
		if len(at) == 0 {
			at = ran
		}
	}
	if name == "" {
		name = c.imageName(rels[0].ImageRef, out.UsedBy[0])
	}
	var ig vulns.Ignores
	for _, g := range ignores {
		if g.ExpiresAt == nil || *g.ExpiresAt > now().Unix() {
			ig = append(ig, store.VulnIgnore{ID: g.ID, ProjectID: g.ProjectID, ServiceID: g.ServiceID, VulnID: g.VulnID, Package: g.Package})
		}
	}
	shows := map[int64]bool{}
	var counted []apitypes.Finding
	var worst []node.Finding
	for _, f := range findings {
		fd := vulns.ToFinding(f.Severity, f.VulnID, f.Package, f.Version, f.PkgType, f.FixedIn, f.Kev, f.Epss, f.FirstSeenAt)
		for _, g := range ig {
			if !shows[g.ID] && slices.ContainsFunc(ran, func(u vulns.Use) bool { return vulns.Covers(g, f.VulnID, f.Package, u) }) {
				shows[g.ID] = true
			}
		}
		if ig.Hidden(f.VulnID, f.Package, at) {
			fd.Ignored = true
			vulns.Uncount(&row, f.Severity, f.FixedIn != "", f.Kev != 0)
		} else {
			counted = append(counted, fd)
			if f.Severity >= int64(node.SeverityHigh) {
				worst = append(worst, node.Finding{Severity: node.Severity(f.Severity), Type: f.PkgType, FixedIn: f.FixedIn})
			}
		}
		out.Findings = append(out.Findings, fd)
	}
	if len(counted) < len(out.Findings) {
		row.WorstFix = string(scans.WorstFix(worst))
	}
	for _, g := range ignores {
		if shows[g.ID] {
			out.Ignores = append(out.Ignores, vulns.RowToAPI(g))
		}
	}
	out.Scan = vulns.ToImageScan(row, name)
	if out.Scan.State == apitypes.ScanQueued && out.Scan.Error == "" {
		out.Scan.Error = c.scanWaitReason(ctx)(row.Production != 0)
	}
	out.Fixes = vulns.FixGroups(counted)
	return out, nil
}

// ServiceVulnerabilities is the image of a service's live release (or of
// release N), as its page shows it. Scope: read.
func (c *Core) ServiceVulnerabilities(ctx context.Context, a Actor, ref ServiceRef, release int64) (apitypes.ImageDetail, error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeRead, "reading vulnerabilities")
	if err != nil {
		return apitypes.ImageDetail{}, err
	}
	r, err := c.scanRelease(ctx, ss, release)
	if err != nil {
		return apitypes.ImageDetail{}, err
	}
	if r.ImageScanID == nil {
		if r.Status == string(apitypes.ReleaseActive) {
			return apitypes.ImageDetail{}, notFound("release %d of %s isn't scanned yet: scans start once no build or deploy has run for a minute", r.Number, ss)
		}
		return apitypes.ImageDetail{}, notFound("release %d of %s has no scan; scan it with `dock scan %s -r %d`", r.Number, ss, ss.svc.Name, r.Number)
	}
	use := apitypes.ImageUse{Project: ss.project.Name, Environment: ss.env.Name, Service: ss.svc.Name, Release: r.Number}
	return c.imageDetail(ctx, a, *r.ImageScanID, c.imageName(r.ImageRef, use), []vulns.Use{{Project: ss.project.ID, Service: ss.svc.ID}})
}

func (c *Core) scanRelease(ctx context.Context, ss svcScope, number int64) (store.Release, error) {
	if number > 0 {
		return c.releaseByNumber(ctx, ss, number)
	}
	r, err := c.store.GetActiveRelease(ctx, ss.svc.ID)
	if store.IsNotFound(err) {
		return r, notFound("%s has no live release; name one with -r N", ss)
	}
	return r, err
}

// FindingsFilter narrows OrgFindings to a project, one of its environments
// or production, and to findings at least MinSeverity.
type FindingsFilter struct {
	Project, Environment string
	Production           bool
	MinSeverity          apitypes.VulnSeverity
}

// OrgFindings is what is vulnerable in the org's live releases, worst
// first: `dock vulns --all` and agents' "what is vulnerable in
// production". It reads the 2,000 worst of the releases the actor can see,
// and sets Truncated when those have more. Scope: read.
func (c *Core) OrgFindings(ctx context.Context, a Actor, f FindingsFilter) (apitypes.OrgFindings, error) {
	const action = "reading vulnerabilities"
	if err := a.require(apitypes.ScopeRead, action); err != nil {
		return apitypes.OrgFindings{}, err
	}
	var project, env int64
	switch {
	case f.Environment != "":
		es, err := c.envFor(ctx, a, EnvRef{f.Project, f.Environment}, apitypes.ScopeRead, action)
		if err != nil {
			return apitypes.OrgFindings{}, err
		}
		project, env = es.project.ID, es.env.ID
	case f.Project != "":
		p, err := c.projectFor(ctx, a, f.Project, apitypes.ScopeRead, action)
		if err != nil {
			return apitypes.OrgFindings{}, err
		}
		project = p.ID
	}
	live, err := c.visibleReleases(ctx, a, f.Production)
	if err != nil {
		return apitypes.OrgFindings{}, err
	}
	live = slices.DeleteFunc(live, func(r store.ListOrgImagesRow) bool {
		return project != 0 && r.ProjectID != project || env != 0 && r.EnvironmentID != env
	})
	ids := make([]int64, 0, len(live))
	byRelease := make(map[int64]store.ListOrgImagesRow, len(live))
	for _, r := range live {
		ids = append(ids, r.ReleaseID)
		byRelease[r.ReleaseID] = r
	}
	idsJSON, err := json.Marshal(ids)
	if err != nil {
		return apitypes.OrgFindings{}, err
	}
	rows, err := c.store.ListReleaseFindings(ctx, store.ListReleaseFindingsParams{ReleaseIds: string(idsJSON), MinSeverity: int64(vulns.SeverityLevel(f.MinSeverity)), MaxRows: maxOrgFindings + 1})
	if err != nil {
		return apitypes.OrgFindings{}, err
	}
	ig, err := c.vulns.Ignores(ctx, a.OrgID)
	if err != nil {
		return apitypes.OrgFindings{}, err
	}
	out := apitypes.OrgFindings{Findings: []apitypes.OrgFinding{}, Truncated: len(rows) > maxOrgFindings}
	for _, f := range rows[:min(len(rows), maxOrgFindings)] {
		r := byRelease[f.ReleaseID]
		if ig.Hides(f.VulnID, f.Package, vulns.Use{Project: r.ProjectID, Service: r.ServiceID}) {
			continue
		}
		out.Findings = append(out.Findings, apitypes.OrgFinding{
			Finding: vulns.ToFinding(f.Severity, f.VulnID, f.Package, f.Version, f.PkgType, f.FixedIn, f.Kev, f.Epss, 0),
			Project: r.Project, Environment: r.Environment, Service: r.Service, Release: r.Number, Production: r.EnvKind == string(apitypes.KindProduction),
		})
	}
	images, err := c.imageList(ctx, a.OrgID, live)
	if err != nil {
		return out, err
	}
	for _, img := range images.Images {
		if img.Scan != nil && img.Scan.State == apitypes.ScanScanned {
			continue
		}
		why := "not scanned yet"
		if img.Scan != nil && img.Scan.Error != "" {
			why = img.Scan.Error
		}
		for _, u := range img.UsedBy {
			out.Unscanned = append(out.Unscanned, fmt.Sprintf("%s/%s/%s: %s", u.Project, u.Environment, u.Service, why))
		}
	}
	return out, nil
}

// ScanService queues the image of a service's live release (or release
// N) for a scan: again from its stored SBOM when it has one, which only
// matches it against the current database. It still waits for a quiet
// minute. Scope: deploy on the environment.
func (c *Core) ScanService(ctx context.Context, a Actor, ref ServiceRef, release int64) (apitypes.ImageScan, error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeDeploy, "scanning images")
	if err != nil {
		return apitypes.ImageScan{}, err
	}
	r, err := c.scanRelease(ctx, ss, release)
	if err != nil {
		return apitypes.ImageScan{}, err
	}
	use := apitypes.ImageUse{Project: ss.project.Name, Environment: ss.env.Name, Service: ss.svc.Name, Release: r.Number}
	if r.ImageScanID == nil {
		if err := c.addReleaseScan(ctx, ss, r); err != nil {
			return apitypes.ImageScan{}, err
		}
		if r, err = c.store.GetRelease(ctx, r.ID); err != nil {
			return apitypes.ImageScan{}, err
		}
	}
	if r.ImageScanID == nil {

		c.scans.Kick()
		return apitypes.ImageScan{State: apitypes.ScanQueued, Image: c.imageName(r.ImageRef, use)}, nil
	}
	if err := c.store.RequeueImageScan(ctx, store.RequeueImageScanParams{Priority: 2, ID: *r.ImageScanID}); err != nil {
		return apitypes.ImageScan{}, err
	}
	c.audit(ctx, a, "service.scan", &ss.project, &ss.env, ss.String(), fmt.Sprintf("queued a scan of release %d's image", r.Number))
	c.scans.Kick()
	row, err := c.store.GetImageScan(ctx, *r.ImageScanID)
	if err != nil {
		return apitypes.ImageScan{}, err
	}
	c.publishScan(ctx, row)
	return vulns.ToImageScan(row, c.imageName(r.ImageRef, use)), nil
}

func (c *Core) addReleaseScan(ctx context.Context, ss svcScope, r store.Release) error {
	if r.Status == string(apitypes.ReleaseActive) {
		return nil
	}

	if r.ImageDigest == "" && r.PinnedRef == "" && (!c.images.Own(ctx, ss.project.ID, r.ImageRef) || r.ImageID == "") {
		return invalid("release %d's image can only be scanned while it is live, since Dock didn't record its digest; roll back to it, or scan the live release", r.Number)
	}
	img, _ := c.scans.ImageOf(ctx, store.ListUnscannedReleasesRow{
		ID: r.ID, ServiceID: r.ServiceID, ImageRef: r.ImageRef, ImageID: r.ImageID, ImageDigest: r.ImageDigest,
		PinnedRef: r.PinnedRef, BuiltOnServerID: r.BuiltOnServerID, EnvKind: ss.env.Kind, ServerID: ss.env.ServerID, OrgID: ss.project.OrgID,
	})
	return c.store.Tx(ctx, func(q *store.Queries) error {
		scan, err := q.GetImageScanByKey(ctx, img.Key)
		if store.IsNotFound(err) {
			scan, err = q.AddImageScan(ctx, store.AddImageScanParams{
				ImageKey: img.Key, PullRef: img.Pull, LocalRef: img.Local, BuiltOnServerID: img.BuiltOn, OrgID: ss.project.OrgID,
				Production: boolInt(ss.env.Kind == string(apitypes.KindProduction)), Priority: 2,
				BaseImage: r.BaseImage, BaseDigest: r.BaseDigest, CreatedAt: now().Unix(),
			})
		}
		if err != nil {
			return err
		}
		return q.SetReleaseImageScan(ctx, store.SetReleaseImageScanParams{ImageScanID: &scan.ID, ID: r.ID})
	})
}

// ScanningStatus is scanning on the platform, for operators.
func (c *Core) ScanningStatus(ctx context.Context, a Actor) (apitypes.ScanningStatus, error) {
	if err := a.requirePlatform(PlatformView, "reading the scanning status"); err != nil {
		return apitypes.ScanningStatus{}, err
	}
	counts, err := c.store.CountImageScans(ctx)
	if err != nil {
		return apitypes.ScanningStatus{}, err
	}
	servers, err := c.store.ListServers(ctx)
	if err != nil {
		return apitypes.ScanningStatus{}, err
	}
	out := apitypes.ScanningStatus{Enabled: c.scans.Enabled(), Offline: c.cfg.Scan.Offline, Imported: c.scans.Imported(),
		Images: map[apitypes.ScanState]int{}, Builders: []apitypes.ScanningServer{}}
	busy := c.scans.Waiting()
	queuedProd, queuedNonProd := false, false
	for _, n := range counts {
		out.Images[apitypes.ScanState(n.State)] += int(n.N)
		if n.State == string(apitypes.ScanQueued) && n.N > 0 {
			queuedProd, queuedNonProd = queuedProd || n.Production != 0, queuedNonProd || n.Production == 0
		}
	}
	for s := range c.scans.Roles(servers) {
		b := apitypes.ScanningServer{Server: s.Name, Production: s.ScansProduction, NonProduction: s.ScansNonProduction, Error: s.ScanError,
			Imported: out.Imported != "" && s.ScanDbImport == out.Imported}
		if s.ScanDbBuiltAt != nil {
			b.DatabaseBuilt = new(time.Unix(*s.ScanDbBuiltAt, 0).UTC())
		}
		out.Builders = append(out.Builders, b)
	}
	prod, nonProd := c.scans.Kinds(servers)
	switch {
	case !out.Enabled:
	case len(out.Builders) == 0 && !slices.ContainsFunc(servers, c.builders.CanBuild):
		out.Waiting = "No server builds images, and only builders scan"
	case len(out.Builders) == 0:
		out.Waiting = "No builder scans images; let one with `dock server update NAME --scans all`"
	case queuedProd && !prod:
		out.Waiting = c.scanWaitFor(servers)(true)
	case queuedNonProd && !nonProd:
		out.Waiting = c.scanWaitFor(servers)(false)
	case out.Images[apitypes.ScanQueued] > 0 && busy:
		out.Waiting = "Waiting for a quiet minute: builds and deploys come first"
	}
	return out, nil
}

// SetScanning turns scanning on or off for the platform. Off stops a
// running scan at once; findings already made stay, and with
// RemoveDatabase every builder's vulnerability database goes too (ADR
// 0101); on downloads it again. Operators only.
func (c *Core) SetScanning(ctx context.Context, a Actor, req apitypes.ScanningSettings) (apitypes.ScanningStatus, error) {
	on := req.Enabled
	if err := a.requirePlatform(PlatformSettings, "turning scanning on or off"); err != nil {
		return apitypes.ScanningStatus{}, err
	}
	if err := c.store.SetScanning(ctx, store.SetScanningParams{Scanning: boolInt(on), UpdatedBy: a.String(), UpdatedAt: now()}); err != nil {
		return apitypes.ScanningStatus{}, err
	}
	c.scans.SetEnabled(on)
	word, summary := "off", "turned image scanning off"
	var removeErr error
	switch {
	case on:
		word, summary = "on", "turned image scanning on"
	case req.RemoveDatabase:
		removeErr = c.removeScanDatabases(ctx)
		summary += " and removed the builders' vulnerability databases"
		if removeErr != nil {
			summary += "; some stayed: " + removeErr.Error()
		}
	}
	c.audit(ctx, a.platform(), "scanning."+word, nil, nil, "scanning", summary)
	if removeErr != nil {
		return apitypes.ScanningStatus{}, fmt.Errorf("scanning is off, but %w", removeErr)
	}
	return c.ScanningStatus(ctx, a)
}

// SBOMExport is a service's SBOM ready to send: its file name, and
// Write, which streams it gzipped in the format asked for.
type SBOMExport struct {
	Name  string
	Write func(w io.Writer) error
}

var sbomNames = map[sbom.Format]string{sbom.SyftJSON: "sbom.json.gz", sbom.CycloneDXJSON: "cdx.json.gz", sbom.SPDXJSON: "spdx.json.gz"}

// ExportSBOM opens the stored SBOM of a service's live image (or release
// N's) in format: Syft's JSON as stored, or converted as it streams to
// CycloneDX 1.6 or SPDX 2.3 JSON (one package in memory at a time, on the
// control plane: no job, so nothing runs beside a deploy). Always
// gzipped. Scope: read.
func (c *Core) ExportSBOM(ctx context.Context, a Actor, ref ServiceRef, release int64, format sbom.Format) (SBOMExport, error) {
	if format == "" {
		format = sbom.SyftJSON
	}
	if !sbom.Valid(format) {
		return SBOMExport{}, invalid("format %q isn't one of syft-json, cyclonedx-json, spdx-json", format)
	}
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeRead, "reading SBOMs")
	if err != nil {
		return SBOMExport{}, err
	}
	r, err := c.scanRelease(ctx, ss, release)
	if err != nil {
		return SBOMExport{}, err
	}
	missing := notFound("release %d of %s has no SBOM yet: it is made when its image is scanned", r.Number, ss)
	if r.ImageScanID == nil {
		return SBOMExport{}, missing
	}
	f, err := os.Open(c.scans.SBOMPath(*r.ImageScanID))
	if err != nil {
		return SBOMExport{}, missing
	}
	name := fmt.Sprintf("%s-r%d.%s", ss.svc.Name, r.Number, sbomNames[format])
	if format == sbom.SyftJSON {
		return SBOMExport{Name: name, Write: func(w io.Writer) error {
			defer func() { _ = f.Close() }()
			_, err := io.Copy(w, f)
			return err
		}}, nil
	}
	scan, err := c.store.GetImageScan(ctx, *r.ImageScanID)
	if err != nil {
		_ = f.Close()
		return SBOMExport{}, err
	}
	use := apitypes.ImageUse{Project: ss.project.Name, Environment: ss.env.Name, Service: ss.svc.Name, Release: r.Number}
	img := sbom.Image{Name: c.imageName(r.ImageRef, use), Distro: scan.Distro, Tool: "dock " + version.Version, Created: now()}
	if digest := vulns.ToImageScan(scan, "").Digest; strings.HasPrefix(digest, "sha256:") {
		img.Digest = digest
	}
	return SBOMExport{Name: name, Write: func(w io.Writer) error {
		defer func() { _ = f.Close() }()
		zr, err := gzip.NewReader(f)
		if err != nil {
			return fmt.Errorf("read the stored SBOM: %w", err)
		}
		zw := gzip.NewWriter(w)
		return errors.Join(sbom.Convert(zw, io.LimitReader(zr, node.MaxSBOMBytes), format, img), zw.Close())
	}}, nil
}

// VulnAlertSetting is the org's vulnerability alert setting, and whether
// it has an alert channel to send alerts to. Scope: read.
func (c *Core) VulnAlertSetting(ctx context.Context, a Actor) (apitypes.VulnAlertStatus, error) {
	if err := a.require(apitypes.ScopeRead, "reading alert settings"); err != nil {
		return apitypes.VulnAlertStatus{}, err
	}
	s, err := c.store.GetOrgVulnAlertStatus(ctx, a.OrgID)
	return apitypes.VulnAlertStatus{
		Alert:       apitypes.VulnAlerts(s.VulnAlerts),
		HasChannels: s.HasChannels,
	}, err
}

// SetVulnAlerts sets which new vulnerabilities in live images alert:
// critical, high (and critical) or off. Open alerts follow at once.
// Admins, like the channels.
func (c *Core) SetVulnAlerts(ctx context.Context, a Actor, req apitypes.VulnAlertSettings) (apitypes.VulnAlertSettings, error) {
	if err := a.requireUnlimited(apitypes.ScopeAdmin, "changing alert settings"); err != nil {
		return apitypes.VulnAlertSettings{}, err
	}
	switch req.Alert {
	case apitypes.VulnAlertsCritical, apitypes.VulnAlertsHigh, apitypes.VulnAlertsOff:
	default:
		return apitypes.VulnAlertSettings{}, invalid("alert on critical, high or off, not %q", req.Alert)
	}
	if err := c.store.SetOrgVulnAlerts(ctx, store.SetOrgVulnAlertsParams{VulnAlerts: string(req.Alert), ID: a.OrgID}); err != nil {
		return apitypes.VulnAlertSettings{}, err
	}
	c.audit(ctx, a, "alerts.vulns", nil, nil, "vulnerabilities", "vulnerability alerts: "+string(req.Alert))
	c.vulns.Recheck(ctx, a.OrgID)
	return req, nil
}
