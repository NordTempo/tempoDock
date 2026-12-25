package images

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/scans"
	"github.com/NordTempo/tempoDock/internal/datapanel"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/registry"
	"github.com/NordTempo/tempoDock/internal/sorted"
	"github.com/NordTempo/tempoDock/internal/store"
)

const (
	// pruneEvery is how often at most a full disk is pruned by itself.
	pruneEvery   = time.Hour
	pruneTimeout = 10 * time.Minute
)

// CheckTargets refuses a prune target that doesn't exist.
func CheckTargets(targets []apitypes.PruneTarget) error {
	for _, t := range targets {
		if !slices.Contains(apitypes.PruneTargets, t) {
			return datapanel.Errorf(apitypes.CodeValidation, "there is no prune target %q; pick from %s", t, joinTargets(apitypes.PruneTargets))
		}
	}
	return nil
}

// Prune frees a server's disk now: the given targets, or without any the
// safe ones. It runs to the end even if the caller goes away, and is
// refused while the server is being pruned. A prune that partly failed
// answers with what it freed and the error in the result.
func (s *Service) Prune(ctx context.Context, srv store.Server, targets []apitypes.PruneTarget) (apitypes.ServerPruneResult, error) {
	if !s.claim(srv.ID) {
		return apitypes.ServerPruneResult{}, datapanel.Errorf(apitypes.CodeConflict, "server %s is being pruned already; wait for it to finish", srv.Name)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), pruneTimeout)
	defer cancel()
	out, err := func() (out apitypes.ServerPruneResult, err error) {
		done := false
		defer func() { s.release(srv.ID, done) }()
		out, err = s.prune(ctx, srv, targets)
		done = err == nil
		return out, err
	}()
	s.d.Host.RefreshDisk(srv)
	if err != nil && freedBytes(out) == 0 && out.ImagesRemoved == 0 {
		return apitypes.ServerPruneResult{}, err
	}
	if err != nil {
		out.Error = err.Error()
	}
	return out, nil
}

// PruneFull prunes a server whose disk is full in the background, the safe
// targets only and at most once per pruneEvery.
func (s *Service) PruneFull(srv store.Server, now time.Time) {
	s.mu.Lock()
	due := !s.pruning[srv.ID] && now.Sub(s.pruned[srv.ID]) >= pruneEvery
	if due {
		s.pruning[srv.ID] = true
	}
	s.mu.Unlock()
	if !due {
		return
	}
	s.d.Go("pruning a full disk", func() {
		defer s.release(srv.ID, true)
		started := time.Now()
		res, err := s.prune(s.d.Ctx, srv, nil)
		if err != nil {
			s.d.Log.Warn("prune a full disk", "server", srv.Name, "err", err)
		}
		s.d.Log.Info("pruned a full disk", "server", srv.Name, "images", res.ImagesRemoved, "image_bytes", res.ImageBytes,
			"cache_bytes", res.CacheBytes, "freed", freedBytes(res), "took", time.Since(started).Round(time.Millisecond))
	})
}

// PruneArchived removes the images archived services leave on servers, in
// the background once stopped (when not nil) is done.
func (s *Service) PruneArchived(servers []int64, stopped *sync.WaitGroup) {
	if len(servers) == 0 {
		return
	}
	s.d.Go("pruning archived services' images", func() {
		if stopped != nil {
			stopped.Wait()
		}
		for _, id := range slices.Compact(slices.Sorted(slices.Values(servers))) {
			s.d.Safely("pruning an archived service's server", func() { s.pruneArchivedOn(id) })
		}
	})
}

func (s *Service) pruneArchivedOn(id int64) {
	srv, err := s.d.Store.GetServer(s.d.Ctx, id)
	if err != nil || !s.claim(id) {
		return
	}
	defer s.release(id, false)
	res, err := s.prune(s.d.Ctx, srv, []apitypes.PruneTarget{apitypes.PruneImages})
	if err != nil {
		s.d.Log.Warn("prune archived services' images", "server", srv.Name, "err", err)
	} else if res.ImagesRemoved > 0 {
		s.d.Log.Info("pruned archived services' images", "server", srv.Name, "images", res.ImagesRemoved, "bytes", res.ImageBytes)
	}
}

func (s *Service) claim(serverID int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pruning[serverID] {
		return false
	}
	s.pruning[serverID] = true
	return true
}

