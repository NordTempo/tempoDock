package core

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/images"
	"github.com/NordTempo/tempoDock/internal/core/jobrun"
	"github.com/NordTempo/tempoDock/internal/core/scans"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/restic"
	"github.com/NordTempo/tempoDock/internal/sorted"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Where a server's disk goes (ADR 0035). Read when someone asks: Docker
// sizes every image and volume for it, which takes seconds, so nothing
// reads it on a timer. The last reading of each server is kept in memory
// and answered at once; one older than diskFresh is read again in the
// background and the new one goes out as a disk event (the 0035
// amendment). Concurrent reads of one server share one read.

const diskFresh = time.Minute

const diskReadTimeout = 3 * time.Minute

type diskState struct {
	mu         sync.Mutex
	last       map[int64]apitypes.ServerDisk
	refreshing map[int64]bool

	volumes map[int64]map[int64]int64

	tried map[int64]time.Time
}

// ServerDisk returns where a server's disk goes: its services' volumes,
// images by what keeps them, BuildKit's cache, Dock's own data and the
// rest of the filesystem, and what a prune would free. The first time it
// waits for the read; after that it answers with the last reading, and if
// that is older than diskFresh, marks it refreshing and reads again in
// the background. Operators only.
func (c *Core) ServerDisk(ctx context.Context, a Actor, name string) (apitypes.ServerDisk, error) {
	if err := a.requirePlatform(ServersManage, "managing servers"); err != nil {
		return apitypes.ServerDisk{}, err
	}
	srv, err := c.loadServer(ctx, name)
	if err != nil {
		return apitypes.ServerDisk{}, err
	}
	s := &c.disk
	s.mu.Lock()
	d, ok := s.last[srv.ID]
	busy := s.refreshing[srv.ID]
	s.mu.Unlock()
	if !ok {
		return c.readDiskShared(ctx, srv)
	}
	if busy || now().Sub(d.ReadAt) >= diskFresh {
		c.refreshDisk(srv)
		d.Refreshing = true
	}
	return d, nil
}

func (c *Core) readDiskShared(ctx context.Context, srv store.Server) (apitypes.ServerDisk, error) {
	v, err, _ := c.diskReads.Do(strconv.FormatInt(srv.ID, 10), func() (any, error) {

		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), diskReadTimeout)
		defer cancel()
		d, vols, err := c.readDisk(ctx, srv)
		if err == nil {
			c.disk.mu.Lock()
			if c.disk.last == nil {
				c.disk.last, c.disk.volumes = map[int64]apitypes.ServerDisk{}, map[int64]map[int64]int64{}
			}
			c.disk.last[srv.ID], c.disk.volumes[srv.ID] = d, vols
			c.disk.mu.Unlock()
		}
		return d, err
	})
	if err != nil {
		return apitypes.ServerDisk{}, err
	}
	return v.(apitypes.ServerDisk), nil
}

func (c *Core) refreshDisk(srv store.Server) {
	s := &c.disk
	s.mu.Lock()
	if s.refreshing[srv.ID] {
		s.mu.Unlock()
		return
	}
	if s.refreshing == nil {
		s.refreshing = map[int64]bool{}
	}
	s.refreshing[srv.ID] = true
	s.mu.Unlock()
	c.wg.Add(1)
	c.goCaught("reading a server's disk", func() {
		defer c.wg.Done()
		d, err := c.readDiskShared(c.ctx, srv)
		s.mu.Lock()
		delete(s.refreshing, srv.ID)
		if err != nil {
			d = s.last[srv.ID]
			d.Error = "reading it again failed: " + err.Error()
		}
		s.mu.Unlock()
		if err != nil {
			c.log.Warn("read a server's disk", "server", srv.Name, "err", err)
			if d.Server == "" {
				return
			}
		}
		c.bus.publish(busEvent{serverStats: true, ev: apitypes.Event{Type: apitypes.EventDisk, Disk: &d}})
	})
}

func (c *Core) readDisk(ctx context.Context, srv store.Server) (apitypes.ServerDisk, map[int64]int64, error) {
	rt := c.connected(srv.ID)
	if rt == nil {
		return apitypes.ServerDisk{}, nil, errf(apitypes.CodeServerOffline, "server %s is offline; its disk can be read once it is back", srv.Name)
	}
	req, err := c.images.Request(ctx, srv)
	if err != nil {
		return apitypes.ServerDisk{}, nil, err
	}
	du, err := rt.DiskUsage(ctx, req)
	if err != nil {
		return apitypes.ServerDisk{}, nil, c.nodeErr(srv.ID, err)
	}
	host, err := rt.HostStats(ctx)
	if err != nil {
		return apitypes.ServerDisk{}, nil, c.nodeErr(srv.ID, err)
	}
	vols := map[int64]int64{}
	for _, v := range du.Volumes {
		if id, err := strconv.ParseInt(v.Service, 10, 64); err == nil && (v.ControlPlane == "" || v.ControlPlane == c.install) {
			vols[id] += v.Bytes
		}
	}
	var registry int64
	if srv.ID == c.localID && c.reg != nil {
		if id, err := c.registryStorageID(ctx); err == nil && id == nil {
			registry, _ = c.reg.Stored(ctx)
		}
	}
	services, err := c.store.ListServerServices(ctx, srv.ID)
	if err != nil {
		return apitypes.ServerDisk{}, nil, err
	}
	names := make(map[string]string, len(services))
	for _, s := range services {
		names[strconv.FormatInt(s.ID, 10)] = s.ProjectName + "/" + s.EnvironmentName + "/" + s.Name
	}
	return c.diskParts(srv, du, host, registry, names), vols, nil
}

