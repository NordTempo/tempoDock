package vulns

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/alerts"
	"github.com/NordTempo/tempoDock/internal/core/scans"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Alerts on new vulnerabilities (ADR 0074, phase 2). A live release
// whose image has critical vulnerabilities (or high, as the org chose)
// it didn't have gets one alert per service: warning, critical when CISA
// lists one as exploited. "Didn't have" is against the same image's
// previous match (the daily refresh found a new CVE) or, for an image new
// to the service, against the image of its release before; a service's
// first scanned image alerts nothing. No reminders: what stands is on
// the Images page. The alert resolves by itself once no vulnerability it
// names is in the live image any more (a deploy replaced it) or all are
// ignored.
//
// Everything here runs after a match, on the scanner's goroutine, or
// after an ignore or the setting changed: never on a deploy's path.

// AlertPrefix starts the key of every vulnerability alert.
const AlertPrefix = "vulns:"

// AlertKey is the key of a service's vulnerability alert.
func AlertKey(serviceID int64) string {
	return AlertPrefix + "service:" + strconv.FormatInt(serviceID, 10)
}

// Check is what a scan's alerts are checked against.
type Check int

const (
	// Recheck changes nothing new: open alerts follow ignores and the
	// setting.
	Recheck Check = iota
	// Rematched is the same image matched again: what fresh holds is new.
	Rematched
	// NewImage is an image new to its service: what its release before
	// didn't have is new.
	NewImage
)

func vulnLevel(setting string) node.Severity {
	switch apitypes.VulnAlerts(setting) {
	case apitypes.VulnAlertsOff:
		return 0
	case apitypes.VulnAlertsHigh:
		return node.SeverityHigh
	default:
		return node.SeverityCritical
	}
}

// Alert checks the alerts of the services whose live release runs scan
// (only that service when only is set) after a match: check says what
// counts as new.
func (s *Service) Alert(ctx context.Context, scan store.ImageScan, check Check, fresh map[scans.FindingKey]bool, only int64) {
	ctx = context.WithoutCancel(ctx)
	rows, err := s.d.Store.ListImageScanLiveUses(ctx, &scan.ID)
	if err != nil {
		s.d.Log.Warn("vulnerability alerts: list releases", "scan", scan.ID, "err", err)
		return
	}
	uses := make([]liveUse, 0, len(rows))
	for _, u := range rows {
		if only == 0 || u.ServiceID == only {
			uses = append(uses, liveUse{u, scan.ID})
		}
	}
	s.alertUses(ctx, uses, check, fresh)
}

type liveUse struct {
	store.ListImageScanLiveUsesRow
	scan int64
}

func (s *Service) alertUses(ctx context.Context, uses []liveUse, check Check, fresh map[scans.FindingKey]bool) {
	settings := map[int64]node.Severity{}
	ignores := map[int64]Ignores{}
	var found map[int64][]store.ListScanFindingsAtLeastRow
	for _, u := range uses {
		level, ok := settings[u.OrgID]
		if !ok {
			setting, err := s.d.Store.GetOrgVulnAlerts(ctx, u.OrgID)
			if err != nil {
				continue
			}
			level = vulnLevel(setting)
			settings[u.OrgID] = level
		}
		key := AlertKey(u.ServiceID)
		if level == 0 {
			s.d.Alerts.Resolve(ctx, key, time.Now())
			continue
		}
		if found == nil {

			var ids []int64
			for _, u := range uses {
				if !slices.Contains(ids, u.scan) {
					ids = append(ids, u.scan)
				}
			}
			rows, err := s.d.Store.ListScanFindingsAtLeast(ctx, store.ListScanFindingsAtLeastParams{ScanIds: ids, MinSeverity: int64(node.SeverityHigh)})
			if err != nil {
				s.d.Log.Warn("vulnerability alerts: read findings", "scans", ids, "err", err)
				return
			}
			found = make(map[int64][]store.ListScanFindingsAtLeastRow, len(ids))
			for _, f := range rows {
				found[f.ScanID] = append(found[f.ScanID], f)
			}
		}
		ig, ok := ignores[u.OrgID]
		if !ok {
			var err error
			if ig, err = s.Ignores(ctx, u.OrgID); err != nil {
				continue
			}
			ignores[u.OrgID] = ig
		}
		at := Use{u.ProjectID, u.ServiceID}
		var current []store.ListScanFindingsAtLeastRow
		for _, f := range found[u.scan] {
			if f.Severity >= int64(level) && !ig.Hides(f.VulnID, f.Package, at) {
				current = append(current, f)
			}
		}
		var isNew func(store.ListScanFindingsAtLeastRow) bool
		switch check {
		case Rematched:
			isNew = func(f store.ListScanFindingsAtLeastRow) bool {
				return fresh[scans.FindingKey{ID: f.VulnID, Package: f.Package}]
			}
		case NewImage:
			before, err := s.previousFindings(ctx, u.ServiceID, u.Number)
			if err != nil {
				continue
			}
			if before != nil {
				isNew = func(f store.ListScanFindingsAtLeastRow) bool {
					return !before[scans.FindingKey{ID: f.VulnID, Package: f.Package}]
				}
			}
		default:
		}
		s.raise(ctx, key, u.scan, u.ListImageScanLiveUsesRow, current, isNew)
	}
}