func (s *Service) release(serverID int64, done bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruning[serverID] = false
	if done {
		s.pruned[serverID] = time.Now()
	}
}

func joinTargets(ts []apitypes.PruneTarget) string {
	names := make([]string, len(ts))
	for i, t := range ts {
		names[i] = string(t)
	}
	return strings.Join(names, ", ")
}

func freedBytes(r apitypes.ServerPruneResult) int64 {
	var n int64
	for _, f := range r.Freed {
		n += f.Bytes
	}
	return n
}

func pruneTargets(srv store.Server, asked []apitypes.PruneTarget) []apitypes.PruneTarget {
	want := func(t apitypes.PruneTarget) bool {
		if len(asked) == 0 {
			return t.Safe()
		}
		return slices.Contains(asked, t)
	}
	wider := func(t apitypes.PruneTarget) bool {
		return t == apitypes.PruneCache && want(apitypes.PruneAllCache) || t == apitypes.PruneScanner && want(apitypes.PruneScanDB)
	}

	unused := func(t apitypes.PruneTarget) bool {
		switch t {
		case apitypes.PruneCache, apitypes.PruneAllCache:
			return !srv.Builder
		case apitypes.PruneScanner, apitypes.PruneScanDB:
			return !scans.Any(srv)
		default:
			return false
		}
	}
	var out []apitypes.PruneTarget
	for _, t := range apitypes.PruneTargets {
		switch {
		case unused(t) && (t == apitypes.PruneAllCache || t == apitypes.PruneScanDB):
		case unused(t) && wider(t):
			out = append(out, t)
		case !want(t):
		case wider(t):
		default:
			out = append(out, t)
		}
	}
	return out
}

func (s *Service) prune(ctx context.Context, srv store.Server, asked []apitypes.PruneTarget) (apitypes.ServerPruneResult, error) {
	out := apitypes.ServerPruneResult{Server: srv.Name, Freed: []apitypes.PruneFreed{}}
	rt := s.d.Host.Connected(srv.ID)
	if rt == nil {
		return out, datapanel.Errorf(apitypes.CodeServerOffline, "server %s is offline; prune it once it is back", srv.Name)
	}
	targets := pruneTargets(srv, asked)
	started := time.Now()
	var req node.PruneImagesRequest
	if slices.ContainsFunc(targets, func(t apitypes.PruneTarget) bool { return t == apitypes.PruneImages || t == apitypes.PruneRollbacks }) {
		var err error
		if req, err = s.Request(ctx, srv); err != nil {
			return out, err
		}
	}
	var errs []error
	for _, t := range targets {
		var res node.PruneResult
		var err error
		switch t {
		case apitypes.PruneImages:
			r := req
			r.Rollbacks, r.Tool = nil, ""
			if res, err = rt.PruneImages(ctx, r); err != nil {
				break
			}
			err = s.forgetLeft(ctx, srv.ID, rt, started)
		case apitypes.PruneRollbacks:
			if len(req.Rollbacks) == 0 {
				break
			}
			r := req
			r.OnlyRollbacks, r.Tool = true, ""
			res, err = rt.PruneImages(ctx, r)
		case apitypes.PruneCache:
			keep := s.BuildCacheKeep()
			if !srv.Builder {
				keep = 0
			}
			res, err = rt.PruneBuildCache(ctx, keep)
		case apitypes.PruneAllCache:
			res, err = rt.PruneBuildCache(ctx, 0)
		case apitypes.PruneScanner, apitypes.PruneScanDB:
			res, err = s.d.Host.PruneScanner(ctx, srv, rt, t == apitypes.PruneScanDB || !scans.Any(srv))
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("prune %s: %w", t, s.d.Host.NodeErr(srv.ID, err)))
		}
		out.Freed = append(out.Freed, apitypes.PruneFreed{Target: t, Removed: res.Removed, Bytes: res.ReclaimedBytes})
		switch t {
		case apitypes.PruneImages, apitypes.PruneRollbacks:
			out.ImagesRemoved += res.Removed
			out.ImageBytes += res.ReclaimedBytes
		case apitypes.PruneCache, apitypes.PruneAllCache:
			out.CacheBytes += res.ReclaimedBytes
		default:
		}
	}
	return out, errors.Join(errs...)
}

