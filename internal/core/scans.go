package core

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"iter"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Image vulnerability scanning (ADR 0074). The rule everything here
// serves: a scan never makes a build or deploy slower. So
//
//   - every build, deploy, wake and environment move counts itself busy
//     (scanBusy/scanDone) for as long as it runs: a lock and a counter,
//     and the running scan's cancel, which kills its job container on the
//     builder. That is all a deploy pays: it takes nothing the scanner
//     holds and waits for nothing;
//   - the scanner starts work only when nothing has been busy anywhere on
//     the platform for [scan] quiet_seconds, one job at a time, and
//     checks again before each step;
//   - a preempted scan goes back to the queue as it was, without counting
//     as an attempt.
//
// The worker is one goroutine that exists only while there is work, like
// the job scheduler: a deploy ending kicks it (its release may have gone
// live with an image never scanned), it waits for the quiet minute,
// attaches live releases to scans (one per image), runs what is queued
// and exits. With nothing queued an idle daemon has no goroutine and no
// timer for scanning.

const (
	scanRetryFirst = 10 * time.Minute
	scanRetryMax   = 24 * time.Hour
	scanAttempts   = 5
)

const scanSyncBatch = 200

type scanState struct {
	mu sync.Mutex

	busy     int
	lastBusy time.Time

	cancel context.CancelFunc

	running bool
	kick    chan struct{}

	enabled bool

	db map[int64]time.Time

	quiet time.Duration

	refreshAt time.Time
	// imported is the sha256 of the database archive an operator imported
	// last, "" for none (ADR 0074 phase 3).
	imported string

	tagsChecked time.Time
}

func newScanState() scanState {
	return scanState{kick: make(chan struct{}, 1), db: map[int64]time.Time{}}
}

func (c *Core) scanBusy() {
	s := &c.scans
	s.mu.Lock()
	s.busy++
	if s.cancel != nil {
		s.cancel()
	}
	s.mu.Unlock()
}

func (c *Core) scanDone() {
	s := &c.scans
	s.mu.Lock()
	s.busy--
	s.lastBusy = time.Now()
	s.mu.Unlock()
	c.kickScans()
}

func (c *Core) kickScans() {
	s := &c.scans
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.running:
		select {
		case s.kick <- struct{}{}:
		default:
		}
	case s.enabled && c.ctx != nil && c.ctx.Err() == nil:
		s.running = true
		c.wg.Add(1)
		c.goCaught("scanning images", func() { c.runScans() })
	}
}

func (c *Core) startScans(ctx context.Context) {
	on, err := c.store.GetScanning(ctx)
	if store.IsNotFound(err) {
		on, err = 1, nil
	}
	if err != nil {
		c.log.Error("read the scanning setting", "err", err)
		return
	}
	if err := c.store.RequeueInterruptedScans(ctx); err != nil {
		c.log.Error("requeue scans", "err", err)
	}

	tmps, _ := filepath.Glob(filepath.Join(c.cfg.DataDir, "sboms", ".sbom-*"))
	for _, f := range tmps {
		_ = os.Remove(f)
	}
	imported, err := c.store.GetScanDatabaseImport(ctx)
	if err != nil && !store.IsNotFound(err) {
		c.log.Error("read the imported database", "err", err)
	}

	var tagsChecked time.Time
	if last, err := c.store.GetTagsChecked(ctx); err != nil && !store.IsNotFound(err) {
		c.log.Error("read the last tag check", "err", err)
	} else if last > 0 {
		tagsChecked = time.Unix(last, 0)
	}
	c.scans.mu.Lock()
	c.scans.enabled = on != 0
	c.scans.imported = imported
	c.scans.tagsChecked = tagsChecked
	c.scans.lastBusy = time.Now()
	c.scans.mu.Unlock()
	c.kickScans()
}

func (c *Core) quietFor() time.Duration {
	if c.scans.quiet > 0 {
		return c.scans.quiet
	}
	if q := c.cfg.Scan.QuietSeconds; q > 0 {
		return time.Duration(q) * time.Second
	}
	return time.Minute
}

