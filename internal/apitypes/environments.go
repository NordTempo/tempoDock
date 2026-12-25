package apitypes

// RenameEnvironmentRequest changes an environment's name and address, not
// its identity or its kind.
type RenameEnvironmentRequest struct {
	Name string `json:"name" pattern:"^[a-z0-9]([a-z0-9-]{0,30}[a-z0-9])?$" doc:"New DNS-safe name"`
	ID   int64  `json:"id,omitempty" minimum:"1" doc:"Expected environment ID; prevents renaming an environment that took a reused name"`
}

// DeleteEnvironmentRequest confirms deleting an environment for good
// (ADR 0103).
type DeleteEnvironmentRequest struct {
	Confirm string `json:"confirm" doc:"The environment's name, typed again to confirm"`
	ID      int64  `json:"id,omitempty" minimum:"1" doc:"Expected environment ID; prevents deleting an environment that took a reused name"`
}

// EnvironmentDeleted is what deleting an environment removed, and what
// stays.
type EnvironmentDeleted struct {
	Project     string   `json:"project"`
	Environment string   `json:"environment"`
	Services    int      `json:"services"`
	Volumes     int      `json:"volumes" doc:"Docker volumes removed from the environment's server"`
	Previews    int      `json:"previews" doc:"Closed preview environments cloned from it, deleted with it"`
	Notes       []string `json:"notes,omitempty" doc:"What stays: backups in restic repositories (with the tags that find them), containers on a server that couldn't be reached, and analytics events when the analytics store couldn't be reached"`
}

// EnvironmentOverview is one environment with its services.
type EnvironmentOverview struct {
	Environment Environment `json:"environment"`
	// PendingChanges counts all staged changes in the environment.
	PendingChanges int               `json:"pending_changes"`
	Services       []ServiceOverview `json:"services"`
	// Databases are the shared databases it is connected to.
	Databases []ConnectedDatabase `json:"databases"`
	// ServiceMove is the latest move of services out of it or into it,
	// while it runs and for an hour after.
	ServiceMove *ServiceMove `json:"service_move,omitempty"`
}
