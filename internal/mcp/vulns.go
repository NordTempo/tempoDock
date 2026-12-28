package mcp

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core"
	"github.com/NordTempo/tempoDock/internal/core/vulns"
	"github.com/NordTempo/tempoDock/internal/mcpkit"
)

// Image vulnerability scanning (ADR 0074), for agents: read only, with
// read permission. Ignoring a finding is for people and the CLI.

func (h *handler) addVulnTools(s *mcpkit.Server[core.Actor]) {
	mcpkit.AddTool(s, "list_vulnerabilities", "List vulnerabilities in live images",
		"Vulnerabilities in live images and the version that fixes each: across the organization, a project or an environment, or one service's image grouped by fix.",
		mcpkit.ReadOnly, func(ctx context.Context, c *call, in struct {
			EnvInput
			Service        string `json:"service,omitempty" doc:"Default: every service there."`
			ProductionOnly bool   `json:"production_only,omitempty"`
			MinSeverity    string `json:"min_severity,omitempty" enum:"critical,high,medium,low,negligible,unknown" doc:"Default high."`
			FixableOnly    bool   `json:"fixable_only,omitempty"`
		}) (mcpkit.Reply, error) {
			minSeverity := apitypes.VulnSeverity(in.MinSeverity)
			if minSeverity == "" {
				minSeverity = apitypes.VulnHigh
			}
			if in.Service != "" {
				if in.ProductionOnly && in.Environment == "" && c.Actor.EnvironmentName == "" {

					e, err := h.productionEnv(ctx, c, in.ProjectInput)
					if err != nil {
						return mcpkit.Reply{}, err
					}
					in.Environment = e
				}
				ref, err := serviceOf(c, ServiceInput{EnvInput: in.EnvInput, Service: in.Service})
				if err != nil {
					return mcpkit.Reply{}, err
				}
				d, err := h.core.ServiceVulnerabilities(ctx, c.Actor, ref, 0)
				if err != nil {
					return mcpkit.Reply{}, err
				}
				sum := serviceVulnSummary(in.Service, d)
				sum += filterVulns(&d, minSeverity, in.FixableOnly)
				return mcpkit.Reply{Summary: sum, Data: d}, nil
			}
			filter := core.FindingsFilter{Project: in.Project, Environment: in.Environment, Production: in.ProductionOnly, MinSeverity: minSeverity}
			if in.Environment != "" {
				e, err := envOf(c, in.EnvInput)
				if err != nil {
					return mcpkit.Reply{}, err
				}
				filter.Project = e.Project
			}
			r, err := h.core.OrgFindings(ctx, c.Actor, filter)
			if err != nil {
				return mcpkit.Reply{}, err
			}
			if in.FixableOnly {
				kept := r.Findings[:0]
				for _, f := range r.Findings {
					if f.FixedIn != "" {
						kept = append(kept, f)
					}
				}
				r.Findings = kept
			}
			return mcpkit.Reply{Summary: orgVulnSummary(r, filter), Data: r}, nil
		})
}

func (h *handler) productionEnv(ctx context.Context, c *call, in ProjectInput) (string, error) {
	p, err := projectOf(c, in)
	if err != nil {
		return "", err
	}
	envs, err := h.core.ListEnvironments(ctx, c.Actor, p)
	if err != nil {
		return "", err
	}
	var prod []string
	for _, e := range envs {
		if e.Kind == apitypes.KindProduction {
			prod = append(prod, e.Name)
		}
	}
	if len(prod) != 1 {
		return "", mcpkit.Invalid("pass environment: %s has %d production environments (%s)", p, len(prod), strings.Join(prod, ", "))
	}
	return prod[0], nil
}

func serviceVulnSummary(service string, d apitypes.ImageDetail) string {
	sc := d.Scan
	if sc.State != apitypes.ScanScanned {
		return fmt.Sprintf("%s's live image (%s) is %s. %s", service, sc.Image, sc.State, sc.Error)
	}
	n := sc.VulnCounts
	sum := fmt.Sprintf("%s's live image (%s, %s) has %d critical, %d high, %d medium and %d low vulnerabilities; %d fixable.",
		service, sc.Image, sc.Distro, n.Critical, n.High, n.Medium, n.Low, n.Fixable)
	for _, g := range d.Fixes {
		if g.Kind == apitypes.FixNone || len(g.Packages) == 0 {
			continue
		}
		top := make([]string, 0, 3)
		for _, p := range g.Packages[:min(3, len(g.Packages))] {
			top = append(top, fmt.Sprintf("%s %s to %s (%s)", p.Package, p.Version, p.FixedIn, p.Worst))
		}
		how := "rebuild on a newer base image, or upgrade them in the Dockerfile"
		if g.Kind == apitypes.FixUpgrade {
			how = "upgrade the app's dependencies"
		}
		sum += fmt.Sprintf(" To fix %s, %s: %s.", fixCounts(g.VulnCounts), how, strings.Join(top, ", "))
	}
	return sum
}

