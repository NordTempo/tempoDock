package apitypes

import "time"

// ProjectKind is what a project is for.
type ProjectKind string

// Project kinds.
const (
	ProjectPlain    ProjectKind = "project"
	ProjectDatabase ProjectKind = "database"
)

// Project groups environments.
type Project struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	// Kind is ProjectDatabase for the project a shared database is in,
	// which project lists leave out.
	Kind      ProjectKind `json:"kind" enum:"project,database" doc:"database: it holds a shared database and nothing else, and is listed under databases"`
	CreatedAt time.Time   `json:"created_at"`
	// ArchivedAt is set for archived projects, which are hidden from lists
	// unless asked for.
	ArchivedAt *time.Time `json:"archived_at,omitempty"`
	// ArchiveNotes as on Service, plus networks left on such servers: only
	// in an archive's answer.
	ArchiveNotes []string `json:"archive_notes,omitempty" doc:"Only in an archive's answer: containers on an offline server (stopped when it reconnects) or a revoked one (left running there), and environment networks left on them"`
}

// RenameProjectRequest changes a project's name and address, not its identity.
type RenameProjectRequest struct {
	Name string `json:"name" pattern:"^[a-z0-9]([a-z0-9-]{0,30}[a-z0-9])?$" doc:"New DNS-safe name"`
	ID   int64  `json:"id,omitempty" minimum:"1" doc:"Expected project ID; prevents renaming a reused name"`
}

// DeleteProjectRequest confirms deleting an archived project for good
// (ADR 0078).
type DeleteProjectRequest struct {
	Confirm string `json:"confirm" doc:"The project's name, typed again to confirm"`
	ID      int64  `json:"id,omitempty" minimum:"1" doc:"Expected project ID; prevents deleting a project that took a reused name"`
}

// ProjectDeleted is what deleting an archived project removed, and what
// stays.
type ProjectDeleted struct {
	Project      string   `json:"project"`
	Environments int      `json:"environments"`
	Services     int      `json:"services"`
	Volumes      int      `json:"volumes" doc:"Docker volumes removed from the project's servers"`
	Notes        []string `json:"notes,omitempty" doc:"What stays: backups in restic repositories (with the tags that find them), and analytics events when the analytics store couldn't be reached"`
}

// ProjectRenamed lets open clients follow a project to its new address.
type ProjectRenamed struct {
	PreviousName string  `json:"previous_name"`
	Project      Project `json:"project"`
}

// CreateProjectRequest creates a project.
type CreateProjectRequest struct {
	Name         string   `json:"name" pattern:"^[a-z0-9]([a-z0-9-]{0,30}[a-z0-9])?$" doc:"DNS-safe name"`
	Environments []string `json:"environments,omitempty" maxItems:"50" doc:"The environments it starts with, from the organization's (default production)"`
}