// BuildCacheKeep is how many bytes of build cache a builder keeps when it is
// pruned.
func (s *Service) BuildCacheKeep() int64 { return int64(s.d.Config.Retention.BuildCacheKeepMB) << 20 }

// Request is what a prune of srv may remove and must keep: the images of its
// releases, sorted by whether a rollback needs them.
func (s *Service) Request(ctx context.Context, srv store.Server) (node.PruneImagesRequest, error) {
	rows, err := s.d.Store.ListServerReleaseImages(ctx, srv.ID)
	if err != nil {
		return node.PruneImagesRequest{}, fmt.Errorf("list release images: %w", err)
	}
	req := node.PruneImagesRequest{Pinned: s.pinned(srv), Protect: s.d.Config.Retention.KeepImages, Tool: s.d.Config.Backup.ResticImage}
	if s.d.Registry != "" {
		req.Repos = []string{s.d.Registry + "/" + TagPrefix}
	}
	bySvc := map[int64][]store.ListServerReleaseImagesRow{}
	for _, r := range rows {
		bySvc[r.ServiceID] = append(bySvc[r.ServiceID], r)
	}
	keepN := int64(s.KeepReleases())
	keep, hard, candidates, all := map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, rels := range bySvc {
		for _, r := range rels {
			all[r.ImageID] = true
		}
		if rels[0].Archived != 0 {
			continue
		}

		sorted.By(rels, func(a, b store.ListServerReleaseImagesRow) int { return int(b.Number - a.Number) })
		var active int64 = -1
		for _, r := range rels {
			if apitypes.ReleaseStatus(r.Status) == apitypes.ReleaseActive {
				active = r.Number
				break
			}
		}
		before := false
		for _, r := range rels {
			st := apitypes.ReleaseStatus(r.Status)
			inWindow := r.Number > rels[0].Number-keepN
			switch {
			case !st.Done() || st == apitypes.ReleaseActive:
				keep[r.ImageID], hard[r.ImageID] = true, true
			case !before && st == apitypes.ReleaseSuperseded && (active < 0 || r.Number < active):
				before = true
				keep[r.ImageID], hard[r.ImageID] = true, true
			case inWindow:
				keep[r.ImageID] = true
				if s.d.Registry != "" && r.ImageDigest != "" {
					candidates[r.ImageID] = true
				} else {
					hard[r.ImageID] = true
				}
			}
		}
	}
	left, err := s.d.Store.ListLeftImages(ctx, srv.ID)
	if err != nil {
		return node.PruneImagesRequest{}, fmt.Errorf("list images left by deleted and moved environments: %w", err)
	}
	for _, id := range left {
		all[id] = true
	}
	arriving, err := s.d.Store.ListArrivingImages(ctx, srv.ID)
	if err != nil {
		return node.PruneImagesRequest{}, fmt.Errorf("list images of environments moving here: %w", err)
	}
	for _, id := range arriving {
		keep[id], hard[id] = true, true
	}
	for id := range all {
		if !keep[id] {
			req.Unneeded = append(req.Unneeded, id)
		}
	}
	for id := range keep {
		req.Keep = append(req.Keep, id)
	}
	for id := range candidates {
		if !hard[id] {
			req.Rollbacks = append(req.Rollbacks, id)
		}
	}
	slices.Sort(req.Keep)
	slices.Sort(req.Unneeded)
	slices.Sort(req.Rollbacks)
	return req, nil
}

func (s *Service) forgetLeft(ctx context.Context, serverID int64, rt node.Runtime, before time.Time) error {
	ids, err := s.d.Store.ListLeftImages(ctx, serverID)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if there, err := rt.HasImage(ctx, id); err != nil {
			return err
		} else if there {
			continue
		}
		if err := s.d.Store.ForgetLeftImage(ctx, store.ForgetLeftImageParams{ServerID: serverID, ImageID: id, Before: before.Unix()}); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) pinned(srv store.Server) []string {
	pins := []string{s.d.Config.Scan.SyftImage, s.d.Config.Scan.GrypeImage, s.d.Config.Backup.ResticImage, s.d.Config.Backup.RcloneImage, registry.Image, node.AnalyticsBaseImage}
	if srv.Local {
		pins = append(pins, s.d.Config.BuildKit.Image, s.d.Config.Ingress.CloudflaredImage)
	}
	return slices.DeleteFunc(pins, func(p string) bool { return p == "" })
}
