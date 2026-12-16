package api

import (
	"context"
	"io"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core"
)

// registerBackups registers database templates and backups (ADR 0019).
func registerBackups(s *Server, a huma.API) {
	tags := []string{"backups"}
	authed(s, a, huma.Operation{
		OperationID: "list-templates", Method: http.MethodGet, Path: Prefix + "/templates",
		Summary: "List database templates", Tags: tags,
		Description: "Create one with `template` in create-service.",
	}, func(ctx context.Context, actor core.Actor, _ *struct{}) (*out[[]apitypes.TemplateInfo], error) {
		return reply(s.core.ListTemplates(ctx, actor), nil)
	})
	authed(s, a, huma.Operation{
		OperationID: "get-backup-settings", Method: http.MethodGet, Path: Prefix + "/backup",
		Summary: "Backup settings", Tags: tags,
		Description: "The platform's repository, retention and schedule. `reveal` adds the repository password (operators).",
	}, func(ctx context.Context, actor core.Actor, in *struct {
		Reveal bool `query:"reveal" doc:"Include the repository password"`
	}) (*out[apitypes.BackupSettings], error) {
		return reply(s.core.GetBackupSettings(ctx, actor, in.Reveal))
	})
	authed(s, a, huma.Operation{
		OperationID: "configure-backups", Method: http.MethodPut, Path: Prefix + "/backup",
		Summary: "Configure backups", Tags: tags,
		Description: "Retention and the hour; fields left out stay as they are. Where backups go is a storage connection, set by moving them (POST /backup/move); repository and the S3 keys are refused. The answer carries the repository password when this call generated it; store it safely. Operators only.",
	}, func(ctx context.Context, actor core.Actor, in *struct {
		Body apitypes.ConfigureBackupRequest
	}) (*out[apitypes.BackupSettings], error) {
		return reply(s.core.ConfigureBackups(ctx, actor, in.Body))
	})
	authed(s, a, huma.Operation{
		OperationID: "move-backups", Method: http.MethodPost, Path: Prefix + "/backup/move",
		Summary: "Move the backups to a storage connection", Tags: tags, DefaultStatus: http.StatusAccepted,
		Description: "Copies every repository holding backups (each server's local one, or the current bucket's) into a folder of the connection's bucket with restic, checks the copy, points each backup at its copy so it stays restorable, makes the bucket where new backups go, and empties the sources. Runs in the background: the answer is the settings with the move running; backup.moved or backup.move_failed is audited at the end. Backups and restores started meanwhile are refused (409); scheduled ones wait. A failure before the switch changes nothing. Operators only.",
	}, func(ctx context.Context, actor core.Actor, in *struct {
		Body apitypes.MoveBackupsRequest
	}) (*out[apitypes.BackupSettings], error) {
		return reply(s.core.MoveBackups(ctx, actor, in.Body))
	})
	authed(s, a, huma.Operation{
		OperationID: "run-control-plane-backup", Method: http.MethodPost, Path: Prefix + "/backup/control-plane",
		Summary: "Back up the control plane now", Tags: tags, DefaultStatus: http.StatusAccepted,
		Description: "Starts a backup of the control plane (database, keys, config) into the repository in the background and answers with it, running. It also runs daily at the install's hour. Operators only.",
	}, func(ctx context.Context, actor core.Actor, _ *struct{}) (*out[apitypes.ControlPlaneBackupRun], error) {
		return reply(s.core.RunControlPlaneBackup(ctx, actor))
	})
	authed(s, a, huma.Operation{
		OperationID: "update-backup-checks", Method: http.MethodPut, Path: Prefix + "/backup/checks",
		Summary: "Turn the weekly backup checks on or off", Tags: tags,
		Description: "Once a week, in the backup hour, every repository is checked (restic check with 1 GB of its data read back) and every template database's newest snapshot is restored into a throwaway service, queried and removed. `enabled` turns both on or off; they are on by default. Operators only.",
	}, func(ctx context.Context, actor core.Actor, in *struct {
		Body apitypes.UpdateBackupChecksRequest
	}) (*out[apitypes.BackupSettings], error) {
		return reply(s.core.UpdateBackupChecks(ctx, actor, in.Body))
	})
	authed(s, a, huma.Operation{
		OperationID: "run-backup-checks", Method: http.MethodPost, Path: Prefix + "/backup/checks/run",
		Summary: "Check every backup repository now", Tags: tags, DefaultStatus: http.StatusAccepted,
		Description: "Starts every repository's check in the background, one at a time, and answers with the settings: `checks` shows them running, then finished (get-backup-settings). A failed check raises a backup_failed alert. Operators only.",
	}, func(ctx context.Context, actor core.Actor, _ *struct{}) (*out[apitypes.BackupSettings], error) {
		return reply(s.core.RunBackupChecks(ctx, actor))
	})
	authed(s, a, huma.Operation{
		OperationID: "list-backups", Method: http.MethodGet, Path: servicePathT + "/backups",
		Summary: "List a service's backups", Tags: tags,
		Description: "How and when a stateful service is backed up, and its latest backups and restores.",
	}, func(ctx context.Context, actor core.Actor, in *ServicePath) (*out[apitypes.ServiceBackups], error) {
		return reply(s.core.ServiceBackups(ctx, actor, in.ref()))
	})
	authed(s, a, huma.Operation{
		OperationID: "get-backup-log", Method: http.MethodGet, Path: servicePathT + "/backups/{id}/log",
		Summary: "Get a backup's log", Tags: tags,
		Description: "What a backup or restore run's job printed: its last 16 KB, with the repository's and database's secrets masked. Kept for the service's newest 20 runs; empty when none was kept. Scope: deploy, as a database's output can show its data.",
	}, func(ctx context.Context, actor core.Actor, in *struct {
		ServicePath
		ID int64 `path:"id"`
	}) (*out[apitypes.BackupLog], error) {
		return reply(s.core.BackupLog(ctx, actor, in.ref(), in.ID))
	})
	authed(s, a, huma.Operation{
		OperationID: "run-backup", Method: http.MethodPost, Path: servicePathT + "/backups",
		Summary: "Back up a service now", Tags: tags, DefaultStatus: http.StatusAccepted,
		Description: "Starts a backup in the background and answers with it, running. Scope: deploy.",
	}, func(ctx context.Context, actor core.Actor, in *ServicePath) (*out[apitypes.BackupRun], error) {
		return reply(s.core.RunBackup(ctx, actor, in.ref()))
	})
	authed(s, a, huma.Operation{
		OperationID: "update-backup-schedule", Method: http.MethodPut, Path: servicePathT + "/backups/schedule",
		Summary: "Change a service's backup schedule", Tags: tags,
		Description: "Turn daily backups on or off, or set their hour. Backups are the platform's: operators only (with read on the service).",
	}, func(ctx context.Context, actor core.Actor, in *struct {
		ServicePath
		Body apitypes.UpdateBackupScheduleRequest
	}) (*out[apitypes.ServiceBackups], error) {
		return reply(s.core.UpdateBackupSchedule(ctx, actor, in.ref(), in.Body))
	})
	authed(s, a, huma.Operation{
		OperationID: "set-backup-pitr", Method: http.MethodPut, Path: servicePathT + "/backups/pitr",
		Summary: "Turn a database's point-in-time restore on or off", Tags: tags,
		Description: "Postgres template databases with backups on a storage connection: continuous WAL archiving next to the backups and a daily base backup, so the database restores to any moment of the last `days` days. Turning it on or off restarts the database once. Backups are the platform's: operators only.",
	}, func(ctx context.Context, actor core.Actor, in *struct {
		ServicePath
		Body apitypes.SetPITRRequest
	}) (*out[apitypes.ServiceBackups], error) {
		return reply(s.core.SetPITR(ctx, actor, in.ref(), in.Body))
	})
	authed(s, a, huma.Operation{
		OperationID: "run-backup-drill", Method: http.MethodPost, Path: servicePathT + "/backups/drill",
		Summary: "Run a database's restore drill now", Tags: tags, DefaultStatus: http.StatusAccepted,
		Description: "Restores a template database's newest snapshot into a throwaway service `<name>-drill`, queries it and removes it, in the background: the answer is the drill, running, and list-backups shows it as `drill` when it ends. Run by hand, a snapshot over the weekly drill's 2 GB cap is restored too. Backups are the platform's: operators only.",
	}, func(ctx context.Context, actor core.Actor, in *ServicePath) (*out[apitypes.BackupCheck], error) {
		return reply(s.core.RunBackupDrill(ctx, actor, in.ref()))
	})
	authed(s, a, huma.Operation{
		OperationID: "restore-backup", Method: http.MethodPost, Path: servicePathT + "/backups/restore",
		Summary: "Restore a backup or a time", Tags: tags, DefaultStatus: http.StatusAccepted,
		Description: "A template database: creates a new service from the template with the snapshot's data; the live service is never touched. Any other service with volumes restores its volume backup with `in_place`: it stops, a safety snapshot keeps what its volumes hold, the volumes the backup holds are replaced, and it starts again; or with `as`, into a new service that is a copy of it, which leaves it untouched. With `to_time` instead of `snapshot`, restores a Postgres database with point-in-time restore as it was at that moment: a time outside the restorable window, or one the WAL archive doesn't reach (a missing segment), is refused with the times it can reach (the `ranges` of list-backups' `pitr`). `to_latest` instead of a time restores the newest moment the archive holds, for a stopped database too; the restore's `to_time` says which it was. `in_place` restores the time into the database itself: it stops, a safety snapshot keeps what it holds, and it starts on the restored data. Answers with the service at once; the restore finishes in the background. Scope: deploy.",
	}, func(ctx context.Context, actor core.Actor, in *struct {
		ServicePath
		Body apitypes.RestoreBackupRequest
	}) (*out[apitypes.RestoreResult], error) {
		if in.Body.ToLatest {
			return reply(s.core.RestoreLatest(ctx, actor, in.ref(), in.Body))
		}
		return reply(s.core.RestoreBackup(ctx, actor, in.ref(), in.Body))
	})
	authed(s, a, huma.Operation{
		OperationID: "import-dump", Method: http.MethodPost, Path: servicePathT + "/import",

		Metadata: map[string]any{"replay": false},
		Summary:  "Import a dump into a database", Tags: tags,
		Description: "Upload a dump as the raw body and load it into a template database in place, replacing everything it holds: Postgres plain SQL or custom format (pg_dump -Fc), MySQL or MariaDB SQL (mysqldump), a MongoDB archive (mongodump --archive), a Redis RDB or SQLite SQL for libSQL (sqlite3 .dump), any of them gzipped. The format is read from the file's first bytes. A snapshot of the database's volume is taken first; restoring it in place undoes the import. Postgres loads in one transaction (a failure changes nothing) without the dump's owners and grants, and libSQL in one transaction too; MySQL and MongoDB load into the running server; Redis and Valkey stop while the RDB is written into their volume. The body streams to the database as it arrives and the answer comes when the import is done: ending the request cancels it. In a locked environment a token's upload is kept and waits as an access request. Scope: deploy.",
		Errors:      []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusConflict, http.StatusRequestEntityTooLarge, http.StatusLocked},
		RequestBody: &huma.RequestBody{
			Required: true,
			Content:  map[string]*huma.MediaType{"application/octet-stream": {Schema: &huma.Schema{Type: huma.TypeString, Format: "binary"}}},
		},
	}, func(ctx context.Context, actor core.Actor, in *dumpInput) (*out[apitypes.DumpImport], error) {
		return reply(s.core.ImportDump(ctx, actor, in.ref(), in.File, in.body))
	})
}

type dumpInput struct {
	ServicePath
	// File is the uploaded file's name, for the audit log and to tell a
	// MongoDB archive written with --gzip.
	File string `query:"file" maxLength:"255"`
	body io.Reader
}

// Resolve captures the raw request body, read with uploadIdle between
// its bytes at most.
func (in *dumpInput) Resolve(ctx huma.Context) []error {
	_, w := humago.Unwrap(ctx)
	in.body = &idleBody{r: ctx.BodyReader(), rc: http.NewResponseController(w)}
	return nil
}
