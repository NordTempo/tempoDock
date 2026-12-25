package apitypes

// RenameServiceRequest changes a service's name in its environment, not its
// identity.
type RenameServiceRequest struct {
	Name string `json:"name" pattern:"^[a-z0-9]([a-z0-9-]{0,30}[a-z0-9])?$" doc:"New DNS-safe name, free in the environment (an archived service keeps its name)" example:"orders-db"`
	ID   int64  `json:"id,omitempty" minimum:"1" doc:"Expected service ID; prevents renaming a service that took a reused name"`
	// DryRun only reports what the rename would do. With the current name it
	// reports what a rename to any name would.
	DryRun bool `json:"dry_run,omitempty"`
}

// RenameServiceResult is what renaming a service did, or would do with
// dry_run.
type RenameServiceResult struct {
	From string `json:"from"`
	To   string `json:"to"`
	// Stops says the service itself stops for as long as a deploy of it
	// takes, because it has a volume.
	Stops bool `json:"stops"`
	// Redeploys are the running services whose variables refer to it, which
	// are deployed again without a stop unless they have a volume.
	Redeploys []string `json:"redeploys"`
	// ByHand are the variables, as service.KEY, with its old address typed
	// in, which stay as they are. It answers to the old name while a
	// running service uses that.
	ByHand []string `json:"by_hand"`
	// ComposeFile is the file the environment follows (repo/path). While it
	// has the old name, its next sync makes a new service of that name.
	ComposeFile string `json:"compose_file,omitempty"`
	// AlsoIn are the project's other environments with a service of the old
	// name; copying releases and comparing environments match by name.
	AlsoIn []string `json:"also_in"`
	// Releases are the releases it started; empty for a dry run.
	Releases []ServiceRelease `json:"releases"`
}
