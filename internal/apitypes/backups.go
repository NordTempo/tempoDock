package apitypes

import "time"

// Template names a database template (ADR 0019): a service created with
// a pinned image, a volume, generated credentials and tuned defaults.
type Template string

const (
	TemplateNone     Template = ""
	TemplatePostgres Template = "postgres"
	TemplateRedis    Template = "redis"
	TemplateMySQL    Template = "mysql"
	TemplateMariaDB  Template = "mariadb"
	TemplateValkey   Template = "valkey"
	// TemplatePgvector is Postgres with the vector extension (pgvector).
	TemplatePgvector Template = "pgvector"
	// TemplateMongoDB is MongoDB (ADR 0110).
	TemplateMongoDB Template = "mongodb"
	// TemplateClickHouse is ClickHouse, the column store for analytics.
	TemplateClickHouse Template = "clickhouse"
	// TemplateLibSQL is libSQL's server: SQLite over HTTP.
	TemplateLibSQL Template = "libsql"
)

// TemplateInfo describes a template for the UI and CLI.
type TemplateInfo struct {
	Name        Template `json:"name" enum:"postgres,redis,mysql,mariadb,valkey,pgvector,mongodb,clickhouse,libsql"`
	Description string   `json:"description"`
	Image       string   `json:"image"`
	MemoryMB    int      `json:"memory_mb"`
	MountPath   string   `json:"mount_path"`
	// Exports are the variables other services reference, as
	// ${{<service>.<name>}}.
	Exports []string `json:"exports"`
}

// BackupKind is how a service is backed up: with the database's own tool
// (postgres, redis, mysql, mongodb, clickhouse, libsql) or file by file
// (volume).
type BackupKind string

const (
	BackupPostgres BackupKind = "postgres"
	BackupRedis    BackupKind = "redis"
	BackupMySQL    BackupKind = "mysql"
	BackupMongoDB  BackupKind = "mongodb"
	// BackupClickHouse is ClickHouse's own BACKUP of every database, its
	// files stored as they are.
	BackupClickHouse BackupKind = "clickhouse"
	// BackupLibSQL is a libSQL server's own SQL dump.
	BackupLibSQL BackupKind = "libsql"
	BackupVolume BackupKind = "volume"
	// BackupPITR is a Postgres database's base backup for point-in-time
	// restore, and a restore to a time (ADR 0093).
	BackupPITR BackupKind = "pitr"
)

// BackupStatus is where a backup or restore run is.
type BackupStatus string

const (
	BackupRunning   BackupStatus = "running"
	BackupSucceeded BackupStatus = "succeeded"
	BackupFailed    BackupStatus = "failed"
)

// BackupRun is one backup, or one restore from a backup.
type BackupRun struct {
	ID        int64        `json:"id"`
	Service   string       `json:"service"`
	Operation string       `json:"operation" enum:"backup,restore"`
	Kind      BackupKind   `json:"kind" enum:"postgres,redis,mysql,mongodb,clickhouse,libsql,volume,pitr"`
	Trigger   string       `json:"trigger" enum:"schedule,manual"`
	Status    BackupStatus `json:"status" enum:"running,succeeded,failed"`
	// Snapshot is the restic snapshot ID: written by a backup, read by a
	// restore.
	Snapshot  string `json:"snapshot,omitempty"`
	SizeBytes int64  `json:"size_bytes"`
	// Repository is where the snapshot is: "local" (on the service's
	// server, not off-box) or the S3 repository URL.
	Repository string `json:"repository"`
	OffBox     bool   `json:"off_box"`
	// Pruned snapshots were removed by retention and can't be restored.
	Pruned bool `json:"pruned,omitempty"`
	// NotRestorable says why a succeeded backup can't be restored now, and
	// what to do; empty when it can.
	NotRestorable string `json:"not_restorable,omitempty"`
	// RestoredTo is the service a restore created (or restored in place).
	RestoredTo string `json:"restored_to,omitempty"`
	// Database is the one database of a shared database that a restore
	// brought back; empty for any other run.
	Database string `json:"database,omitempty"`
	// ConsistentAt is when a base backup (kind pitr) became consistent:
	// the earliest time it restores to.
	ConsistentAt *time.Time `json:"consistent_at,omitempty"`
	// ToTime is the time a restore to a time restored to.
	ToTime *time.Time `json:"to_time,omitempty"`
	// SafetySnapshot is the volume snapshot an in-place restore that
	// succeeded took of the data it replaced, while that snapshot exists:
	// restoring it undoes the restore.
	SafetySnapshot int64      `json:"safety_snapshot,omitempty"`
	Error          string     `json:"error,omitempty"`
	CreatedBy      string     `json:"created_by"`
	StartedAt      time.Time  `json:"started_at"`
	FinishedAt     *time.Time `json:"finished_at,omitempty"`
}

