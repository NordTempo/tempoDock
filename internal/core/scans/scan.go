package scans

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

const maxStoredSBOM = 8 << 20

// Sync attaches live releases to scans, one scan per image, a batch at a
// time, and alerts on the findings an image already scanned brings to
// its new service.
func (s *Service) Sync(ctx context.Context) error {
	rows, err := s.d.Store.ListUnscannedReleases(ctx, syncBatch)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if err := ctx.Err(); err != nil {
			return err
		}
		img, ok := s.ImageOf(ctx, r)
		if !ok {
			continue
		}
		prod := apitypes.EnvironmentKind(r.EnvKind) == apitypes.KindProduction
		base, baseDigest := r.BaseImage, r.BaseDigest
		if base == "" {
			base, baseDigest = img.base, img.baseDigest
		}
		prio := int64(1)
		if prod {
			prio = 0
		}
		var attached store.ImageScan
		err := s.d.Store.Tx(ctx, func(q *store.Queries) error {
			scan, err := q.GetImageScanByKey(ctx, img.Key)
			switch {
			case store.IsNotFound(err):
				scan, err = q.AddImageScan(ctx, store.AddImageScanParams{
					ImageKey: img.Key, PullRef: img.Pull, LocalRef: img.Local, BuiltOnServerID: img.BuiltOn,
					OrgID: r.OrgID, Production: boolInt(prod), Priority: prio, BaseImage: base, BaseDigest: baseDigest,
					CreatedAt: now().Unix(),
				})
				if err == nil && img.unsupported != "" {
					err = q.SetImageScanState(ctx, store.SetImageScanStateParams{State: string(apitypes.ScanUnsupported), Error: img.unsupported, ID: scan.ID})
				}
			case err == nil:
				err = q.RaiseImageScanPriority(ctx, store.RaiseImageScanPriorityParams{Production: boolInt(prod), Priority: prio, ID: scan.ID})
			}
			if err != nil {
				return err
			}
			attached = scan
			return q.SetReleaseImageScan(ctx, store.SetReleaseImageScanParams{ImageScanID: &scan.ID, ID: r.ID})
		})
		if err != nil {
			return err
		}

		if attached.MatchedAt != nil {
			s.d.Host.VulnAlerts(ctx, attached, false, nil, r.ServiceID)
		}
		s.d.Host.PublishScan(ctx, attached)
	}
	return nil
}

// Image is the image a release runs, as a scan knows it: Key is the
// scan's, Pull what a builder pulls (none for an image only its builder
// has), Local its name where it was built and BuiltOn that builder.
type Image struct {
	Key, Pull, Local string
	BuiltOn          *int64

	unsupported      string
	base, baseDigest string
}

// ImageOf is r's image. A live image deployed by tag is pinned to the
// digest its server runs, which it records on r; false when that server
// is offline or can't tell.
func (s *Service) ImageOf(ctx context.Context, r store.ListUnscannedReleasesRow) (Image, bool) {
	switch {
	case r.ImageDigest != "" && s.d.Host.Registry():
		return Image{Key: r.ImageDigest, Pull: s.d.Host.RegistryRef(r.ImageRef, r.ImageDigest), Local: r.ImageRef, BuiltOn: r.BuiltOnServerID}, true
	case s.d.Host.DockNamed(r.ImageRef) && r.ImageID != "":
		on := r.BuiltOnServerID
		if on == nil {
			on = &r.ServerID
		}
		return Image{Key: "local:" + r.ImageID, Local: r.ImageRef, BuiltOn: on}, true
	}
	pinned := r.PinnedRef
	if pinned == "" {
		if strings.Contains(r.ImageRef, "@sha256:") {
			pinned = r.ImageRef
		} else {
			rt := s.d.Host.Runtime(r.ServerID)
			if rt == nil {
				return Image{}, false
			}
			d, err := rt.ImageDigest(ctx, r.ImageRef)
			if err != nil {
				if ctx.Err() == nil {
					s.d.Log.Warn("read a live image's digest", "release", r.ID, "err", err)
				}
				return Image{}, false
			}
			pinned = d
		}
		if pinned != "" {
			if err := s.d.Store.SetReleasePinnedRef(ctx, store.SetReleasePinnedRefParams{PinnedRef: pinned, ID: r.ID}); err != nil {
				return Image{}, false
			}
		}
	}
	if pinned == "" {
		return Image{Key: "release:" + strconv.FormatInt(r.ID, 10),
			unsupported: "Dock can't tell which image this is: it has no registry digest. Deploy it by digest (--image name@sha256:...) to get it scanned"}, true
	}
	_, digest, _ := strings.Cut(pinned, "@")
	img := Image{Key: digest, Pull: pinned}
	if tag := ImageTag(r.ImageRef); tag != "" {
		img.base, img.baseDigest = tag, digest
	}
	return img, true
}

