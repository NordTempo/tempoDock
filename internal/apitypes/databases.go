package apitypes

import "time"

// OrgDatabase is one database of the organization: a service that holds a
// database, in one environment of a project.
type OrgDatabase struct {
	Project         string          `json:"project"`
	Environment     string          `json:"environment"`
	EnvironmentKind EnvironmentKind `json:"environment_kind" enum:"production,non_production"`
	Service         string          `json:"service"`
	Engine          DataEngine      `json:"engine" enum:"postgres,mysql,redis,mongodb,libsql,clickhouse"`
	Template        Template        `json:"template,omitempty" enum:"postgres,redis,mysql,mariadb,valkey,pgvector,mongodb,clickhouse,libsql"`
	Server          string          `json:"server,omitempty" doc:"The server it runs on, for those who may see servers"`
	Status          ServiceStatus   `json:"status"`
	ActiveRelease   *int64          `json:"active_release,omitempty"`
	StoppedAt       *time.Time      `json:"stopped_at,omitempty"`
	Usage           *ServiceUsage   `json:"usage,omitempty" doc:"Its latest usage sample; absent when it isn't running"`
	EffectiveLimits
	UsedBy []string   `json:"used_by" doc:"The services of its environment whose variables point at it; empty when the caller may not list variables there"`
	Backup *BackupRun `json:"backup,omitempty" doc:"Its latest backup run; absent when it was never backed up"`
}
