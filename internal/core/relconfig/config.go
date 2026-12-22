// Package relconfig is what a release runs with: its environment,
// command, limits, volumes and health checks, and the deploy section of
// its dock.toml. Plain types and rules; core resolves, seals and opens
// them.
package relconfig

import (
	"cmp"
	"strconv"
	"time"

	"github.com/NordTempo/tempoDock/internal/node"
)

// Config is what a release runs with, resolved when it was made and kept
// sealed in its row: a restart or a rollback runs the same. Its JSON is
// what old rows hold, so a field keeps its name.
type Config struct {
	Env map[string]string `json:"env"`
	Cmd string            `json:"cmd,omitempty"`

	Port               int    `json:"port"`
	Published          bool   `json:"published"`
	HealthCheckPath    string `json:"health_check_path,omitempty"`
	HealthCheckTimeout int    `json:"health_check_timeout_seconds"`
	// The ongoing health check (ADR 0043), resolved: seconds, and an
	// interval of -1 for off. Configs sealed before it have zeros, which
	// Liveness reads as the defaults.
	HealthCheckInterval     int `json:"health_check_interval_seconds,omitempty"`
	HealthCheckProbeTimeout int `json:"health_check_probe_timeout_seconds,omitempty"`
	HealthCheckRetries      int `json:"health_check_retries,omitempty"`
	HealthCheckStartPeriod  int `json:"health_check_start_period_seconds,omitempty"`
	MemoryMB                int `json:"memory_mb"`

	HealthPort int `json:"health_port,omitempty"`

	HealthKind node.HealthKind `json:"health_kind,omitempty"`
	CPUs       float64         `json:"cpus"`
	Mounts     []Mount         `json:"mounts"`
	Aliases    []string        `json:"aliases"`
	// PreDeploy is the pre-deploy command (ADR 0045), run before the
	// release starts; PreDeployTimeout bounds it in seconds.
	PreDeploy        string `json:"pre_deploy,omitempty"`
	PreDeployTimeout int    `json:"pre_deploy_timeout_seconds,omitempty"`
	// PreDeploySnapshot snapshots the environment's stateful services
	// before the pre-deploy command (ADR 0047).
	PreDeploySnapshot bool `json:"pre_deploy_snapshot,omitempty"`
	// SecurityHeaders has the proxy add security headers to the
	// release's responses (ADR 0107); the release row has a copy for
	// routing (ListRoutableDomains).
	SecurityHeaders bool `json:"security_headers,omitempty"`

	Repo *Repo `json:"repo,omitempty"`
}

// Mount is one volume in the release's container.
type Mount struct {
	Volume     string `json:"volume"`
	DockerName string `json:"docker_name"`
	Path       string `json:"path"`
}

// The ongoing health check's defaults and bounds (ADR 0043), in seconds
// (retries in probes). A service setting of 0 means the default; an
// interval of -1 (LivenessOff) turns the check off. The start period's
// default is the deploy's health check timeout.
const (
	DefaultLivenessInterval = 30
	DefaultProbeTimeout     = 5
	DefaultLivenessRetries  = 3
	LivenessOff             = -1
	MaxLivenessSeconds      = 3600
	MaxProbeTimeoutSeconds  = 300
	MaxLivenessRetries      = 100
)

// HealthCheck is the check a release's new container must pass before it
// gets traffic: a deploy's, and a moved environment's (ADR 0053). grace is
// how long the container gets before a probe counts.
func (cfg Config) HealthCheck(grace time.Duration) node.HealthCheck {
	hc := node.HealthCheck{
		Path:     cfg.HealthCheckPath,
		Timeout:  time.Duration(cfg.HealthCheckTimeout) * time.Second,
		Interval: time.Second,
		Grace:    min(grace, time.Duration(cfg.HealthCheckTimeout)*time.Second),
	}
	if !cfg.Published {
		hc.Port, hc.Kind = cfg.HealthPort, cfg.HealthKind
	}
	return hc
}

// HealthWhat says in words what hc checks, for a failed deploy's error.
func (cfg Config) HealthWhat(hc node.HealthCheck) string {
	switch {
	case hc.Path != "":
		return "HTTP check on " + hc.Path
	case hc.Port != 0 && hc.Kind == node.HealthPostgres:
		return "PostgreSQL must accept connections on port " + strconv.Itoa(hc.Port) + " in the environment network"
	case hc.Port != 0:
		return "TCP check on port " + strconv.Itoa(hc.Port) + " in the environment network"
	case !cfg.Published:
		return "container must stay running"
	}
	return "TCP check on port " + strconv.Itoa(cfg.Port)
}

// livenessStartInterval is how often the ongoing check probes during its
// start period, so a healthy start is seen quickly (ADR 0043).
const livenessStartInterval = 2 * time.Second

// Liveness is the ongoing check of a release's container (ADR 0043), or
// nil when it has none: turned off, or no port to ask.
func (cfg Config) Liveness() *node.LivenessCheck {
	if cfg.HealthCheckInterval == LivenessOff {
		return nil
	}
	lc := node.LivenessCheck{
		Interval:    time.Duration(cmp.Or(cfg.HealthCheckInterval, DefaultLivenessInterval)) * time.Second,
		Timeout:     time.Duration(cmp.Or(cfg.HealthCheckProbeTimeout, DefaultProbeTimeout)) * time.Second,
		Retries:     cmp.Or(cfg.HealthCheckRetries, DefaultLivenessRetries),
		StartPeriod: time.Duration(cmp.Or(cfg.HealthCheckStartPeriod, cfg.HealthCheckTimeout)) * time.Second,
	}
	lc.StartInterval = min(livenessStartInterval, lc.Interval)
	switch {
	case cfg.Published:
		lc.Port, lc.Path = cfg.Port, cfg.HealthCheckPath
	case cfg.HealthPort != 0:

		lc.Port = cfg.HealthPort
	default:
		return nil
	}
	return &lc
}