// Scan scans a queued image on one of builders: its SBOM, made once and
// kept, matched against the builder's vulnerability database. An image
// none of them may scan waits, parked a day when only a server that
// doesn't scan its kind has it, else as a failed attempt.
func (s *Service) Scan(ctx context.Context, row store.ImageScan, builders []store.Server) {
	srv, ok := Where(row, builders)
	if !ok {
		if why := s.parked(ctx, row); why != "" {
			parked := row
			parked.NextAttemptAt = new(now().Add(retryMax).Unix())
			s.setState(ctx, parked, apitypes.ScanQueued, why)
			return
		}
		s.failed(ctx, row, errors.New("the server with this image can't scan it now"))
		return
	}
	rt := s.d.Host.Runtime(srv.ID)
	if rt == nil {
		return
	}
	s.setState(ctx, row, apitypes.ScanScanning, "")
	err := s.scanOn(ctx, row, srv, rt)
	switch {
	case err == nil:
		return
	case s.preempted(ctx):
		s.setState(context.WithoutCancel(ctx), row, apitypes.ScanQueued, row.Error)
	case s.d.Ctx.Err() != nil:
	default:
		s.failed(ctx, row, s.d.Host.NodeErr(srv.ID, err))
	}
}

func (s *Service) parked(ctx context.Context, row store.ImageScan) string {
	if row.PullRef != "" || row.BuiltOnServerID == nil {
		return ""
	}
	srv, err := s.d.Store.GetServer(ctx, *row.BuiltOnServerID)
	if err != nil {
		return ""
	}
	kind := kindOf(row)
	if srv.Builder && scansKind(srv, kind) {
		return ""
	}
	words := strings.ReplaceAll(string(kind), "_", "-")
	return fmt.Sprintf("Only %s has this image, and it doesn't scan %s images; let it with `dock server update %s --scans all`", srv.Name, words, srv.Name)
}

func (s *Service) scanOn(ctx context.Context, row store.ImageScan, srv store.Server, rt node.Runtime) error {
	if err := s.ensureDatabase(ctx, srv, rt); err != nil {
		return err
	}
	path := s.SBOMPath(row.ID)
	if _, err := os.Stat(path); err != nil {
		if err := s.makeSBOM(ctx, row, srv, rt, path); err != nil {
			return err
		}
	}
	return s.matchSBOM(ctx, row, rt, path)
}

