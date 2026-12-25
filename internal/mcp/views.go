package mcp

import (
	"fmt"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

type releaseView struct {
	Service     string                 `json:"service"`
	Number      int64                  `json:"number"`
	Status      apitypes.ReleaseStatus `json:"status"`
	Source      apitypes.ReleaseSource `json:"source"`
	FromRelease int64                  `json:"from_release,omitempty"`
	Image       string                 `json:"image,omitempty"`
	Error       string                 `json:"error,omitempty"`
	ErrorCode   apitypes.ErrorCode     `json:"error_code,omitempty"`
	CreatedBy   string                 `json:"created_by"`
	CreatedAt   time.Time              `json:"created_at"`
	FinishedAt  *time.Time             `json:"finished_at,omitempty"`

	Events []string `json:"events,omitempty"`

	Logs *failureLogs `json:"logs,omitempty"`
	// Diagnosis names a failed release's likely cause; the diagnose tool
	// has its evidence (ADR 0071).
	Diagnosis *apitypes.DiagnosisRef `json:"diagnosis,omitempty"`
}

type failureLogs struct {
	Container []string `json:"container,omitempty"`

	Build []string `json:"build,omitempty"`
	// Incomplete says why the container's lines aren't all here.
	Incomplete string `json:"incomplete,omitempty"`
}

func viewRelease(r apitypes.Release) releaseView {
	v := releaseView{
		Service: r.Service, Number: r.Number, Status: r.Status, Source: r.Source, FromRelease: r.FromRelease,
		Image: r.ImageRef, Error: r.Error, ErrorCode: r.ErrorCode, CreatedBy: r.CreatedBy, CreatedAt: r.CreatedAt,
		FinishedAt: r.FinishedAt, Diagnosis: r.Diagnosis,
	}
	for _, e := range r.Events {
		v.Events = append(v.Events, e.Message)
	}
	return v
}

func viewReleases(rs []apitypes.Release) []releaseView {
	out := make([]releaseView, len(rs))
	for i, r := range rs {
		out[i] = viewRelease(r)
	}
	return out
}

type releaseSummary struct {
	Number    int64                  `json:"number"`
	Status    apitypes.ReleaseStatus `json:"status"`
	Image     string                 `json:"image,omitempty"`
	Error     string                 `json:"error,omitempty"`
	ErrorCode apitypes.ErrorCode     `json:"error_code,omitempty"`
	CreatedBy string                 `json:"created_by"`
	CreatedAt time.Time              `json:"created_at"`
}

func summarize(r *apitypes.ReleaseSummary) *releaseSummary {
	if r == nil {
		return nil
	}
	return &releaseSummary{Number: r.Number, Status: r.Status, Image: r.ImageRef, Error: r.Error, ErrorCode: r.ErrorCode, CreatedBy: r.CreatedBy, CreatedAt: r.CreatedAt}
}

type overviewView struct {
	Project      string    `json:"project"`
	Environments []envView `json:"environments"`
}

type envView struct {
	Name string                   `json:"name"`
	Kind apitypes.EnvironmentKind `json:"kind"`

	Server         string                `json:"server,omitempty"`
	ServerStatus   apitypes.ServerStatus `json:"server_status"`
	PendingChanges int                   `json:"pending_changes"`
	// Locked: tokens can't change anything here; what you try becomes an
	// access request a human approves (ADR 0044).
	Locked   bool          `json:"locked,omitempty"`
	Services []serviceView `json:"services"`
}

type serviceView struct {
	Name     string                `json:"name"`
	Image    string                `json:"image,omitempty"`
	State    apitypes.ServiceState `json:"state"`
	Restarts int                   `json:"restarts,omitempty"`

	Health apitypes.HealthState `json:"health,omitempty"`

	HealthRestarts int `json:"health_restarts,omitempty"`

	OOMKilled bool `json:"oom_killed,omitempty"`
	ExitCode  int  `json:"exit_code,omitempty"`
	MemoryMB  int  `json:"memory_mb"`

	Stateful       bool                `json:"stateful,omitempty"`
	Database       apitypes.DataEngine `json:"database,omitempty"`
	PendingChanges int                 `json:"pending_changes,omitempty"`
	Active         *releaseSummary     `json:"active_release,omitempty"`
	Deploying      *releaseSummary     `json:"deploying,omitempty"`
	Latest         *releaseSummary     `json:"latest_release,omitempty"`
	Domains        []string            `json:"domains,omitempty"`
	// StaleAddress are the variables that run with an old address of a
	// service until redeploy with current.
	StaleAddress []apitypes.AddressUse `json:"stale_address,omitempty"`
	Archived     bool                  `json:"archived,omitempty"`

	PreDeployCommand string `json:"pre_deploy_command,omitempty"`

	StoppedAt *time.Time `json:"stopped_at,omitempty"`
	StoppedBy string     `json:"stopped_by,omitempty"`

	PreDeploySnapshot bool `json:"pre_deploy_snapshot,omitempty"`

	SecurityHeaders bool `json:"security_headers,omitempty"`
}

func viewService(s apitypes.Service) serviceView {
	return serviceView{
		Name: s.Name, Image: s.Image, State: s.Status.State, Restarts: s.Status.RestartCount, OOMKilled: s.Status.OOMKilled,
		Health: s.Status.Health, HealthRestarts: s.Status.HealthRestarts,
		ExitCode: s.Status.ExitCode, MemoryMB: s.EffectiveMemoryMB, Stateful: s.Stateful, Database: s.DataEngine,
		PendingChanges: s.PendingChanges, Archived: s.ArchivedAt != nil, PreDeployCommand: s.PreDeployCommand,
		StoppedAt: s.StoppedAt, StoppedBy: s.StoppedBy,
		PreDeploySnapshot: s.PreDeploySnapshot, SecurityHeaders: s.SecurityHeaders,
	}
}

func viewOverview(o apitypes.ProjectOverview) overviewView {
	out := overviewView{Project: o.Project.Name, Environments: make([]envView, 0, len(o.Environments))}
	for _, e := range o.Environments {
		ev := envView{Name: e.Environment.Name, Kind: e.Environment.Kind, Server: e.Environment.Server, ServerStatus: e.Environment.ServerStatus, PendingChanges: e.PendingChanges, Locked: e.Environment.Lock.Holds(time.Now()), Services: []serviceView{}}
		for _, s := range e.Services {
			sv := viewService(s.Service)
			sv.Active, sv.Deploying = summarize(s.ActiveRelease), summarize(s.Deploying)
			if s.LatestRelease != nil && (s.ActiveRelease == nil || s.LatestRelease.Number != s.ActiveRelease.Number) {
				sv.Latest = summarize(s.LatestRelease)
			}
			for _, d := range s.Domains {
				sv.Domains = append(sv.Domains, domainLine(d))
			}
			for _, u := range s.AddressUses {
				if u.Stale {
					sv.StaleAddress = append(sv.StaleAddress, u)
				}
			}
			ev.Services = append(ev.Services, sv)
		}
		out.Environments = append(out.Environments, ev)
	}
	return out
}

func domainLine(d apitypes.Domain) string {
	home := ""
	if d.HomeOnly() {
		home = ", only on its server's network"
	}
	if d.Status == apitypes.DomainActive {
		return d.URL + strings.Replace(home, ", ", " ", 1)
	}
	s := d.URL + " (" + string(d.Status) + home
	if d.StatusReason != "" {
		s += ": " + d.StatusReason
	}
	return s + ")"
}

func logLine(l apitypes.LogLine) string {
	var b strings.Builder
	b.WriteString(l.Time.UTC().Format(time.RFC3339))
	if l.Stream == "stderr" {
		b.WriteString(" [stderr]")
	}
	b.WriteByte(' ')
	b.WriteString(l.Text)
	return b.String()
}

type serverView struct {
	Name            string                `json:"name"`
	Status          apitypes.ServerStatus `json:"status"`
	Local           bool                  `json:"local,omitempty"`
	Version         string                `json:"version,omitempty"`
	BaseDomain      string                `json:"base_domain,omitempty"`
	Environments    int                   `json:"environments"`
	MemoryMB        int64                 `json:"memory_mb,omitempty"`
	MemoryUsedMB    int64                 `json:"memory_used_mb,omitempty"`
	RunningServices int                   `json:"running_services"`
	RunningLimitMB  int64                 `json:"running_limit_mb,omitempty"`
}

func viewServer(s apitypes.Server) serverView {
	v := serverView{
		Name: s.Name, Status: s.Status, Local: s.Local, Version: s.Version, BaseDomain: s.BaseDomain, Environments: s.Environments,
		MemoryMB: s.MemoryBytes >> 20, RunningServices: s.RunningServices, RunningLimitMB: s.RunningLimitBytes >> 20,
	}
	if s.Usage != nil {
		v.MemoryUsedMB = s.Usage.MemoryUsedBytes >> 20
	}
	return v
}

func describeRelease(r apitypes.Release) string {
	s := fmt.Sprintf("release %d of %s: %s", r.Number, r.Service, r.Status)
	if (r.Status == apitypes.ReleaseFailed || r.Status == apitypes.ReleaseCanceled) && r.Error != "" {
		s += " (" + r.Error + ")"
	}
	return s
}

func snapshotLine(s apitypes.Snapshot) string {
	line := fmt.Sprintf("%d (%s): %s", s.ID, s.Trigger, s.Status)
	switch s.Status {
	case apitypes.SnapshotReady:
		line += fmt.Sprintf(", %.1f MB, paused %s", float64(s.SizeBytes)/(1<<20), time.Duration(s.PausedMS)*time.Millisecond)
	case apitypes.SnapshotFailed:
		line += " (" + s.Error + ")"
	default:
	}
	return line
}
