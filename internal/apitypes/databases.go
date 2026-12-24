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
	Shared bool       `json:"shared" doc:"A database several projects can use: project and service are both its name"`
	Backup *BackupRun `json:"backup,omitempty" doc:"Its latest backup run; absent when it was never backed up"`
}

// CreateDatabaseRequest makes a database several projects can use.
type CreateDatabaseRequest struct {
	Name        string          `json:"name" pattern:"^[a-z0-9]([a-z0-9-]{0,30}[a-z0-9])?$" doc:"Its name, which no project may have; projects reach it by this name"`
	Template    Template        `json:"template,omitempty" enum:"postgres,pgvector" doc:"Default: postgres"`
	Environment string          `json:"environment,omitempty" doc:"The environment it is for. Default: production. Naming a shared database that exists adds one for this environment, with data of its own"`
	Kind        EnvironmentKind `json:"kind,omitempty" enum:"production,non_production" doc:"Default: production for an environment named production, otherwise non_production"`
	Server      string          `json:"server,omitempty" doc:"The server it runs on, chosen by an operator. Default: chosen by Dock"`
}

// DatabaseAccess is what a project may do in a shared database.
type DatabaseAccess string

// Database access: its owner changes the tables; the others read the rows,
// or change them too.
const (
	DatabaseOwner DatabaseAccess = "owner"
	DatabaseWrite DatabaseAccess = "write"
	DatabaseRead  DatabaseAccess = "read"
)