func (s *Service) makeSBOM(ctx context.Context, row store.ImageScan, srv store.Server, rt node.Runtime, path string) error {
	req := node.SBOMRequest{Images: s.images(), Pull: row.PullRef, Limits: s.limits(10 * time.Minute), Labels: s.labels()}
	if row.BuiltOnServerID != nil && *row.BuiltOnServerID == srv.ID {
		req.Image = row.LocalRef
	}
	if row.PullRef != "" {
		opts, err := s.d.Host.PullOptions(ctx, row.OrgID, row.PullRef, srv)
		if err != nil {
			return err
		}
		req.PullOptions = opts
		release, err := s.d.Host.HoldRegistry(ctx, row.PullRef)
		if err != nil {
			return err
		}
		defer release()
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".sbom-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	zw := gzip.NewWriter(tmp)
	res, err := rt.SBOM(ctx, req, zw)
	err = errors.Join(err, zw.Close(), tmp.Close())
	if err != nil {
		return err
	}
	if fi, err := os.Stat(tmp.Name()); err == nil && fi.Size() > maxStoredSBOM {
		return fmt.Errorf("its SBOM is %d MB gzipped, over the %d MB Dock keeps", fi.Size()>>20, maxStoredSBOM>>20)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	return s.d.Store.SetImageScanSBOM(context.WithoutCancel(ctx), store.SetImageScanSBOMParams{
		Distro: res.Distro, Packages: int64(res.Packages), SbomBytes: res.Bytes, SbomAt: new(now().Unix()), ServerID: &srv.ID, ID: row.ID,
	})
}

func (s *Service) matchSBOM(ctx context.Context, row store.ImageScan, rt node.Runtime, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("read the stored SBOM: %w", err)
	}
	var found []node.Finding
	res, err := rt.Match(ctx, node.MatchRequest{Images: s.images(), Limits: s.limits(5 * time.Minute), Labels: s.labels()},
		io.LimitReader(zr, node.MaxSBOMBytes), func(f node.Finding) error {
			found = append(found, f)
			return nil
		})
	if errors.Is(err, node.ErrNoScanDatabase) {
		s.mu.Lock()
		clear(s.db)
		s.mu.Unlock()
	}
	if err != nil {
		return err
	}
	fresh, err := s.WriteFindings(context.WithoutCancel(ctx), row.ID, found, res)
	if err != nil {
		return err
	}
	if scan, err := s.d.Store.GetImageScan(ctx, row.ID); err == nil {
		s.d.Host.VulnAlerts(ctx, scan, row.MatchedAt != nil, fresh, 0)
		s.d.Host.PublishScan(ctx, scan)
	}
	return nil
}

// FindingKey is a finding as alerts tell them apart: a vulnerability in
// a package.
type FindingKey struct{ ID, Package string }

// WriteFindings replaces a scan's findings with a match's, in one
// transaction, and returns the ones it hadn't found before.
func (s *Service) WriteFindings(ctx context.Context, scanID int64, found []node.Finding, res node.MatchResult) (fresh map[FindingKey]bool, err error) {
	t := now().Unix()
	counts := countFindings(found)
	var built *int64
	if !res.DatabaseBuilt.IsZero() {
		built = new(res.DatabaseBuilt.Unix())
	}
	fresh = map[FindingKey]bool{}
	return fresh, s.d.Store.Tx(ctx, func(q *store.Queries) error {
		clear(fresh)
		seen, err := q.ListImageFindingsSeen(ctx, scanID)
		if err != nil {
			return err
		}
		first := make(map[[3]string]int64, len(seen))
		for _, f := range seen {
			first[[3]string{f.VulnID, f.Package, f.Version}] = f.FirstSeenAt
		}
		if err := q.DeleteImageFindings(ctx, scanID); err != nil {
			return err
		}
		for _, f := range found {
			at, ok := first[[3]string{f.ID, f.Package, f.Version}]
			if !ok {
				at = t
				fresh[FindingKey{f.ID, f.Package}] = true
			}
			if err := q.AddImageFinding(ctx, store.AddImageFindingParams{
				ScanID: scanID, Severity: int64(f.Severity), VulnID: f.ID, Package: f.Package, Version: f.Version,
				PkgType: f.Type, FixedIn: f.FixedIn, Kev: boolInt(f.KEV), Epss: f.EPSS, FirstSeenAt: at,
			}); err != nil {
				return err
			}
		}
		return q.SetImageScanResult(ctx, store.SetImageScanResultParams{
			MatchedAt: &t, DbBuiltAt: built, Critical: counts.critical, High: counts.high, Medium: counts.medium,
			Low: counts.low, Other: counts.other, Fixable: counts.fixable, Kev: counts.kev, Truncated: int64(res.Truncated),
			WorstFix: string(counts.worstFix), ID: scanID,
		})
	})
}

type findingCounts struct {
	critical, high, medium, low, other, fixable, kev int64
	worstFix                                         apitypes.FixKind
}

// WorstFix is what fixes the worst of found: rebuilding (a system
// package's fix), upgrading, or nothing yet; "" when none is critical
// or high.
func WorstFix(found []node.Finding) apitypes.FixKind {
	return countFindings(found).worstFix
}

func countFindings(found []node.Finding) findingCounts {
	var n findingCounts
	worst := node.SeverityHigh
	for _, f := range found {
		switch f.Severity {
		case node.SeverityCritical:
			n.critical++
		case node.SeverityHigh:
			n.high++
		case node.SeverityMedium:
			n.medium++
		case node.SeverityLow:
			n.low++
		default:
			n.other++
		}
		if f.FixedIn != "" {
			n.fixable++
		}
		if f.KEV {
			n.kev++
		}
	}
	if n.critical > 0 {
		worst = node.SeverityCritical
	} else if n.high == 0 {
		return n
	}
	n.worstFix = apitypes.FixNone
	for _, f := range found {
		if f.Severity != worst || f.FixedIn == "" {
			continue
		}
		if SystemPackage(f.Type) {
			return n.with(apitypes.FixRebuild)
		}
		n.worstFix = apitypes.FixUpgrade
	}
	return n
}

func (n findingCounts) with(k apitypes.FixKind) findingCounts { n.worstFix = k; return n }

// SystemPackage says whether a package of type t comes with the image's
// distribution, so rebuilding on a newer base image fixes it.
func SystemPackage(t string) bool {
	switch t {
	case "apk", "deb", "rpm", "alpm", "portage":
		return true
	}
	return false
}

func (s *Service) failed(ctx context.Context, row store.ImageScan, err error) {
	ctx = context.WithoutCancel(ctx)
	tries := row.Attempts + 1
	msg := err.Error()
	if len(msg) > 1000 {
		msg = msg[:1000]
	}
	p := store.SetImageScanStateParams{State: string(apitypes.ScanFailed), Error: msg, Attempts: tries, ID: row.ID}
	if tries < attempts {
		wait := min(retryFirst<<(tries-1), retryMax)
		p.State, p.NextAttemptAt = string(apitypes.ScanQueued), new(now().Add(wait).Unix())
	}
	s.d.Log.Warn("image scan failed", "scan", row.ID, "image", row.ImageKey, "attempt", tries, "err", err)
	if err := s.d.Store.SetImageScanState(ctx, p); err != nil {
		s.d.Log.Error("record a failed scan", "scan", row.ID, "err", err)
	}
	if scan, err := s.d.Store.GetImageScan(ctx, row.ID); err == nil {
		s.d.Host.PublishScan(ctx, scan)
	}
}

func (s *Service) setState(ctx context.Context, row store.ImageScan, state apitypes.ScanState, msg string) {
	err := s.d.Store.SetImageScanState(ctx, store.SetImageScanStateParams{
		State: string(state), Error: msg, Attempts: row.Attempts, NextAttemptAt: row.NextAttemptAt, ID: row.ID,
	})
	if err != nil {
		s.d.Log.Error("record a scan's state", "scan", row.ID, "err", err)
		return
	}
	row.State, row.Error = string(state), msg
	s.d.Host.PublishScan(ctx, row)
}

// Trim removes a batch of scans no release refers to any more, their
// findings and SBOMs, and returns how many went.
func (s *Service) Trim(ctx context.Context, batch int64) (int, error) {
	ids, err := s.d.Store.ListOrphanImageScans(ctx, batch)
	if err != nil {
		return 0, err
	}
	for _, id := range ids {
		if err := os.Remove(s.SBOMPath(id)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return 0, err
		}
		err := s.d.Store.Tx(ctx, func(q *store.Queries) error {
			if err := q.DeleteImageFindings(ctx, id); err != nil {
				return err
			}
			return q.DeleteImageScan(ctx, id)
		})
		if err != nil {
			return 0, err
		}
	}
	return len(ids), nil
}
