package vulns

import (
	"context"
	"slices"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/scans"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

const (
	// IgnoreDays is how long an ignore holds unless it says.
	IgnoreDays = 90

	// KeepExpired is how long an expired ignore stays listed.
	KeepExpired = 30 * 24 * time.Hour
)

// Ignores is an org's ignores in force, from Service.Ignores.
type Ignores []store.VulnIgnore

// Use is where an image runs: a service of a project. An ignore covers
// it when it is the org's, the project's or the service's.
type Use struct{ Project, Service int64 }

// Ignores is org's ignores in force now.
func (s *Service) Ignores(ctx context.Context, org int64) (Ignores, error) {
	return s.d.Store.ListActiveVulnIgnores(ctx, store.ListActiveVulnIgnoresParams{OrgID: org, Now: new(now().Unix())})
}

// Covers reports whether ignore g hides vuln in pkg where u runs.
func Covers(g store.VulnIgnore, vuln, pkg string, u Use) bool {
	return g.VulnID == vuln && (g.Package == "" || g.Package == pkg) &&
		(g.ProjectID == 0 || g.ProjectID == u.Project) && (g.ServiceID == 0 || g.ServiceID == u.Service)
}

// Hides reports whether one of the ignores hides vuln in pkg where u
// runs.
func (s Ignores) Hides(vuln, pkg string, u Use) bool {
	return slices.ContainsFunc(s, func(g store.VulnIgnore) bool { return Covers(g, vuln, pkg, u) })
}

// Hidden reports whether the ignores hide vuln in pkg everywhere the
// image runs (uses); never for an image that runs nowhere.
func (s Ignores) Hidden(vuln, pkg string, uses []Use) bool {
	if len(s) == 0 || len(uses) == 0 {
		return false
	}
	for _, u := range uses {
		if !s.Hides(vuln, pkg, u) {
			return false
		}
	}
	return true
}

func (s Ignores) vulnIDs() []string {
	out := make([]string, 0, len(s))
	for _, g := range s {
		if !slices.Contains(out, g.VulnID) {
			out = append(out, g.VulnID)
		}
	}
	return out
}

// Net is a scan to net of ignores, and where its image runs.
type Net struct {
	Scan *store.ImageScan
	Uses []Use
}

// Net takes what ig hides where each item's image runs out of its scan's
// counts and worst fix, in place: two reads at most, none without
// ignores.
func (s *Service) Net(ctx context.Context, ig Ignores, items []Net) error {
	if len(ig) == 0 {
		return nil
	}
	var ids []int64
	for _, it := range items {
		if it.Scan.MatchedAt != nil && !slices.Contains(ids, it.Scan.ID) {
			ids = append(ids, it.Scan.ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	rows, err := s.d.Store.ListScanFindingsOf(ctx, store.ListScanFindingsOfParams{ScanIds: ids, VulnIds: ig.vulnIDs()})
	if err != nil {
		return err
	}
	byScan := map[int64][]store.ListScanFindingsOfRow{}
	for _, r := range rows {
		byScan[r.ScanID] = append(byScan[r.ScanID], r)
	}

	var again []int
	for i, it := range items {
		before := worstLevel(*it.Scan)
		var fixHidden [node.SeverityCritical + 1]bool
		for _, f := range byScan[it.Scan.ID] {
			if !ig.Hidden(f.VulnID, f.Package, it.Uses) {
				continue
			}
			Uncount(it.Scan, f.Severity, f.FixedIn != "", f.Kev != 0)
			if f.FixedIn != "" {
				fixHidden[node.Severity(f.Severity)] = true
			}
		}
		switch after := worstLevel(*it.Scan); {
		case after == 0:
			it.Scan.WorstFix = ""
		case after != before || fixHidden[after]:
			again = append(again, i)
		}
	}
	if len(again) == 0 {
		return nil
	}
	ids = ids[:0]
	for _, i := range again {
		if !slices.Contains(ids, items[i].Scan.ID) {
			ids = append(ids, items[i].Scan.ID)
		}
	}
	fixes, err := s.d.Store.ListScanFixesAtLeast(ctx, store.ListScanFixesAtLeastParams{ScanIds: ids, MinSeverity: int64(node.SeverityHigh)})
	if err != nil {
		return err
	}
	for _, i := range again {
		it := items[i]
		level, fix := int64(worstLevel(*it.Scan)), apitypes.FixNone
		for _, f := range fixes {
			if f.ScanID != it.Scan.ID || f.Severity != level || ig.Hidden(f.VulnID, f.Package, it.Uses) {
				continue
			}
			if scans.SystemPackage(f.PkgType) {
				fix = apitypes.FixRebuild
				break
			}
			fix = apitypes.FixUpgrade
		}
		it.Scan.WorstFix = string(fix)
	}
	return nil
}

func worstLevel(s store.ImageScan) node.Severity {
	switch {
	case s.Critical > 0:
		return node.SeverityCritical
	case s.High > 0:
		return node.SeverityHigh
	}
	return 0
}

// Uncount takes one finding of severity out of a scan's counts.
func Uncount(s *store.ImageScan, severity int64, fixable, kev bool) {
	switch node.Severity(severity) {
	case node.SeverityCritical:
		s.Critical--
	case node.SeverityHigh:
		s.High--
	case node.SeverityMedium:
		s.Medium--
	case node.SeverityLow:
		s.Low--
	default:
		s.Other--
	}
	if fixable {
		s.Fixable--
	}
	if kev {
		s.Kev--
	}
}

// NetOne is scan netted of org's ignores where u runs; on an error it
// logs and returns scan as it is.
func (s *Service) NetOne(ctx context.Context, org int64, scan store.ImageScan, u Use) store.ImageScan {
	ig, err := s.Ignores(ctx, org)
	if err == nil {
		err = s.Net(ctx, ig, []Net{{Scan: &scan, Uses: []Use{u}}})
	}
	if err != nil {
		s.d.Log.Warn("apply vulnerability ignores", "scan", scan.ID, "err", err)
	}
	return scan
}

// Prune deletes the ignores expired longer than KeepExpired ago and
// returns how many.
func (s *Service) Prune(ctx context.Context) (int64, error) {
	return s.d.Store.PruneVulnIgnores(ctx, new(now().Add(-KeepExpired).Unix()))
}

// ToAPI is ignore g as the API shows it, in the named project,
// environment and service.
func ToAPI(g store.VulnIgnore, project, env, service string) apitypes.VulnIgnore {
	out := apitypes.VulnIgnore{
		ID: g.ID, Vulnerability: g.VulnID, Package: g.Package, Scope: apitypes.IgnoreOrg, Reason: g.Reason, By: g.CreatedBy,
		Created: time.Unix(g.CreatedAt, 0).UTC(),
	}
	switch {
	case g.ServiceID != 0:
		out.Scope, out.Project, out.Environment, out.Service = apitypes.IgnoreService, project, env, service
	case g.ProjectID != 0:
		out.Scope, out.Project = apitypes.IgnoreProject, project
	}
	if g.ExpiresAt != nil {
		at := time.Unix(*g.ExpiresAt, 0).UTC()
		out.Expires, out.Expired = &at, !at.After(now())
	}
	return out
}

// RowToAPI is a listed ignore as the API shows it.
func RowToAPI(r store.ListVulnIgnoresRow) apitypes.VulnIgnore {
	return ToAPI(store.VulnIgnore{
		ID: r.ID, OrgID: r.OrgID, ProjectID: r.ProjectID, ServiceID: r.ServiceID, VulnID: r.VulnID, Package: r.Package,
		Reason: r.Reason, ExpiresAt: r.ExpiresAt, CreatedBy: r.CreatedBy, CreatedAt: r.CreatedAt,
	}, r.Project, r.Environment, r.Service)
}
