package scans

import (
	"context"
	"iter"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/store"
)

func (s *Service) builders(ctx context.Context) (out []store.Server, prod, nonProd bool) {
	servers, err := s.d.Store.ListServers(ctx)
	if err != nil {
		s.d.Log.Error("list servers for scans", "err", err)
		return nil, false, false
	}
	return s.Scanners(servers)
}

// Scanners are the builders among servers that may scan now: online,
// with room on their disk. prod and nonProd say whether one of them
// scans each kind's images.
func (s *Service) Scanners(servers []store.Server) (out []store.Server, prod, nonProd bool) {
	for srv := range s.online(servers) {
		out = append(out, srv)
		prod, nonProd = prod || srv.ScansProduction, nonProd || srv.ScansNonProduction
	}
	return out, prod, nonProd
}

// Kinds says whether a builder among servers that may scan now scans
// each kind's images: Scanners without the list.
func (s *Service) Kinds(servers []store.Server) (prod, nonProd bool) {
	for srv := range s.online(servers) {
		prod, nonProd = prod || srv.ScansProduction, nonProd || srv.ScansNonProduction
	}
	return prod, nonProd
}

func (s *Service) online(servers []store.Server) iter.Seq[store.Server] {
	return func(yield func(store.Server) bool) {
		for srv := range s.Roles(servers) {
			if s.d.Host.Runtime(srv.ID) == nil || s.d.Host.DiskFull(srv.ID) {
				continue
			}
			if !yield(srv) {
				return
			}
		}
	}
}

// Roles yields the builders among servers that scan some kind's
// images, online or not, each with the scans flags it acts on: what an
// operator set apart from what it builds (ADR 0074 amendment
// 2026-11-27). With the registry, the control plane scans a kind only
// while no other server scans it, online or not: a scan can wait, and
// every scanner keeps a database of gigabytes. Without it images stay
// where they were built, so the control plane scans its own.
func (s *Service) Roles(servers []store.Server) iter.Seq[store.Server] {
	return func(yield func(store.Server) bool) {
		var remoteProd, remoteNonProd bool
		for _, srv := range servers {
			if !srv.Local && s.d.Host.CanBuild(srv) && s.d.Host.Registry() {
				remoteProd = remoteProd || srv.ScansProduction
				remoteNonProd = remoteNonProd || srv.ScansNonProduction
			}
		}
		for _, srv := range servers {
			if !s.d.Host.CanBuild(srv) {
				continue
			}
			if srv.Local {
				srv.ScansProduction = srv.ScansProduction && !remoteProd
				srv.ScansNonProduction = srv.ScansNonProduction && !remoteNonProd
			}
			if Any(srv) && !yield(srv) {
				return
			}
		}
	}
}

// Any says whether a server scans images of some kind.
func Any(s store.Server) bool {
	return s.Builder && (s.ScansProduction || s.ScansNonProduction)
}

// Where is the builder row's image scans on: the one that built it when
// it scans the image's kind, else, for an image it can pull, any that
// does.
func Where(row store.ImageScan, builders []store.Server) (store.Server, bool) {
	kind := kindOf(row)
	for _, s := range builders {
		if row.BuiltOnServerID != nil && s.ID == *row.BuiltOnServerID && scansKind(s, kind) {
			return s, true
		}
	}
	if row.PullRef == "" {
		return store.Server{}, false
	}
	for _, s := range builders {
		if scansKind(s, kind) {
			return s, true
		}
	}
	return store.Server{}, false
}

func kindOf(row store.ImageScan) apitypes.EnvironmentKind {
	if row.Production != 0 {
		return apitypes.KindProduction
	}
	return apitypes.KindNonProduction
}

func scansKind(s store.Server, kind apitypes.EnvironmentKind) bool {
	if kind == apitypes.KindProduction {
		return s.ScansProduction
	}
	return s.ScansNonProduction
}