func (c *Core) scanWait() time.Duration {
	s := &c.scans
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.busy > 0 {
		return -1
	}
	if left := c.quietFor() - time.Since(s.lastBusy); left > 0 {
		return left
	}
	return 0
}

func (c *Core) scanStep() (ctx context.Context, end func(), ok bool) {
	s := &c.scans
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.busy > 0 || !s.enabled {
		return nil, nil, false
	}
	ctx, cancel := context.WithCancel(c.ctx)
	s.cancel = cancel
	return ctx, func() {
		s.mu.Lock()
		s.cancel = nil
		s.mu.Unlock()
		cancel()
	}, true
}

func (c *Core) runScans() {
	defer c.wg.Done()
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	for {
		wait := c.scanWait()
		if wait == 0 {

			more, retry := false, now().Add(time.Minute)
			c.safely("a pass of the image scanner", func() { more, retry = c.scanPass() })
			if c.ctx.Err() != nil {
				return
			}
			if more {
				continue
			}
			if retry.IsZero() {
				if c.stopScans() {
					return
				}
				continue
			}
			wait = max(time.Until(retry), time.Second)
		}
		var wake <-chan time.Time
		if wait > 0 {
			timer.Reset(wait)
			wake = timer.C
		}
		select {
		case <-c.ctx.Done():
			timer.Stop()
			return
		case <-c.scans.kick:
			timer.Stop()
		case <-wake:
		}
	}
}

func (c *Core) stopScans() bool {
	s := &c.scans
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case <-s.kick:
		return false
	default:
		s.running = false
		return true
	}
}

func (c *Core) scanPass() (more bool, retry time.Time) {
	ctx, end, ok := c.scanStep()
	if !ok {
		return false, time.Time{}
	}
	defer end()
	if err := c.syncScans(ctx); err != nil {
		if ctx.Err() == nil {
			c.log.Error("attach releases to scans", "err", err)
		}
		return c.scanPreempted(ctx), time.Time{}
	}
	builders, prod, nonProd := c.scanBuilders(ctx)
	if len(builders) == 0 {
		return false, time.Time{}
	}
	if srv, ok := c.scanImportDue(builders); ok {
		c.importScanDatabase(ctx, srv)
		return true, time.Time{}
	}
	n := now()
	if srv, ok := c.scanRefreshDue(builders, n); ok {
		c.refreshScanDatabase(ctx, srv)
		return true, time.Time{}
	}
	if c.tagCheckDue(n) {
		c.checkTags(ctx, builders[0])
		return true, time.Time{}
	}
	row, err := c.store.NextImageScan(ctx, store.NextImageScanParams{Now: ptr(n.Unix()), ProductionBuilder: boolInt(prod), NonProductionBuilder: boolInt(nonProd)})
	if store.IsNotFound(err) {
		due, err := c.store.NextImageScanRetry(ctx, ptr(n.Unix()))
		if err != nil || due == 0 {
			return false, time.Time{}
		}
		return false, time.Unix(due, 0)
	}
	if err != nil {
		c.log.Error("next scan", "err", err)
		return false, time.Time{}
	}
	c.runScan(ctx, row, builders)
	return true, time.Time{}
}

func (c *Core) scanPreempted(ctx context.Context) bool {
	return ctx.Err() != nil && c.ctx.Err() == nil
}

func (c *Core) scanBuilders(ctx context.Context) (out []store.Server, prod, nonProd bool) {
	servers, err := c.store.ListServers(ctx)
	if err != nil {
		c.log.Error("list servers for scans", "err", err)
		return nil, false, false
	}
	return c.scanners(servers)
}

func (c *Core) scanners(servers []store.Server) (out []store.Server, prod, nonProd bool) {
	for s := range c.scanning(servers) {
		out = append(out, s)
		prod, nonProd = prod || s.ScansProduction, nonProd || s.ScansNonProduction
	}
	return out, prod, nonProd
}

