// Package images is the images Dock builds and pulls, on every server (ADR
// 0014 section 4, ADR 0035): their names, which registries servers may pull
// from, and removing the ones nothing needs.
//
// Source builds run on builder servers. With the registry, every build is
// pushed to it as <host>/dock/p<project>_e<env>_s<service>:<release>, the
// release records the manifest digest, and any other server pulls
// <host>/<repo>@<digest>. Without a registry images stay where they were
// built. Only images Dock made are ever removed by name.
package images

import (
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/config"
	"github.com/NordTempo/tempoDock/internal/core/scope"
	"github.com/NordTempo/tempoDock/internal/egress"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Host is what images need from the rest of the daemon.
type Host interface {
	// Connected is a server's runtime, or nil while it is offline.
	Connected(serverID int64) node.Runtime
	// NodeErr puts a call that failed because its server went offline in
	// words.
	NodeErr(serverID int64, err error) error
	// PruneScanner removes the image scanner's leftovers on a server, with
	// its vulnerability database when db is set.
	PruneScanner(ctx context.Context, srv store.Server, rt node.Runtime, db bool) (node.PruneResult, error)
	// RefreshDisk reads a server's disk again, in the background.
	RefreshDisk(srv store.Server)
}

// Deps is what New needs.
type Deps struct {
	Store *store.Store
	Log   *slog.Logger
	Host  Host
	// Config names the images Dock itself runs, which prunes keep, how
	// many releases can be rolled back to, and [retention]'s limits.
	Config *config.Config
	// Registry is the platform registry's host, or "" without one.
	Registry string
	// Pulls is where servers may pull from, and LookupIP how a registry's
	// name is looked up to check it.
	Pulls    *egress.Guard
	LookupIP func(ctx context.Context, host string) ([]netip.Addr, error)
	// Ctx ends when the daemon stops; Go starts a goroutine it waits for,
	// and Safely runs fn and recovers a panic in it.
	Ctx    context.Context
	Go     func(what string, fn func())
	Safely func(what string, fn func())
}

// Service is the images. New makes one.
type Service struct {
	d Deps

	mu      sync.Mutex
	pruned  map[int64]time.Time
	pruning map[int64]bool
}

// New returns d's images.
func New(d Deps) *Service {
	return &Service{d: d, pruned: map[int64]time.Time{}, pruning: map[int64]bool{}}
}

// KeepReleases is how many releases of a service can be rolled back to.
func (s *Service) KeepReleases() int { return max(s.d.Config.Defaults.KeepReleases, 1) }

// sweep is how many releases past the rollback window RemoveOld looks at.
const sweep = 3

// RemoveOld removes a service's images past its rollback window from its
// server and the builder that made them. Call it after a deploy.
func (s *Service) RemoveOld(ctx context.Context, ss scope.Service) {
	keep := s.KeepReleases()
	rows, err := s.d.Store.ListReleases(ctx, store.ListReleasesParams{ServiceID: ss.Svc.ID, Limit: int64(keep + sweep)})
	if err != nil || len(rows) <= keep {
		return
	}
	keptRef, keptID := map[string]bool{}, map[string]bool{}
	for i, r := range rows {
		if i < keep || !apitypes.ReleaseStatus(r.Status).Done() || r.Status == string(apitypes.ReleaseActive) {
			for _, ref := range s.names(r) {
				keptRef[ref] = true
			}
			keptID[r.ImageID] = true
		}
	}
	type removal struct {
		server int64
		ref    string
	}
	seen := map[removal]bool{}
	var todo []removal
	add := func(server int64, ref string) {
		if rm := (removal{server, ref}); s.Own(ctx, ss.Project.ID, ref) && !keptRef[ref] && !seen[rm] {
			seen[rm] = true
			todo = append(todo, rm)
		}
	}
	for _, r := range rows[keep:] {
		if keptRef[r.ImageRef] || (r.ImageID != "" && keptID[r.ImageID]) {
			continue
		}
		for _, ref := range s.names(r) {
			add(ss.Env.ServerID, ref)
		}
		if b := r.BuiltOnServerID; b != nil && *b != ss.Env.ServerID {
			add(*b, r.ImageRef)
		}
	}
	for _, rm := range todo {
		rt := s.d.Host.Connected(rm.server)
		if rt == nil {
			continue
		}
		if err := rt.RemoveImage(ctx, rm.ref); err != nil && !errors.Is(err, node.ErrNotFound) {
			s.d.Log.Debug("remove old image", "image", rm.ref, "err", err)
		}
	}
}
