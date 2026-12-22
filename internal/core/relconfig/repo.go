package relconfig

import (
	"slices"
	"time"

	"github.com/NordTempo/tempoDock/internal/repoconfig"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Repo is the deploy section of dock.toml (ADR 0007). Set fields
// win over the service's DB settings.
type Repo struct {
	StartCommand              string `json:"start_command,omitempty"`
	Port                      int    `json:"port,omitempty"`
	HealthCheckPath           string `json:"health_check_path,omitempty"`
	HealthCheckTimeoutSeconds int    `json:"health_check_timeout_seconds,omitempty"`

	HealthCheckIntervalSeconds     int    `json:"health_check_interval_seconds,omitempty"`
	HealthCheckProbeTimeoutSeconds int    `json:"health_check_probe_timeout_seconds,omitempty"`
	HealthCheckRetries             int    `json:"health_check_retries,omitempty"`
	HealthCheckStartPeriodSeconds  int    `json:"health_check_start_period_seconds,omitempty"`
	PreDeployCommand               string `json:"pre_deploy_command,omitempty"`
	PreDeployTimeoutSeconds        int    `json:"pre_deploy_timeout_seconds,omitempty"`

	PreDeploySnapshot *bool `json:"pre_deploy_snapshot,omitempty"`

	SecurityHeaders *bool `json:"security_headers,omitempty"`
	// JobsFromFile says the source had a dock.toml, so Jobs are the
	// service's file jobs (ADR 0054), none removing them.
	JobsFromFile bool  `json:"jobs_from_file,omitempty"`
	Jobs         []Job `json:"jobs,omitempty"`
}

// Job is one of dock.toml's jobs (ADR 0054).
type Job struct {
	Name           string `json:"name"`
	Schedule       string `json:"schedule"`
	Timezone       string `json:"timezone,omitempty"`
	Command        string `json:"command"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty"`
	Overlap        string `json:"overlap,omitempty"`
	Concurrency    int    `json:"concurrency,omitempty"`
}

// RepoOf is rc as a release keeps it, or nil when the source had no
// dock.toml.
func RepoOf(rc *repoconfig.Config) *Repo {
	if rc == nil {
		return nil
	}
	jobs := make([]Job, 0, len(rc.Jobs))
	for _, j := range rc.Jobs {
		jobs = append(jobs, Job{
			Name: j.Name, Schedule: j.Schedule, Timezone: j.Timezone, Command: j.Command,
			TimeoutSeconds: int(j.Timeout / time.Second), Overlap: j.Overlap, Concurrency: j.Concurrency,
		})
	}
	return &Repo{
		JobsFromFile: true, Jobs: jobs,
		StartCommand: rc.Deploy.StartCommand, Port: rc.Deploy.Port, HealthCheckPath: rc.Deploy.HealthCheckPath,
		HealthCheckTimeoutSeconds:      int(rc.Deploy.HealthCheckTimeout / time.Second),
		HealthCheckIntervalSeconds:     intervalSeconds(rc.Deploy.HealthCheckInterval),
		HealthCheckProbeTimeoutSeconds: int(rc.Deploy.HealthCheckProbeTimeout / time.Second),
		HealthCheckRetries:             rc.Deploy.HealthCheckRetries,
		HealthCheckStartPeriodSeconds:  int(rc.Deploy.HealthCheckStartPeriod / time.Second),
		PreDeployCommand:               rc.Deploy.PreDeployCommand,
		PreDeployTimeoutSeconds:        int(rc.Deploy.PreDeployTimeout / time.Second),
		PreDeploySnapshot:              rc.Deploy.PreDeploySnapshot,
		SecurityHeaders:                rc.Deploy.SecurityHeaders,
	}
}

func intervalSeconds(d time.Duration) int {
	if d == repoconfig.IntervalOff {
		return LivenessOff
	}
	return int(d / time.Second)
}

// Apply puts the fields r sets over the service's settings.
func (r *Repo) Apply(s *store.Service) {
	if r == nil {
		return
	}
	if r.StartCommand != "" {
		s.StartCommand = r.StartCommand
	}
	if r.Port != 0 {
		s.Port = int64(r.Port)
	}
	if r.HealthCheckPath != "" {
		s.HealthCheckPath = r.HealthCheckPath
	}
	if r.HealthCheckTimeoutSeconds != 0 {
		s.HealthCheckTimeoutSeconds = int64(r.HealthCheckTimeoutSeconds)
	}
	if r.HealthCheckIntervalSeconds != 0 {
		s.HealthCheckIntervalSeconds = int64(r.HealthCheckIntervalSeconds)
	}
	if r.HealthCheckProbeTimeoutSeconds != 0 {
		s.HealthCheckProbeTimeoutSeconds = int64(r.HealthCheckProbeTimeoutSeconds)
	}
	if r.HealthCheckRetries != 0 {
		s.HealthCheckRetries = int64(r.HealthCheckRetries)
	}
	if r.HealthCheckStartPeriodSeconds != 0 {
		s.HealthCheckStartPeriodSeconds = int64(r.HealthCheckStartPeriodSeconds)
	}
	if r.PreDeployCommand != "" {
		s.PreDeployCommand = r.PreDeployCommand
	}
	if r.PreDeployTimeoutSeconds != 0 {
		s.PreDeployTimeoutSeconds = int64(r.PreDeployTimeoutSeconds)
	}
	if r.PreDeploySnapshot != nil {
		s.PreDeploySnapshot = *r.PreDeploySnapshot
	}
	if r.SecurityHeaders != nil {
		s.SecurityHeaders = *r.SecurityHeaders
	}
}

// Fields names the settings r sets, sorted.
func (r *Repo) Fields() []string {
	if r == nil {
		return []string{}
	}
	var out []string
	for name, set := range map[string]bool{
		"start_command": r.StartCommand != "", "port": r.Port != 0,
		"health_check_path": r.HealthCheckPath != "", "health_check_timeout_seconds": r.HealthCheckTimeoutSeconds != 0,
		"health_check_interval_seconds":      r.HealthCheckIntervalSeconds != 0,
		"health_check_probe_timeout_seconds": r.HealthCheckProbeTimeoutSeconds != 0,
		"health_check_retries":               r.HealthCheckRetries != 0,
		"health_check_start_period_seconds":  r.HealthCheckStartPeriodSeconds != 0,
		"pre_deploy_command":                 r.PreDeployCommand != "", "pre_deploy_timeout_seconds": r.PreDeployTimeoutSeconds != 0,
		"pre_deploy_snapshot": r.PreDeploySnapshot != nil,
		"security_headers":    r.SecurityHeaders != nil,
	} {
		if set {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}