// BackupLog is what a backup or restore run's job printed: its last 16
// KB (MaxRunOutputBytes), with the repository's and database's secrets
// masked. Empty when nothing was kept (the job never ran, or the run is
// older than the service's newest logs); a run that succeeded says so
// instead.
type BackupLog struct {
	ID     int64  `json:"id"`
	Output string `json:"output"`
}

// BackupSchedule is when a service is backed up.
type BackupSchedule struct {
	Enabled bool `json:"enabled"`
	// Hour is the hour of day (0-23, the control plane's local time) of
	// the daily backup; DefaultHour says it follows the install's.
	Hour        int  `json:"hour"`
	DefaultHour bool `json:"default_hour"`
	// NextAt is the next scheduled backup, if enabled, in the control
	// plane's time zone like Hour.
	NextAt *time.Time `json:"next_at,omitempty"`
}

// ServiceBackups is a stateful service's backups: how, when, and the runs.
type ServiceBackups struct {
	Service string     `json:"service"`
	Kind    BackupKind `json:"kind" enum:"postgres,redis,mysql,mongodb,clickhouse,libsql,volume"`
	// Warning explains the limits of file-level volume backups.
	Warning string `json:"warning,omitempty"`
	// Restorable says backups can be restored into a new service (template
	// databases).
	Restorable bool `json:"restorable"`
	// RestoresInPlace says backups restore into the service's own volumes
	// (in_place), after a safety snapshot: services that aren't template
	// databases (ADR 0095).
	RestoresInPlace bool `json:"restores_in_place"`
	// Volumes are the service's volumes now, by name, when backups
	// restore in place: the ones such a restore replaces. A backup's own
	// list isn't recorded; the restore fills the volumes the backup
	// holds, leaves one added since, and refuses when one it holds is
	// gone.
	Volumes  []string       `json:"volumes,omitempty"`
	OffBox   bool           `json:"off_box"`
	Schedule BackupSchedule `json:"schedule"`
	// PITR is point-in-time restore, for Postgres template databases.
	PITR *PITR `json:"pitr,omitempty"`
	// Check is the latest check of the repository this service's backups
	// go to, and Drill its latest restore drill (template databases);
	// NextCheckAt and NextDrillAt are when the next weekly check and drill
	// are due, if they are on (ADR 0096). A database without a backup has
	// no drill due.
	Check       *BackupCheck `json:"check,omitempty"`
	Drill       *BackupCheck `json:"drill,omitempty"`
	NextCheckAt *time.Time   `json:"next_check_at,omitempty"`
	NextDrillAt *time.Time   `json:"next_drill_at,omitempty"`
	// Runs are the latest backups and restores, newest first.
	Runs []BackupRun `json:"runs"`
}

// Statuses of a check or drill beyond a run's.
const (
	// BackupSkipped: a drill that didn't run, with why in Detail.
	BackupSkipped BackupStatus = "skipped"
)