const (
	diskPartScanDB        = "vulnerability database"
	diskPartScanLeftovers = "scanner leftovers"
)

func (c *Core) diskParts(srv store.Server, du node.DiskUsage, host node.HostStats, registry int64, names map[string]string) apitypes.ServerDisk {
	out := apitypes.ServerDisk{Server: srv.Name, ReadAt: now().UTC().Truncate(time.Second)}

	sameFS := true
	if len(host.Disks) > 0 {
		out.UsedBytes, out.TotalBytes = toInt64(host.Disks[0].Used), toInt64(host.Disks[0].Total)
		sameFS = len(host.Disks) == 1
	}
	add := func(g apitypes.DiskGroup, name, detail string, bytes, reclaimable int64) {
		if bytes > 0 {
			out.Parts = append(out.Parts, apitypes.DiskPart{Group: g, Name: name, Detail: detail, Bytes: bytes, Reclaimable: reclaimable})
		}
	}

	var backups, snapshots, dockVolumes, cacheBytes, otherVolumes, scanDB, toolBytes int64
	for _, v := range du.Volumes {
		switch {
		case v.ControlPlane != "" && v.ControlPlane != c.install:
			otherVolumes += v.Bytes
		case v.Name == node.BuildCacheVolume:
			cacheBytes += v.Bytes
		case v.Role == node.VolumeScanDB:
			scanDB += v.Bytes
		case v.Role == node.VolumeAnalytics:
			add(apitypes.DiskDock, node.MemoryAnalyticsStore, "Dock Analytics' events and replays, volume "+v.Name, v.Bytes, 0)
		case v.Role == node.VolumeTraces:
			add(apitypes.DiskDock, node.MemoryTraceStore, "spans and app metrics, volume "+v.Name, v.Bytes, 0)
		case strings.HasPrefix(v.Name, restic.LocalVolumePrefix):
			backups += v.Bytes
		case strings.HasPrefix(v.Name, snapshotVolumePrefix):
			snapshots += v.Bytes
		case jobrun.ToolVolume(v.Name):
			toolBytes += v.Bytes
		case v.Service != "":
			name, ok := names[v.Service]
			if !ok {
				name = "archived or moved service"
			}
			add(apitypes.DiskApps, name, "volume "+v.Name, v.Bytes, 0)
		default:
			dockVolumes += v.Bytes
		}
	}
	add(apitypes.DiskApps, "container layers", "files containers wrote outside volumes", du.Containers, 0)

	add(apitypes.DiskImages, "running", "images containers use", du.ImagesRunning, 0)
	add(apitypes.DiskImages, "for rollbacks", "images Dock keeps for its releases", du.ImagesKept, 0)
	add(apitypes.DiskImages, "older rollbacks", "rollback images the registry has too: rolling back that far pulls them again", du.ImagesRollbacks, 0)
	add(apitypes.DiskImages, "shared layers", "layers several images use, counted once", du.ImagesShared, 0)
	add(apitypes.DiskImages, "not Dock's", "images other work on the server pulled", du.ImagesOther, 0)
	add(apitypes.DiskReclaimable, "unused images", "of archived services, out of rollback windows, and Dock's replaced images", du.ImagesReclaimable, du.ImagesReclaimable)

	leftovers, leftDetail := min(du.ScanLeftovers, scanDB), "cut-off downloads of the vulnerability database"
	if !scans.Any(srv) {
		leftovers, leftDetail = scanDB, "the vulnerability database, from when it scanned images"
	}
	add(apitypes.DiskReclaimable, diskPartScanLeftovers, leftDetail, leftovers, leftovers)
	var cacheFree int64
	if cacheBytes > 0 {
		detail := fmt.Sprintf("a prune keeps %d MB", c.cfg.Retention.BuildCacheKeepMB)
		cacheFree = max(cacheBytes-c.images.BuildCacheKeep(), 0)
		if !srv.Builder {
			cacheFree, detail = cacheBytes, "from when it built images; a prune removes it all"
		}
		add(apitypes.DiskBuild, "BuildKit cache", detail, cacheBytes, cacheFree)
	}

	if sameFS {
		add(apitypes.DiskDock, "data dir", "database, keys, build logs, tool caches", du.DataDir, 0)
		add(apitypes.DiskDock, "registry", "the image registry's storage dir", registry, 0)
	}
	add(apitypes.DiskDock, diskPartScanDB, "Grype's database for image scans; downloaded again if removed", scanDB-leftovers, 0)
	add(apitypes.DiskDock, "local backups", "restic repository on this server, not off-box", backups, 0)
	add(apitypes.DiskDock, "volume snapshots", "copies of volumes kept on this server (dock volume snapshot)", snapshots, 0)
	add(apitypes.DiskDock, "backup tool", "the restic (and rclone) binaries backups run", toolBytes, 0)
	add(apitypes.DiskDock, "other volumes", "Dock's other volumes", dockVolumes, 0)
	add(apitypes.DiskOther, "volumes not Dock's", "", du.OtherVolumes+otherVolumes, 0)

	frees := map[apitypes.PruneTarget]int64{
		apitypes.PruneImages: du.ImagesReclaimable, apitypes.PruneRollbacks: du.ImagesRollbacks,
	}
	frees[apitypes.PruneScanner], frees[apitypes.PruneCache] = leftovers, cacheFree

	if srv.Builder {
		frees[apitypes.PruneAllCache] = cacheBytes
	}
	if scans.Any(srv) {
		frees[apitypes.PruneScanDB] = scanDB
	}
	out.Prunes = []apitypes.DiskPrune{}
	for _, t := range apitypes.PruneTargets {
		if n := frees[t]; n > 0 {
			out.Prunes = append(out.Prunes, apitypes.DiskPrune{Target: t, Bytes: n, Safe: t.Safe()})
			if t.Safe() {
				out.ReclaimableBytes += n
			}
		}
	}

	var known int64
	for _, p := range out.Parts {
		known += p.Bytes
	}
	add(apitypes.DiskOther, "rest of the filesystem", "logs, the system, files Dock doesn't own", out.UsedBytes-known, 0)

	order := []apitypes.DiskGroup{apitypes.DiskApps, apitypes.DiskImages, apitypes.DiskReclaimable, apitypes.DiskBuild, apitypes.DiskDock, apitypes.DiskOther}
	sorted.StableBy(out.Parts, func(a, b apitypes.DiskPart) int {
		return cmp.Or(cmp.Compare(slices.Index(order, a.Group), slices.Index(order, b.Group)), cmp.Compare(b.Bytes, a.Bytes))
	})
	if out.Parts == nil {
		out.Parts = []apitypes.DiskPart{}
	}
	return out
}

