package vulns

import (
	"cmp"
	"strings"
	"time"
	"unicode"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/scans"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/sorted"
	"github.com/NordTempo/tempoDock/internal/store"
)

// ScanRank ranks a scan for sorting, higher worse: by critical, then
// high, then the rest; lowest when it isn't scanned.
func ScanRank(s *apitypes.ImageScan) int64 {
	if s == nil || s.State != apitypes.ScanScanned {
		return -1
	}
	return int64(s.Critical)<<40 | int64(min(s.High, 1<<20-1))<<20 | int64(min(s.Medium+s.Low+s.Other, 1<<20-1))
}

// ToImageScan is scan s as the API shows it, for the image called name.
func ToImageScan(s store.ImageScan, name string) apitypes.ImageScan {
	out := apitypes.ImageScan{
		ID: s.ID, State: apitypes.ScanState(s.State), Image: name, Built: s.LocalRef != "", Digest: strings.TrimPrefix(s.ImageKey, "local:"),
		Distro: s.Distro, Packages: int(s.Packages), Truncated: int(s.Truncated), WorstFix: apitypes.FixKind(s.WorstFix), Error: s.Error,
		Critical: int(s.Critical), High: int(s.High), Medium: int(s.Medium), Low: int(s.Low), Other: int(s.Other), Fixable: int(s.Fixable), KEV: int(s.Kev),
	}
	if strings.HasPrefix(s.ImageKey, "release:") {
		out.Digest = ""
	}
	if s.MatchedAt != nil {
		out.ScannedAt = new(time.Unix(*s.MatchedAt, 0).UTC())
	}
	if s.DbBuiltAt != nil {
		out.DatabaseBuilt = new(time.Unix(*s.DbBuiltAt, 0).UTC())
	}
	if s.BaseImage != "" {
		out.Base = &apitypes.ImageBase{Image: s.BaseImage, Digest: s.BaseDigest, Moved: s.BaseMoved != 0, Latest: s.BaseLatest, Own: s.BaseDigest == s.ImageKey}
		if s.BaseCheckedAt != nil {
			out.Base.CheckedAt = new(time.Unix(*s.BaseCheckedAt, 0).UTC())
		}
	}
	return out
}

// ToFinding is one finding as the API shows it; a negative epss is
// unknown and a zero firstSeen not shown.
func ToFinding(sev int64, id, pkg, version, typ, fixed string, kev int64, epss float64, firstSeen int64) apitypes.Finding {
	f := apitypes.Finding{
		ID: id, Severity: severityName(node.Severity(sev)), Package: pkg, Version: version, Type: typ,
		System: scans.SystemPackage(typ), FixedIn: fixed, KEV: kev != 0,
	}
	if epss >= 0 {
		f.EPSS = &epss
	}
	if firstSeen > 0 {
		f.FirstSeen = time.Unix(firstSeen, 0).UTC()
	}
	return f
}

func severityName(s node.Severity) apitypes.VulnSeverity {
	switch s {
	case node.SeverityCritical:
		return apitypes.VulnCritical
	case node.SeverityHigh:
		return apitypes.VulnHigh
	case node.SeverityMedium:
		return apitypes.VulnMedium
	case node.SeverityLow:
		return apitypes.VulnLow
	case node.SeverityNegligible:
		return apitypes.VulnNegligible
	default:
		return apitypes.VulnUnknown
	}
}

// SeverityLevel is the node severity of an API one.
func SeverityLevel(s apitypes.VulnSeverity) node.Severity {
	for l := node.SeverityCritical; l > node.SeverityUnknown; l-- {
		if severityName(l) == s {
			return l
		}
	}
	return node.SeverityUnknown
}

// FixGroups groups findings by what fixes them (rebuild, upgrade,
// nothing known), worst first, each with its packages worst first.
func FixGroups(findings []apitypes.Finding) []apitypes.FixGroup {
	groups := map[apitypes.FixKind]*apitypes.FixGroup{}
	pkgs := map[apitypes.FixKind]map[[2]string]int{}
	for _, f := range findings {
		kind := apitypes.FixNone
		switch {
		case f.FixedIn == "":
		case f.System:
			kind = apitypes.FixRebuild
		default:
			kind = apitypes.FixUpgrade
		}
		g := groups[kind]
		if g == nil {
			g = &apitypes.FixGroup{Kind: kind, Packages: []apitypes.PackageFix{}}
			groups[kind], pkgs[kind] = g, map[[2]string]int{}
		}
		addCount(&g.VulnCounts, f)
		key := [2]string{f.Package, f.Version}
		i, ok := pkgs[kind][key]
		if !ok {
			i = len(g.Packages)
			pkgs[kind][key] = i
			g.Packages = append(g.Packages, apitypes.PackageFix{Package: f.Package, Version: f.Version, Worst: f.Severity, Findings: []string{}})
		}
		p := &g.Packages[i]
		p.Findings = append(p.Findings, f.ID)
		p.KEV = p.KEV || f.KEV
		if SeverityLevel(f.Severity) > SeverityLevel(p.Worst) {
			p.Worst = f.Severity
		}
		if f.FixedIn != "" && (p.FixedIn == "" || versionLess(p.FixedIn, f.FixedIn)) {
			p.FixedIn = f.FixedIn
		}
	}
	out := make([]apitypes.FixGroup, 0, len(groups))
	for _, g := range groups {
		sorted.StableBy(g.Packages, func(x, y apitypes.PackageFix) int {
			return cmp.Or(-cmp.Compare(SeverityLevel(x.Worst), SeverityLevel(y.Worst)), -cmp.Compare(len(x.Findings), len(y.Findings)), cmp.Compare(x.Package, y.Package))
		})
		out = append(out, *g)
	}
	sorted.By(out, func(x, y apitypes.FixGroup) int {
		if (x.Kind == apitypes.FixNone) != (y.Kind == apitypes.FixNone) {
			return boolCmp(x.Kind == apitypes.FixNone)
		}
		return cmp.Or(-cmp.Compare(x.Critical, y.Critical), -cmp.Compare(x.High, y.High), -cmp.Compare(x.Medium, y.Medium), cmp.Compare(x.Kind, y.Kind))
	})
	return out
}

func boolCmp(b bool) int {
	if b {
		return 1
	}
	return -1
}

func addCount(n *apitypes.VulnCounts, f apitypes.Finding) {
	switch f.Severity {
	case apitypes.VulnCritical:
		n.Critical++
	case apitypes.VulnHigh:
		n.High++
	case apitypes.VulnMedium:
		n.Medium++
	case apitypes.VulnLow:
		n.Low++
	default:
		n.Other++
	}
	if f.FixedIn != "" {
		n.Fixable++
	}
	if f.KEV {
		n.KEV++
	}
}

func versionLess(a, b string) bool {
	for a != "" && b != "" {
		x, ra := versionPart(a)
		y, rb := versionPart(b)
		if x != y {
			xd, yd := isDigits(x), isDigits(y)
			if xd && yd {
				x, y = strings.TrimLeft(x, "0"), strings.TrimLeft(y, "0")
				if len(x) != len(y) {
					return len(x) < len(y)
				}
			}
			return x < y
		}
		a, b = ra, rb
	}
	return len(a) < len(b)
}

func versionPart(s string) (string, string) {
	digit := unicode.IsDigit(rune(s[0]))
	i := 1
	for i < len(s) && unicode.IsDigit(rune(s[i])) == digit {
		i++
	}
	return s[:i], s[i:]
}

func isDigits(s string) bool { return s != "" && unicode.IsDigit(rune(s[0])) }