// BackupCheck is one weekly check that backups can be read back (ADR
// 0096): a repository check (restic check with a sample of the data
// read) or a restore drill (a template database's newest snapshot
// restored into a throwaway service, queried, and removed).
type BackupCheck struct {
	ID   int64  `json:"id"`
	Kind string `json:"kind" enum:"repository,drill"`
	// Server is where a repository check ran; Service the database a
	// drill restored.
	Server  string `json:"server,omitempty"`
	Service string `json:"service,omitempty"`
	// Repository is "local" or the S3 repository URL, as in BackupRun.
	Repository string `json:"repository"`
	// Snapshot is the snapshot a drill restored.
	Snapshot string       `json:"snapshot,omitempty"`
	Trigger  string       `json:"trigger" enum:"schedule,manual"`
	Status   BackupStatus `json:"status" enum:"running,succeeded,failed,skipped"`
	Error    string       `json:"error,omitempty"`
	// Detail is one line of what was checked ("1 GiB of data read", "42
	// tables in 18 s") or why a drill was skipped.
	Detail     string     `json:"detail,omitempty"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}

// UpdateBackupChecksRequest turns the weekly checks and drills on or off.
type UpdateBackupChecksRequest struct {
	Enabled *bool `json:"enabled,omitempty"`
}

// UpdateBackupScheduleRequest changes a service's schedule. Fields that
// aren't set stay as they are; default_hour goes back to the install's.
type UpdateBackupScheduleRequest struct {
	Enabled     *bool `json:"enabled,omitempty"`
	Hour        *int  `json:"hour,omitempty" minimum:"0" maximum:"23"`
	DefaultHour bool  `json:"default_hour,omitempty"`
}

// RestoreBackupRequest restores a snapshot, or the database as it was
// at a time, into a new service, or in place: a time, or the volume
// backup of a service that isn't a template database (ADR 0095).
type RestoreBackupRequest struct {
	// Snapshot is a snapshot ID or its first 8 or more characters.
	Snapshot string `json:"snapshot,omitempty"`
	// ToTime restores the database as it was at that moment, from its
	// point-in-time archive (ADR 0093), instead of a snapshot.
	ToTime *time.Time `json:"to_time,omitempty"`
	// ToLatest restores the database to the newest moment its archive
	// holds, instead of ToTime: up to a minute behind a running database,
	// the last commit of a stopped one. The restore's to_time says which
	// moment that was.
	ToLatest bool `json:"to_latest,omitempty"`
	// As names the new service; empty is <service>-restored for a
	// template database. A volume backup restores into a copy of the
	// service only when As is given.
	As string `json:"as,omitempty"`
	// InPlace restores ToTime or ToLatest into the database itself, or a volume
	// backup into the service's own volumes: it stops, a safety snapshot
	// keeps what it holds, and it starts on the restored data. Not with
	// As.
	InPlace bool `json:"in_place,omitempty"`
	// Database restores Snapshot's copy of one database inside a shared
	// database, in place, while the others go on. What it holds now is kept
	// as data no project uses. Not with As.
	Database string `json:"database,omitempty"`
}

// PITR is a Postgres database's point-in-time restore (ADR 0093).
type PITR struct {
	Enabled bool `json:"enabled"`
	// Days is how long the restorable window is kept.
	Days int `json:"days"`
	// Unavailable says why it can't be turned on, and what to do; empty
	// when it can.
	Unavailable string `json:"unavailable,omitempty"`
	// Ranges are the stretches of time that restore, oldest first: any
	// time inside one does. More than one after archiving stopped and
	// started again (turned off and on, an in-place restore): a time
	// between two is refused.
	Ranges []PITRRange `json:"ranges"`
	// From and Through are the outer bounds of Ranges, for clients that
	// read one window: the oldest base backup and the end of the newest
	// range. Nil while nothing restores yet.
	From    *time.Time `json:"from,omitempty"`
	Through *time.Time `json:"through,omitempty"`
	// BaseBackups counts the base backups the window rests on.
	BaseBackups int `json:"base_backups"`
	// WALBytes is the archive's size when retention last measured it.
	WALBytes int64 `json:"wal_bytes"`
	// UsedBy are the services whose variables reference the database.
	UsedBy []string `json:"used_by"`
	// Deploys are their releases that went live in the window, newest
	// first (at most 50), to find the moment before one.
	Deploys []PITRDeploy `json:"deploys"`
	// Archiver is how archiving does, while it is on.
	Archiver *PITRArchiver `json:"archiver,omitempty"`
}

// PITRRange is one stretch of time a database restores to, both ends
// included.
type PITRRange struct {
	From    time.Time `json:"from"`
	Through time.Time `json:"through"`
}

// PITRDeploy is a release of a service using the database that went live.
type PITRDeploy struct {
	Service string    `json:"service"`
	Number  int64     `json:"number"`
	At      time.Time `json:"at"`
}

// PITRArchiver is what a database's WAL archiver reports.
type PITRArchiver struct {
	Healthy bool `json:"healthy"`
	// Problem says what is wrong when it isn't healthy.
	Problem string `json:"problem,omitempty"`
	// Waiting are the finished WAL files waiting to be archived, their
	// size and when the oldest finished.
	Waiting       int        `json:"waiting"`
	WaitingBytes  int64      `json:"waiting_bytes"`
	OldestWaiting *time.Time `json:"oldest_waiting,omitempty"`
	// DiskBytes and DiskFree are the database volume's disk.
	DiskBytes   int64      `json:"disk_bytes,omitempty"`
	DiskFree    int64      `json:"disk_free,omitempty"`
	LastError   string     `json:"last_error,omitempty"`
	LastErrorAt *time.Time `json:"last_error_at,omitempty"`
}

// SetPITRRequest turns point-in-time restore on or off, or changes how
// many days it keeps. Unset fields stay as they are.
type SetPITRRequest struct {
	Enabled *bool `json:"enabled,omitempty"`
	Days    *int  `json:"days,omitempty" minimum:"1" maximum:"35"`
}

// RestoreResult is the new service a restore creates, and the restore run
// filling it in the background.
type RestoreResult struct {
	Service Service   `json:"service"`
	Restore BackupRun `json:"restore"`
}

// BackupSettings are the install's backup settings.
type BackupSettings struct {
	// Repository is the S3 repository URL backups go to; empty keeps them
	// in a local repository on each server (not off-box).
	Repository string `json:"repository"`
	// Storage is the storage connection backups go to, and Path the folder
	// in its bucket; empty for local repositories (ADR 0039).
	Storage string `json:"storage,omitempty"`
	Path    string `json:"path,omitempty"`
	// Repositories are where the backups restores can use are now: each
	// local repository by server, and the bucket's.
	Repositories []BackupRepository `json:"repositories"`
	// Move is the latest move of the backups to other storage since the
	// daemon started.
	Move           *BackupMove `json:"move,omitempty"`
	OffBox         bool        `json:"off_box"`
	HasCredentials bool        `json:"has_credentials"`
	KeepDaily      int         `json:"keep_daily"`
	KeepWeekly     int         `json:"keep_weekly"`
	KeepMonthly    int         `json:"keep_monthly"`
	// Hour is when scheduled backups run (0-23, the control plane's local
	// time) unless a service sets its own.
	Hour int `json:"hour"`
	// TimeZone names the control plane's zone: Europe/Oslo, or UTC.
	TimeZone    string     `json:"time_zone"`
	ResticImage string     `json:"restic_image"`
	UpdatedAt   *time.Time `json:"updated_at,omitempty"`
	UpdatedBy   string     `json:"updated_by,omitempty"`
	// Password is the restic repository password: in the answer that
	// generated it, and to admins who ask (reveal). Without it the backups
	// can't be read.
	Password string `json:"password,omitempty"`
	// ControlPlane is the control plane's own daily backup (ADR 0021).
	ControlPlane ControlPlaneBackup `json:"control_plane"`
	// Verify says the weekly repository checks and restore drills are on
	// (ADR 0096); Checks is each repository's latest check (operators),
	// NextCheckAt when the next one is due.
	Verify      bool          `json:"verify"`
	Checks      []BackupCheck `json:"checks"`
	NextCheckAt *time.Time    `json:"next_check_at,omitempty"`
}

// BackupRepository is one repository holding backups restores can use.
type BackupRepository struct {
	// Repository is "local" or the S3 repository URL.
	Repository string `json:"repository"`
	// Server holds a local repository; empty for a bucket.
	Server string `json:"server,omitempty"`
	// Current: new backups go here.
	Current   bool  `json:"current"`
	Snapshots int   `json:"snapshots"`
	Bytes     int64 `json:"bytes"`
}

// BackupMove is a move of the backups to a storage connection (`dock
// backup move`): each source repository is copied into the bucket,
// checked, the backups are pointed at their copies, and the source is
// emptied. Backups and restores started while it runs are refused;
// scheduled ones wait for it.
type BackupMove struct {
	// To is the storage connection, Path the folder in its bucket.
	To      string             `json:"to"`
	Path    string             `json:"path"`
	Running bool               `json:"running"`
	Sources []BackupMoveSource `json:"sources"`
	// Moved is how many backups now point at their copies; Gone how many
	// were missing from their repository already (now marked pruned).
	Moved      int        `json:"moved"`
	Gone       int        `json:"gone"`
	Error      string     `json:"error,omitempty"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}

// BackupMoveSource is one repository a move copies from.
type BackupMoveSource struct {
	// Repository is "local" or the S3 repository URL.
	Repository string `json:"repository"`
	// Server holds the local repository; empty for a bucket.
	Server string `json:"server,omitempty"`
	Status string `json:"status" enum:"waiting,copying,copied,emptied,failed"`
	// Error says why it failed, or why it couldn't be emptied.
	Error string `json:"error,omitempty"`
}

// MoveBackupsRequest moves the backups into a storage connection's bucket.
type MoveBackupsRequest struct {
	Storage string `json:"storage" doc:"the storage connection"`
	Path    string `json:"path,omitempty" doc:"folder in the bucket; default dock-backups"`
}

// ControlPlaneBackup is the control plane's own backup into the
// repository: its database, keys and config, daily at the install's hour.
type ControlPlaneBackup struct {
	NextAt *time.Time `json:"next_at,omitempty"`
	// Latest is the latest run, if any.
	Latest *ControlPlaneBackupRun `json:"latest,omitempty"`
}

// ControlPlaneBackupRun is one backup of the control plane.
type ControlPlaneBackupRun struct {
	Trigger    string       `json:"trigger" enum:"schedule,manual"`
	Status     BackupStatus `json:"status" enum:"running,succeeded,failed"`
	Snapshot   string       `json:"snapshot,omitempty"`
	SizeBytes  int64        `json:"size_bytes"`
	Repository string       `json:"repository"`
	OffBox     bool         `json:"off_box"`
	Error      string       `json:"error,omitempty"`
	CreatedBy  string       `json:"created_by"`
	StartedAt  time.Time    `json:"started_at"`
	FinishedAt *time.Time   `json:"finished_at,omitempty"`
}

// ConfigureBackupRequest changes the install's backup retention and hour.
// Fields that aren't set stay as they are.
type ConfigureBackupRequest struct {
	// Repository and the S3 keys are refused since ADR 0039: buckets are
	// storage connections, and `dock backup move` takes backups there.
	Repository      *string `json:"repository,omitempty" doc:"no longer settable: add the bucket as a storage connection and move the backups there (POST /backup/move)"`
	AccessKeyID     *string `json:"access_key_id,omitempty" doc:"no longer settable, see repository"`
	SecretAccessKey *string `json:"secret_access_key,omitempty" doc:"no longer settable, see repository"`
	Region          *string `json:"region,omitempty" doc:"no longer settable, see repository"`
	KeepDaily       *int    `json:"keep_daily,omitempty" minimum:"1" maximum:"365"`
	KeepWeekly      *int    `json:"keep_weekly,omitempty" minimum:"0" maximum:"520"`
	KeepMonthly     *int    `json:"keep_monthly,omitempty" minimum:"0" maximum:"240"`
	Hour            *int    `json:"hour,omitempty" minimum:"0" maximum:"23"`
}

// DumpImport is a finished import of a dump into a database.
type DumpImport struct {
	Service string `json:"service"`
	// File is the uploaded file's name.
	File   string `json:"file"`
	Format string `json:"format" enum:"postgres-sql,postgres-custom,mysql-sql,mongodb-archive,redis-rdb,libsql-sql"`
	// Compression is how the upload was compressed, if it was.
	Compression   string `json:"compression,omitempty" enum:"gzip"`
	UploadedBytes int64  `json:"uploaded_bytes"`
	// DumpBytes is the dump's size after decompressing.
	DumpBytes int64 `json:"dump_bytes"`
	// SafetySnapshot is the snapshot taken first: restoring it in place
	// puts back what the database held.
	SafetySnapshot int64 `json:"safety_snapshot"`
	TookMs         int64 `json:"took_ms"`
}