// PruneServer frees a server's disk now: the given targets, or without
// any the safe ones. Running apps, the rollback images the registry
// doesn't have and volumes are never touched. It runs to the end even if
// the caller goes away. A prune that partly failed answers with what it
// freed and the error in the result. Refused while the server is being
// pruned. Operators only.
func (c *Core) PruneServer(ctx context.Context, a Actor, name string, targets []apitypes.PruneTarget) (apitypes.ServerPruneResult, error) {
	if err := a.requirePlatform(ServersManage, "managing servers"); err != nil {
		return apitypes.ServerPruneResult{}, err
	}
	if err := images.CheckTargets(targets); err != nil {
		return apitypes.ServerPruneResult{}, err
	}
	srv, err := c.loadServer(ctx, name)
	if err != nil {
		return apitypes.ServerPruneResult{}, err
	}
	out, err := c.images.Prune(ctx, srv, targets)
	if err != nil {
		return apitypes.ServerPruneResult{}, err
	}
	parts := make([]string, 0, len(out.Freed))
	for _, f := range out.Freed {
		parts = append(parts, fmt.Sprintf("%s %s", f.Target, humanBytes(f.Bytes)))
	}
	summary := fmt.Sprintf("pruned server %s: %s", srv.Name, strings.Join(parts, ", "))
	if out.Error != "" {
		summary += "; " + out.Error
	}
	c.audit(context.WithoutCancel(ctx), a.platform(), "server.prune", nil, nil, "server "+srv.Name, summary)
	return out, nil
}

// imagesHost is core as images.Host.
type imagesHost struct{ c *Core }

var _ images.Host = imagesHost{}

func (h imagesHost) Connected(serverID int64) node.Runtime { return h.c.connected(serverID) }
func (h imagesHost) NodeErr(serverID int64, err error) error {
	return h.c.nodeErr(serverID, err)
}
func (h imagesHost) RefreshDisk(srv store.Server) { h.c.refreshDisk(srv) }

func (h imagesHost) PruneScanner(ctx context.Context, srv store.Server, rt node.Runtime, db bool) (node.PruneResult, error) {
	return h.c.scans.Prune(ctx, srv, rt, db)
}