func (c *Core) scanKinds(servers []store.Server) (prod, nonProd bool) {
	for s := range c.scanning(servers) {
		prod, nonProd = prod || s.ScansProduction, nonProd || s.ScansNonProduction
	}
	return prod, nonProd
}

func (c *Core) scanning(servers []store.Server) iter.Seq[store.Server] {
	return func(yield func(store.Server) bool) {
		for s := range c.scanRoles(servers) {
			if c.connected(s.ID) == nil || c.diskFull(s.ID) {
				continue
			}
			if !yield(s) {
				return
			}
		}
	}
}

// scanRoles yields the builders among servers that scan some kind's
// images, online or not, each with the scans flags it acts on (scansKind):
// what an operator set apart from what it builds (ADR 0074 amendment
// 2026-11-27). With the registry, the control plane scans a kind only
// while no other server scans it, online or not: a scan can wait, and
// every scanner keeps a database of gigabytes. Without it images stay
// where they were built, so the control plane scans its own.
func (c *Core) scanRoles(servers []store.Server) iter.Seq[store.Server] {
	return func(yield func(store.Server) bool) {
		var remoteProd, remoteNonProd bool
		for _, s := range servers {
			if !s.Local && c.canBuild(s) && c.reg != nil {
				remoteProd = remoteProd || s.ScansProduction
				remoteNonProd = remoteNonProd || s.ScansNonProduction
			}
		}
		for _, s := range servers {
			if !c.canBuild(s) {
				continue
			}
			if s.Local {
				s.ScansProduction = s.ScansProduction && !remoteProd
				s.ScansNonProduction = s.ScansNonProduction && !remoteNonProd
			}
			if scansAny(s) && !yield(s) {
				return
			}
		}
	}
}

func scansKind(s store.Server, kind apitypes.EnvironmentKind) bool {
	if kind == apitypes.KindProduction {
		return s.ScansProduction
	}
	return s.ScansNonProduction
}

func scansAny(s store.Server) bool {
	return s.Builder && (s.ScansProduction || s.ScansNonProduction)
}

