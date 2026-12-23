package apitypes

import "time"

// ServerUsage is one resource sample of a server.
type ServerUsage struct {
	Time time.Time `json:"time"`
	// CPUPercent is the use of all cores together: 100 means every core
	// is busy.
	CPUPercent       float64 `json:"cpu_percent"`
	CPUs             int     `json:"cpus"`
	MemoryUsedBytes  int64   `json:"memory_used_bytes" doc:"Total minus available, as free(1) shows"`
	MemoryTotalBytes int64   `json:"memory_total_bytes"`
	Load1            float64 `json:"load1"`
	// DiskUsedBytes and DiskTotalBytes are the filesystem holding Docker's
	// data root (images, volumes, container logs): the one that fills up.
	// History's disk_used_bytes is the same number.
	DiskUsedBytes  int64 `json:"disk_used_bytes"`
	DiskTotalBytes int64 `json:"disk_total_bytes"`
	// Disks are the filesystems dock uses: Docker's data root first, then
	// dock's data dir when it is on another filesystem.
	Disks []DiskUsage `json:"disks"`
	// MemoryParts say where memory_used_bytes goes; empty when the server
	// can't tell (no cgroup v2).
	MemoryParts []MemoryPart `json:"memory_parts,omitempty" doc:"Where the used memory goes, the biggest first"`
}

// MemoryGroup sorts what uses a server's memory.
type MemoryGroup string

// Memory groups.
const (
	MemoryApps     MemoryGroup = "apps"
	MemoryPlatform MemoryGroup = "platform"
	MemoryKernel   MemoryGroup = "kernel"
	MemorySystem   MemoryGroup = "system"
)

// MemoryPart is one user of a server's memory. For processes it is the
// memory they hold that can't be reclaimed (anonymous and shmem, no page
// cache), so an app's part is smaller than its usage, which counts
// active page cache like docker stats does.
type MemoryPart struct {
	// ID names the part within its group, the same in every reading: an
	// app's container, or the part's Name.
	ID    string      `json:"id" doc:"Unique within the group, and the same in every reading"`
	Group MemoryGroup `json:"group" enum:"apps,platform,kernel,system"`
	// Name is an app's service, a part of Dock (BuildKit, Caddy, ...), a
	// systemd unit or a kind of kernel memory.
	Name string `json:"name"`
	// Environment is project/environment, for an app's service.
	Environment string `json:"environment,omitempty"`
	// Org is the slug of the organization Environment is in.
	Org string `json:"org,omitempty"`
	// Backup: the helper that backs the service up continuously
	// (point-in-time restore), not the service itself.
	Backup bool  `json:"backup,omitempty" doc:"The helper that keeps the service's point-in-time backup, not the service itself"`
	Bytes  int64 `json:"bytes"`
}

// DiskUsage is one filesystem dock uses.
type DiskUsage struct {
	Paths      []string `json:"paths"`
	UsedBytes  int64    `json:"used_bytes"`
	TotalBytes int64    `json:"total_bytes"`
}

// ServiceUsage is one resource sample of a service's active container.
type ServiceUsage struct {
	Time time.Time `json:"time"`
	// CPUPercent is relative to one core, like docker stats: a service
	// using two full cores shows 200.
	CPUPercent  float64 `json:"cpu_percent"`
	MemoryBytes int64   `json:"memory_bytes" doc:"Working set: usage minus inactive page cache, as docker stats shows"`
	// MemoryLimitBytes is the container's hard limit; 0 means none.
	MemoryLimitBytes   int64 `json:"memory_limit_bytes"`
	IOReadBytesPerSec  int64 `json:"io_read_bytes_per_sec"`
	IOWriteBytesPerSec int64 `json:"io_write_bytes_per_sec"`
}

// StatsRange is how far back statistics go: 1h and 24h have a point per
// minute, 7d a point per 10 minutes.
type StatsRange string

// Statistics ranges.
const (
	Range1h  StatsRange = "1h"
	Range24h StatsRange = "24h"
	Range7d  StatsRange = "7d"
)

// ServerStats is a server's statistics history.
type ServerStats struct {
	Server            string             `json:"server"`
	Range             StatsRange         `json:"range" enum:"1h,24h,7d"`
	ResolutionSeconds int                `json:"resolution_seconds"`
	Current           *ServerUsage       `json:"current,omitempty"`
	Points            []ServerStatsPoint `json:"points"`
}

// ServerStatsPoint is a server's average over one interval.
type ServerStatsPoint struct {
	Time            time.Time `json:"time" doc:"Start of the interval"`
	CPUPercent      float64   `json:"cpu_percent"`
	MemoryUsedBytes int64     `json:"memory_used_bytes"`
	// DiskUsedBytes is the use of the filesystem holding Docker's data
	// root, as in ServerUsage.
	DiskUsedBytes int64   `json:"disk_used_bytes"`
	Load1         float64 `json:"load1"`
}

// ServiceStats is a service's statistics history. It spans releases.
type ServiceStats struct {
	Project           string              `json:"project"`
	Environment       string              `json:"environment"`
	Service           string              `json:"service"`
	Range             StatsRange          `json:"range" enum:"1h,24h,7d"`
	ResolutionSeconds int                 `json:"resolution_seconds"`
	Current           *ServiceUsage       `json:"current,omitempty"`
	Points            []ServiceStatsPoint `json:"points"`
}

// ServiceStatsPoint is a service's average over one interval.
type ServiceStatsPoint struct {
	Time               time.Time `json:"time" doc:"Start of the interval"`
	CPUPercent         float64   `json:"cpu_percent"`
	MemoryBytes        int64     `json:"memory_bytes"`
	IOReadBytesPerSec  int64     `json:"io_read_bytes_per_sec"`
	IOWriteBytesPerSec int64     `json:"io_write_bytes_per_sec"`
}
