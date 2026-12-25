package uptime

import (
	"cmp"
	"context"
	"net/url"
	"slices"

	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/sorted"
	"github.com/NordTempo/tempoDock/internal/store"
)

// hostPaths are the paths of verified domains by hostname, the longest
// first.
type hostPaths map[string][]store.ListCheckPathsRow

func (s *Service) paths(ctx context.Context) (hostPaths, error) {
	rows, err := s.d.Store.ListCheckPaths(ctx)
	if err != nil {
		return nil, err
	}
	sorted.By(rows, func(a, b store.ListCheckPathsRow) int { return cmp.Compare(len(b.Path), len(a.Path)) })
	out := hostPaths{}
	for _, r := range rows {
		out[r.Hostname] = append(out[r.Hostname], r)
	}
	return out, nil
}

// answering is the path that takes a request for u; false when the
// domain's own service does.
func (h hostPaths) answering(u *url.URL) (store.ListCheckPathsRow, bool) {
	rows := h[u.Hostname()]
	i := slices.IndexFunc(rows, func(r store.ListCheckPathsRow) bool { return node.PathTakes(r.Path, u.Path) })
	if i < 0 {
		return store.ListCheckPathsRow{}, false
	}
	return rows[i], true
}

// on reports whether a path of host goes to a service.
func (h hostPaths) on(host string, serviceID int64) bool {
	return slices.ContainsFunc(h[host], func(r store.ListCheckPathsRow) bool { return r.ServiceID == serviceID })
}

// to are the paths that go to a service, as hostname/path.
func (h hostPaths) to(serviceID int64) []string {
	var out []string
	for host, rows := range h {
		for _, r := range rows {
			if r.ServiceID == serviceID {
				out = append(out, host+r.Path)
			}
		}
	}
	return out
}
