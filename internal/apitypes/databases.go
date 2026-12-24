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
	UsedBy   []string   `json:"used_by" doc:"The services of its environment whose variables point at it; empty when the caller may not list variables there"`
	Shared   bool       `json:"shared" doc:"A database several projects can use: project and service are both its name"`
	Projects []string   `json:"projects,omitempty" doc:"The projects connected to a shared one, of those you can see"`
	Backup   *BackupRun `json:"backup,omitempty" doc:"Its latest backup run; absent when it was never backed up"`
}

// CreateDatabaseRequest makes a database several projects can use.
type CreateDatabaseRequest struct {
	Name        string          `json:"name" pattern:"^[a-z0-9]([a-z0-9-]{0,30}[a-z0-9])?$" doc:"Its name, which no project may have; projects reach it by this name"`
	Template    Template        `json:"template,omitempty" enum:"postgres,pgvector,mysql,mariadb" doc:"Default: postgres"`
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

// ConnectDatabaseRequest connects a project to a shared database.
type ConnectDatabaseRequest struct {
	Project     string         `json:"project"`
	Environment string         `json:"environment,omitempty" doc:"Default: production. A production environment connects to a production database, others to one that isn't"`
	Service     string         `json:"service,omitempty" doc:"The service that gets the variable. Default: the environment's only one that isn't a database"`
	Data        string         `json:"data,omitempty" doc:"The database to use, one that another project has here: the same tables. Default: a new one, the project's own"`
	Access      DatabaseAccess `json:"access,omitempty" enum:"read,write" doc:"What it may do with another project's data. Default: read. Only the project that owns the tables changes them"`
	Variable    string         `json:"variable,omitempty" doc:"The variable the service gets. Default: DATABASE_URL"`
	From        string         `json:"from,omitempty" doc:"The project's own Postgres service to move in: the new database gets its data, and every service that uses it uses the shared one from then on. It is kept, read only. Not with service, variable or data"`
	Limit       int            `json:"connection_limit,omitempty" minimum:"1" maximum:"1000" doc:"How many connections it may have open at once. Default: 10"`
}

// DatabaseConnection is a project's login to a shared database.
type DatabaseConnection struct {
	Name            string         `json:"name" doc:"What the project's services call it: ${{name.DATABASE_URL}}"`
	Project         string         `json:"project"`
	Environment     string         `json:"environment"`
	Services        []string       `json:"services" doc:"The services whose variables use it"`
	Data            string         `json:"data" doc:"The database it opens"`
	DataCreatedAt   time.Time      `json:"data_created_at" doc:"When that database was made: no backup from before holds it"`
	Access          DatabaseAccess `json:"access" enum:"owner,write,read"`
	Owner           string         `json:"owner,omitempty" doc:"The project whose data it is, when that is another one"`
	Login           string         `json:"login"`
	ConnectionLimit int            `json:"connection_limit"`
	OpenConnections *int           `json:"open_connections,omitempty" doc:"How many it has open now; absent while the database can't be asked"`
	SizeBytes       *int64         `json:"size_bytes,omitempty" doc:"How much its own data takes; absent for another project's, and while the database can't be asked"`
	CreatedAt       time.Time      `json:"created_at"`
	CreatedBy       string         `json:"created_by"`
	PasswordSetAt   time.Time      `json:"password_set_at"`
	OldPassword     []string       `json:"old_password,omitempty" doc:"The services that something still runs of with the password before the latest, a command or a job too; it works until none does"`
}

// SharedDatabase is a database several projects can use, in one
// environment.
type SharedDatabase struct {
	Name            string               `json:"name"`
	Environment     string               `json:"environment"`
	EnvironmentKind EnvironmentKind      `json:"environment_kind" enum:"production,non_production"`
	Connections     []DatabaseConnection `json:"connections"`
	Hidden          int                  `json:"hidden,omitempty" doc:"Connections of projects you can't see"`
	Unused          []string             `json:"unused" doc:"Databases no project is connected to any more"`
	MaxConnections  int                  `json:"max_connections" doc:"How many connections its server takes"`
	ConnectionsLeft int                  `json:"connections_left" doc:"How many can still be given to projects"`
	Trouble         string               `json:"trouble,omitempty" doc:"Why its server isn't up to date with who is connected; Dock keeps trying"`
}

// ConnectedDatabase is a shared database as the environment connected to
// it sees it.
type ConnectedDatabase struct {
	Name        string         `json:"name" doc:"What the environment's services call it: ${{name.DATABASE_URL}}"`
	Database    string         `json:"database" doc:"The shared database"`
	Environment string         `json:"environment" doc:"The shared database's environment"`
	Data        string         `json:"data" doc:"The database inside it that this environment uses"`
	Access      DatabaseAccess `json:"access" enum:"owner,write,read"`
	CreatedAt   time.Time      `json:"created_at"`
}

// NewDatabasePassword is the answer to giving a project a new password.
type NewDatabasePassword struct {
	Made      bool     `json:"made" doc:"False while services still have the password before the latest: no other one was made, and they deploy"`
	Deploying []string `json:"deploying" doc:"The services that deploy with the new password"`
	Left      []string `json:"left" doc:"The services that have to be started or deployed by hand: the old password works until they are"`
}

// DatabaseDisconnected is the answer to removing a project's access.
type DatabaseDisconnected struct {
	Unset []string `json:"unset" doc:"The variables that used it and are gone, as service.KEY"`
	Moved []string `json:"moved,omitempty" doc:"With into: the services that use the project's own database now"`
	Note  string   `json:"note,omitempty" doc:"What is left to do"`
}