func (c *Core) syncScans(ctx context.Context) error {
	rows, err := c.store.ListUnscannedReleases(ctx, scanSyncBatch)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if err := ctx.Err(); err != nil {
			return err
		}
		img, ok := c.scanImageOf(ctx, r)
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
		err := c.store.Tx(ctx, func(q *store.Queries) error {
			scan, err := q.GetImageScanByKey(ctx, img.key)
			switch {
			case store.IsNotFound(err):
				scan, err = q.AddImageScan(ctx, store.AddImageScanParams{
					ImageKey: img.key, PullRef: img.pull, LocalRef: img.local, BuiltOnServerID: img.builtOn,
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
			c.vulnAlerts(ctx, attached, vulnNewImage, nil, r.ServiceID)
		}
		c.publishScan(ctx, attached)
	}
	return nil
}

type scanImage struct {
	key, pull, local string
	builtOn          *int64
	unsupported      string

	base, baseDigest string
}

func (c *Core) scanImageOf(ctx context.Context, r store.ListUnscannedReleasesRow) (scanImage, bool) {
	switch {
	case r.ImageDigest != "" && c.reg != nil:

		return scanImage{key: r.ImageDigest, pull: c.registryRef(r.ImageRef, r.ImageDigest), local: r.ImageRef, builtOn: r.BuiltOnServerID}, true
	case c.dockNamed(r.ImageRef) && r.ImageID != "":

		on := r.BuiltOnServerID
		if on == nil {
			on = &r.ServerID
		}
		return scanImage{key: "local:" + r.ImageID, local: r.ImageRef, builtOn: on}, true
	}
	pinned := r.PinnedRef
	if pinned == "" {
		if strings.Contains(r.ImageRef, "@sha256:") {
			pinned = r.ImageRef
		} else {
			rt := c.connected(r.ServerID)
			if rt == nil {
				return scanImage{}, false
			}
			d, err := rt.ImageDigest(ctx, r.ImageRef)
			if err != nil {
				if ctx.Err() == nil {
					c.log.Warn("read a live image's digest", "release", r.ID, "err", err)
				}
				return scanImage{}, false
			}
			pinned = d
		}
		if pinned != "" {
			if err := c.store.SetReleasePinnedRef(ctx, store.SetReleasePinnedRefParams{PinnedRef: pinned, ID: r.ID}); err != nil {
				return scanImage{}, false
			}
		}
	}
	if pinned == "" {
		return scanImage{key: "release:" + strconv.FormatInt(r.ID, 10),
			unsupported: "Dock can't tell which image this is: it has no registry digest. Deploy it by digest (--image name@sha256:...) to get it scanned"}, true
	}
	_, digest, _ := strings.Cut(pinned, "@")
	img := scanImage{key: digest, pull: pinned}
	if tag := imageTag(r.ImageRef); tag != "" {
		img.base, img.baseDigest = tag, digest
	}
	return img, true
}

func (c *Core) sbomPath(scanID int64) string {
	return filepath.Join(c.cfg.DataDir, "sboms", strconv.FormatInt(scanID, 10)+".json.gz")
}

func (c *Core) scanLimits(timeout time.Duration) node.ScanLimits {
	mb := c.cfg.Scan.MemoryMB
	if mb <= 0 {
		mb = 1024
	}
	return node.ScanLimits{MemoryBytes: int64(mb) << 20, Timeout: timeout}
}

func (c *Core) scanImages() node.ScanImages {
	return node.ScanImages{Syft: c.cfg.Scan.SyftImage, Grype: c.cfg.Scan.GrypeImage, Tool: c.cfg.Backup.ResticImage}
}

func (c *Core) runScan(ctx context.Context, row store.ImageScan, builders []store.Server) {
	srv, ok := c.scanServer(row, builders)
	if !ok {
		if why := c.scanParked(ctx, row); why != "" {

			parked := row
			parked.NextAttemptAt = ptr(now().Add(scanRetryMax).Unix())
			c.setScanState(ctx, parked, apitypes.ScanQueued, why)
			return
		}

		c.scanFailed(ctx, row, errors.New("the server with this image can't scan it now"))
		return
	}
	rt := c.connected(srv.ID)
	if rt == nil {
		return
	}
	c.setScanState(ctx, row, apitypes.ScanScanning, "")
	err := c.scanOn(ctx, row, srv, rt)
	switch {
	case err == nil:
		return
	case c.scanPreempted(ctx):

		c.setScanState(context.WithoutCancel(ctx), row, apitypes.ScanQueued, row.Error)
	case c.ctx.Err() != nil:

	default:
		c.scanFailed(ctx, row, c.nodeErr(srv.ID, err))
	}
}

func (c *Core) scanParked(ctx context.Context, row store.ImageScan) string {
	if row.PullRef != "" || row.BuiltOnServerID == nil {
		return ""
	}
	srv, err := c.store.GetServer(ctx, *row.BuiltOnServerID)
	if err != nil {
		return ""
	}
	kind := apitypes.KindNonProduction
	if row.Production != 0 {
		kind = apitypes.KindProduction
	}
	if srv.Builder && scansKind(srv, kind) {
		return ""
	}
	return fmt.Sprintf("Only %s has this image, and it doesn't scan %s images; let it with `dock server update %s --scans all`", srv.Name, kindWords(kind), srv.Name)
}

func (c *Core) scanServer(row store.ImageScan, builders []store.Server) (store.Server, bool) {
	kind := apitypes.KindNonProduction
	if row.Production != 0 {
		kind = apitypes.KindProduction
	}
	may := func(s store.Server) bool { return scansKind(s, kind) }
	for _, s := range builders {
		if row.BuiltOnServerID != nil && s.ID == *row.BuiltOnServerID && may(s) {
			return s, true
		}
	}
	if row.PullRef == "" {
		return store.Server{}, false
	}
	for _, s := range builders {
		if may(s) {
			return s, true
		}
	}
	return store.Server{}, false
}

func (c *Core) scanOn(ctx context.Context, row store.ImageScan, srv store.Server, rt node.Runtime) error {
	labels := node.Labels{ControlPlane: c.install}
	if err := c.ensureScanDatabase(ctx, srv, rt, labels); err != nil {
		return err
	}
	path := c.sbomPath(row.ID)
	if _, err := os.Stat(path); err != nil {
		if err := c.makeSBOM(ctx, row, srv, rt, labels, path); err != nil {
			return err
		}
	}
	return c.matchSBOM(ctx, row, rt, labels, path)
}

func (c *Core) ensureScanDatabase(ctx context.Context, srv store.Server, rt node.Runtime, labels node.Labels) error {
	c.scans.mu.Lock()
	built := c.scans.db[srv.ID]
	c.scans.mu.Unlock()
	if !built.IsZero() {
		return nil
	}
	db, err := rt.ScanDatabase(ctx, node.ScanDatabaseRequest{Images: c.scanImages(), Labels: labels})
	if err == nil && db.Built.IsZero() && c.cfg.Scan.Offline {
		err = errors.New("this server has no vulnerability database, and [scan] offline keeps it from downloading one: import one with `dock scanning import FILE`")
	}
	if err == nil && db.Built.IsZero() {
		db, err = rt.ScanDatabase(ctx, node.ScanDatabaseRequest{Images: c.scanImages(), Update: true, Labels: labels})
		if err == nil {
			c.setScanChecked(srv.ID)
		}
	}
	if err != nil {
		if ctx.Err() == nil {
			c.setServerScanError(srv.ID, nil, err.Error())
		}
		return fmt.Errorf("vulnerability database: %w", err)
	}
	c.scans.mu.Lock()
	c.scans.db[srv.ID] = db.Built
	c.scans.mu.Unlock()
	c.setServerScanError(srv.ID, ptr(db.Built.Unix()), "")
	return nil
}

const scanRefreshEvery = 24 * time.Hour

func (c *Core) scanRefreshDue(builders []store.Server, at time.Time) (store.Server, bool) {
	if c.cfg.Scan.Offline {
		return store.Server{}, false
	}
	var next time.Time
	for _, s := range builders {
		if s.ScanDbBuiltAt == nil {
			continue
		}
		due := at
		if s.ScanDbCheckedAt != nil {
			due = time.Unix(*s.ScanDbCheckedAt, 0).Add(scanRefreshEvery)
		}
		if !due.After(at) {
			return s, true
		}
		if next.IsZero() || due.Before(next) {
			next = due
		}
	}
	c.scans.mu.Lock()
	c.scans.refreshAt = next
	c.scans.mu.Unlock()
	return store.Server{}, false
}

func (c *Core) refreshScanDatabase(ctx context.Context, srv store.Server) {
	rt := c.connected(srv.ID)
	if rt == nil {
		return
	}
	db, err := rt.ScanDatabase(ctx, node.ScanDatabaseRequest{Images: c.scanImages(), Update: true, Labels: node.Labels{ControlPlane: c.install}})
	if c.scanPreempted(ctx) || c.ctx.Err() != nil {
		return
	}
	c.setScanChecked(srv.ID)
	if err != nil {
		c.log.Warn("refresh the vulnerability database", "server", srv.Name, "err", err)
		c.setServerScanError(srv.ID, srv.ScanDbBuiltAt, "refreshing the vulnerability database: "+err.Error())
		return
	}
	c.scans.mu.Lock()
	c.scans.db[srv.ID] = db.Built
	c.scans.mu.Unlock()
	c.setServerScanError(srv.ID, ptr(db.Built.Unix()), "")
	n, err := c.store.RequeueStaleLiveScans(context.WithoutCancel(ctx), ptr(db.Built.Unix()))
	if err != nil {
		c.log.Error("queue images to match again", "err", err)
		return
	}
	c.log.Info("vulnerability database refreshed", "server", srv.Name, "built", db.Built, "rematch", n)
}

func (c *Core) setScanChecked(serverID int64) {
	if err := c.store.SetServerScanChecked(context.WithoutCancel(c.ctx), store.SetServerScanCheckedParams{ScanDbCheckedAt: ptr(now().Unix()), ID: serverID}); err != nil {
		c.log.Warn("record the scan database check", "server", serverID, "err", err)
	}
}

func (c *Core) kickScanRefresh() {
	c.scans.mu.Lock()
	due := c.scans.enabled && !c.scans.refreshAt.IsZero() && !now().Before(c.scans.refreshAt)
	c.scans.mu.Unlock()
	if due {
		c.kickScans()
	}
}

func (c *Core) setServerScanError(serverID int64, built *int64, msg string) {
	if err := c.store.SetServerScanDatabase(context.WithoutCancel(c.ctx), store.SetServerScanDatabaseParams{ScanDbBuiltAt: built, ScanError: msg, ID: serverID}); err != nil {
		c.log.Warn("record the scan database", "server", serverID, "err", err)
	}
}

func (c *Core) makeSBOM(ctx context.Context, row store.ImageScan, srv store.Server, rt node.Runtime, labels node.Labels, path string) error {
	req := node.SBOMRequest{Images: c.scanImages(), Pull: row.PullRef, Limits: c.scanLimits(10 * time.Minute), Labels: labels}
	if row.BuiltOnServerID != nil && *row.BuiltOnServerID == srv.ID {
		req.Image = row.LocalRef
	}
	if row.PullRef != "" {
		if repo, ok := c.inRegistry(row.PullRef); ok {
			req.PullOptions = node.PullOptions{Token: c.reg.Token("server "+srv.Name, repo, false)}
			release, err := c.useRegistry(ctx)
			if err != nil {
				return err
			}
			defer release()
		} else {
			login, _, err := c.registryLogin(ctx, row.OrgID, row.PullRef)
			if err != nil {
				return err
			}
			req.PullOptions = login
		}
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
	return c.store.SetImageScanSBOM(context.WithoutCancel(ctx), store.SetImageScanSBOMParams{
		Distro: res.Distro, Packages: int64(res.Packages), SbomBytes: res.Bytes, SbomAt: ptr(now().Unix()), ServerID: &srv.ID, ID: row.ID,
	})
}

const maxStoredSBOM = 8 << 20

func (c *Core) matchSBOM(ctx context.Context, row store.ImageScan, rt node.Runtime, labels node.Labels, path string) error {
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
	res, err := rt.Match(ctx, node.MatchRequest{Images: c.scanImages(), Limits: c.scanLimits(5 * time.Minute), Labels: labels},
		io.LimitReader(zr, node.MaxSBOMBytes), func(f node.Finding) error {
			found = append(found, f)
			return nil
		})
	if errors.Is(err, node.ErrNoScanDatabase) {

		c.scans.mu.Lock()
		clear(c.scans.db)
		c.scans.mu.Unlock()
	}
	if err != nil {
		return err
	}
	fresh, err := c.writeFindings(context.WithoutCancel(ctx), row.ID, found, res)
	if err != nil {
		return err
	}
	if scan, err := c.store.GetImageScan(ctx, row.ID); err == nil {
		check := vulnRematched
		if row.MatchedAt == nil {
			check = vulnNewImage
		}

		c.vulnAlerts(ctx, scan, check, fresh, 0)
		c.publishScan(ctx, scan)
	}
	return nil
}

func (c *Core) writeFindings(ctx context.Context, scanID int64, found []node.Finding, res node.MatchResult) (fresh map[findingKey]bool, err error) {
	t := now().Unix()
	counts := countFindings(found)
	var built *int64
	if !res.DatabaseBuilt.IsZero() {
		built = ptr(res.DatabaseBuilt.Unix())
	}
	fresh = map[findingKey]bool{}
	return fresh, c.store.Tx(ctx, func(q *store.Queries) error {
		clear(fresh)
		seen, err := q.ListImageFindingsSeen(ctx, scanID)
		if err != nil {
			return err
		}
		first := make(map[[3]string]int64, len(seen))
		for _, s := range seen {
			first[[3]string{s.VulnID, s.Package, s.Version}] = s.FirstSeenAt
		}
		if err := q.DeleteImageFindings(ctx, scanID); err != nil {
			return err
		}
		for _, f := range found {
			at, ok := first[[3]string{f.ID, f.Package, f.Version}]
			if !ok {
				at = t
				fresh[findingKey{f.ID, f.Package}] = true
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
		if systemPackage(f.Type) {
			return n.with(apitypes.FixRebuild)
		}
		n.worstFix = apitypes.FixUpgrade
	}
	return n
}

func (n findingCounts) with(k apitypes.FixKind) findingCounts { n.worstFix = k; return n }

func systemPackage(t string) bool {
	switch t {
	case "apk", "deb", "rpm", "alpm", "portage":
		return true
	}
	return false
}

func (c *Core) scanFailed(ctx context.Context, row store.ImageScan, err error) {
	ctx = context.WithoutCancel(ctx)
	attempts := row.Attempts + 1
	msg := err.Error()
	if len(msg) > 1000 {
		msg = msg[:1000]
	}
	p := store.SetImageScanStateParams{State: string(apitypes.ScanFailed), Error: msg, Attempts: attempts, ID: row.ID}
	if attempts < scanAttempts {
		wait := min(scanRetryFirst<<(attempts-1), scanRetryMax)
		p.State, p.NextAttemptAt = string(apitypes.ScanQueued), ptr(now().Add(wait).Unix())
	}
	c.log.Warn("image scan failed", "scan", row.ID, "image", row.ImageKey, "attempt", attempts, "err", err)
	if err := c.store.SetImageScanState(ctx, p); err != nil {
		c.log.Error("record a failed scan", "scan", row.ID, "err", err)
	}
	if scan, err := c.store.GetImageScan(ctx, row.ID); err == nil {
		c.publishScan(ctx, scan)
	}
}

func (c *Core) setScanState(ctx context.Context, row store.ImageScan, state apitypes.ScanState, msg string) {
	err := c.store.SetImageScanState(ctx, store.SetImageScanStateParams{
		State: string(state), Error: msg, Attempts: row.Attempts, NextAttemptAt: row.NextAttemptAt, ID: row.ID,
	})
	if err != nil {
		c.log.Error("record a scan's state", "scan", row.ID, "err", err)
		return
	}
	row.State, row.Error = string(state), msg
	c.publishScan(ctx, row)
}

func (c *Core) publishScan(ctx context.Context, row store.ImageScan) {
	uses, err := c.store.ListImageScanLiveUses(context.WithoutCancel(ctx), &row.ID)
	if err != nil {
		return
	}
	for _, u := range uses {
		scan := toImageScan(row, c.imageName(u.ImageRef, apitypes.ImageUse{Project: u.Project, Service: u.Service, Release: u.Number}))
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
		scan := toImageScan(row, c.imageName(u.ImageRef, apitypes.ImageUse{Project: u.Project, Service: u.Service, Release: u.Number}))
		c.bus.publish(busEvent{orgID: u.OrgID, projectID: u.ProjectID, envID: u.EnvironmentID, serviceID: u.ServiceID, ev: apitypes.Event{
			Type: apitypes.EventScan, Time: now(), Project: u.Project, Environment: u.Environment, Service: u.Service, Scan: &scan,
		}})
	}
}

func (c *Core) trimScans(ctx context.Context) (int, error) {
	ids, err := c.store.ListOrphanImageScans(ctx, retentionBatch)
	if err != nil {
		return 0, err
	}
	for _, id := range ids {
		if err := os.Remove(c.sbomPath(id)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return 0, err
		}
		err := c.store.Tx(ctx, func(q *store.Queries) error {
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

func boolInt(b bool) int64 {
	if b {
		return 1
	}
	return 0
}