func (s *Service) previousFindings(ctx context.Context, serviceID, number int64) (map[scans.FindingKey]bool, error) {
	prev, err := s.d.Store.PreviousServiceScan(ctx, store.PreviousServiceScanParams{ServiceID: serviceID, Number: number})
	if store.IsNotFound(err) || err == nil && prev == nil {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rows, err := s.d.Store.ListScanFindingsAtLeast(ctx, store.ListScanFindingsAtLeastParams{ScanIds: []int64{*prev}, MinSeverity: int64(node.SeverityHigh)})
	if err != nil {
		return nil, err
	}
	out := make(map[scans.FindingKey]bool, len(rows))
	for _, f := range rows {
		out[scans.FindingKey{ID: f.VulnID, Package: f.Package}] = true
	}
	return out, nil
}

func (s *Service) raise(ctx context.Context, key string, scan int64, u store.ListImageScanLiveUsesRow, current []store.ListScanFindingsAtLeastRow, isNew func(store.ListScanFindingsAtLeastRow) bool) {
	open, isOpen := s.d.Alerts.Open(key)
	var named []string
	if isOpen {
		if t := alerts.ToAPI(open).Target; t != nil {
			named = t.Vulnerabilities
		}
	}
	var keep []store.ListScanFindingsAtLeastRow
	added := false
	seen := map[string]bool{}
	for _, f := range current {
		if seen[f.VulnID] {
			continue
		}
		switch {
		case slices.Contains(named, f.VulnID):
		case isNew != nil && isNew(f):
			added = true
		default:
			continue
		}
		seen[f.VulnID] = true
		keep = append(keep, f)
	}
	switch {
	case len(keep) == 0:

		if isOpen {
			s.d.Alerts.ResolveID(ctx, key, open.ID, time.Now())
		}
		return
	case !isOpen && !added:
		return
	}
	s.d.Alerts.Raise(ctx, Signal(scan, u, keep), time.Now())
}

// Signal is the alert about found, in the image (scan) of u's live
// release.
func Signal(scan int64, u store.ListImageScanLiveUsesRow, found []store.ListScanFindingsAtLeastRow) alerts.Signal {
	svc := u.Project + "/" + u.Environment + "/" + u.Service
	slices.SortStableFunc(found, func(x, y store.ListScanFindingsAtLeastRow) int {
		if x.Severity != y.Severity {
			return int(y.Severity - x.Severity)
		}
		return int(y.Kev - x.Kev)
	})
	ids := make([]string, len(found))
	nodes := make([]node.Finding, len(found))
	kev, crit := 0, 0
	for i, f := range found {
		ids[i] = f.VulnID
		nodes[i] = node.Finding{ID: f.VulnID, Severity: node.Severity(f.Severity), Package: f.Package, Type: f.PkgType, FixedIn: f.FixedIn}
		if f.Kev != 0 {
			kev++
		}
		if f.Severity == int64(node.SeverityCritical) {
			crit++
		}
	}
	grade := "critical"
	switch {
	case crit == 0:
		grade = "high"
	case crit < len(found):
		grade = "critical and high"
	}
	title := "New " + grade + " vulnerability in " + svc
	var msg string
	if len(found) == 1 {
		msg = fmt.Sprintf("%s in %s %s", found[0].VulnID, found[0].Package, found[0].Version)
		if kev > 0 {
			msg += ", known exploited"
		}
	} else {
		title = fmt.Sprintf("%d new %s vulnerabilities in %s", len(found), grade, svc)
		names := make([]string, 0, 2)
		for _, f := range found[:min(2, len(found))] {
			names = append(names, fmt.Sprintf("%s (%s)", f.VulnID, f.Package))
		}
		msg = strings.Join(names, ", ")
		if rest := len(found) - len(names); rest > 0 {
			msg += " and " + strconv.Itoa(rest) + " more"
		}
		if kev > 0 {
			msg += fmt.Sprintf("; %d known exploited", kev)
		}
	}

	switch fix := scans.WorstFix(nodes); {
	case fix == apitypes.FixRebuild && len(found) == 1:
		msg += ". Fixed by rebuilding."
	case fix == apitypes.FixRebuild:
		msg += ". Rebuilding fixes some."
	case fix == apitypes.FixUpgrade && len(found) == 1:
		msg += ". Fixed by upgrading the app's dependencies."
	case fix == apitypes.FixUpgrade:
		msg += ". Upgrading the app's dependencies fixes some."
	default:
		msg += ". No fix is known yet."
	}
	severity := apitypes.SeverityWarning
	if kev > 0 {
		severity = apitypes.SeverityCritical
	}
	return alerts.Signal{
		Key: AlertKey(u.ServiceID), Kind: apitypes.AlertNewVulnerability, Severity: severity, Title: title, Message: msg,
		Command: "dock vulns -p " + u.Project + " -e " + u.Environment + " -s " + u.Service,
		Target:  &apitypes.AlertTarget{Image: scan, Vulnerabilities: ids},
		Project: u.Project, Environment: u.Environment, Service: u.Service, ProjectID: u.ProjectID, ServiceID: u.ServiceID,
	}
}

// Recheck brings org's open vulnerability alerts up to its ignores and
// setting, and resolves those of services with no live release.
func (s *Service) Recheck(ctx context.Context, org int64) {
	var services []int64
	for _, a := range s.d.Alerts.Find(func(a store.Alert) bool {
		return a.Kind == string(apitypes.AlertNewVulnerability) && alerts.OrgOf(a) == org && a.ServiceID != nil
	}) {
		services = append(services, *a.ServiceID)
	}
	if len(services) == 0 {
		return
	}
	rows, err := s.d.Store.ListServicesLiveUses(ctx, services)
	if err != nil {
		s.d.Log.Warn("vulnerability alerts: list live releases", "org", org, "err", err)
		return
	}
	live := make(map[int64]bool, len(rows))
	uses := make([]liveUse, 0, len(rows))
	for _, r := range rows {
		live[r.ServiceID] = true
		if r.ImageScanID != nil {
			uses = append(uses, liveUse{store.ListImageScanLiveUsesRow{
				OrgID: r.OrgID, ProjectID: r.ProjectID, Project: r.Project, EnvironmentID: r.EnvironmentID, Environment: r.Environment,
				ServiceID: r.ServiceID, Service: r.Service, Number: r.Number, ImageRef: r.ImageRef,
			}, *r.ImageScanID})
		}
	}
	for _, id := range services {
		if !live[id] {
			s.d.Alerts.Resolve(ctx, AlertKey(id), time.Now())
		}
	}
	s.alertUses(context.WithoutCancel(ctx), uses, Recheck, nil)
}