// filterVulns drops the findings and packages of d outside the filters and
// returns a sentence for the summary when any were dropped. Severity low
// keeps every severity. A package that stays keeps all its findings and
// the version that fixes them all, and a group its full counts.
func filterVulns(d *apitypes.ImageDetail, minSeverity apitypes.VulnSeverity, fixableOnly bool) string {
	below := func(s apitypes.VulnSeverity) bool {
		return minSeverity != apitypes.VulnLow && vulns.SeverityLevel(s) < vulns.SeverityLevel(minSeverity)
	}
	total := len(d.Findings)
	d.Findings = slices.DeleteFunc(d.Findings, func(f apitypes.Finding) bool {
		return below(f.Severity) || fixableOnly && f.FixedIn == ""
	})
	d.Fixes = slices.DeleteFunc(d.Fixes, func(g apitypes.FixGroup) bool { return fixableOnly && g.Kind == apitypes.FixNone })
	for i, g := range d.Fixes {
		d.Fixes[i].Packages = slices.DeleteFunc(g.Packages, func(p apitypes.PackageFix) bool { return below(p.Worst) })
	}
	if len(d.Findings) == total {
		return ""
	}
	return fmt.Sprintf(" The data lists %d of %d findings (min_severity %s, fixable_only %t); min_severity low without fixable_only lists them all.",
		len(d.Findings), total, minSeverity, fixableOnly)
}

func fixCounts(n apitypes.VulnCounts) string {
	var parts []string
	if n.Critical > 0 {
		parts = append(parts, fmt.Sprintf("%d critical", n.Critical))
	}
	if n.High > 0 {
		parts = append(parts, fmt.Sprintf("%d high", n.High))
	}
	if len(parts) == 0 {
		return fmt.Sprintf("%d medium or low", n.Medium+n.Low+n.Other)
	}
	return strings.Join(parts, " and ")
}

func orgVulnSummary(r apitypes.OrgFindings, f core.FindingsFilter) string {
	where := "live releases"
	if f.Production {
		where = "production"
	}
	switch {
	case f.Environment != "":
		where += " of " + f.Project + "/" + f.Environment
	case f.Project != "":
		where += " of " + f.Project
	}
	more := ""
	if r.Truncated {
		more = " There are more findings than Dock looks at here: pass service or production_only to see the rest."
	}
	if len(r.Findings) == 0 {
		sum := "No findings at that severity in " + where + "."
		if r.Truncated {
			sum = "None of the worst findings in " + where + " match." + more
		}
		if len(r.Unscanned) > 0 {
			sum += fmt.Sprintf(" %d services are not scanned yet.", len(r.Unscanned))
		}
		return sum
	}
	type key struct{ id, pkg string }
	seen := map[key][]string{}
	var order []key
	for _, f := range r.Findings {
		k := key{f.ID, f.Package}
		if _, ok := seen[k]; !ok {
			order = append(order, k)
		}
		seen[k] = append(seen[k], f.Project+"/"+f.Environment+"/"+f.Service)
	}
	top := make([]string, 0, 5)
	byKey := map[key]apitypes.OrgFinding{}
	for _, f := range r.Findings {
		if _, ok := byKey[key{f.ID, f.Package}]; !ok {
			byKey[key{f.ID, f.Package}] = f
		}
	}
	for _, k := range order[:min(5, len(order))] {
		f := byKey[k]
		fix := "no fix yet"
		if f.FixedIn != "" {
			fix = "fixed in " + f.FixedIn
		}
		kev := ""
		if f.KEV {
			kev = ", known exploited"
		}
		top = append(top, fmt.Sprintf("%s %s%s: %s %s in %s; %s", f.ID, f.Severity, kev, f.Package, f.Version, strings.Join(seen[k], ", "), fix))
	}
	count := fmt.Sprint(len(order))
	if r.Truncated {
		count = "At least " + count
	}
	sum := fmt.Sprintf("%s distinct vulnerabilities in %s. %s.%s", count, where, strings.Join(top, ". "), more)
	if len(r.Unscanned) > 0 {
		sum += fmt.Sprintf(" Not scanned yet: %s.", strings.Join(r.Unscanned[:min(3, len(r.Unscanned))], "; "))
	}
	return sum
}
