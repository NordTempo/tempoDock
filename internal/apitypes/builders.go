package apitypes

// Builders are the servers that build images, set from Dock rather than
// their config files (ADR 0113), for the platform console's Builders page.
type Builders struct {
	// Registry: images move between servers through the platform
	// registry. Without it a build runs on the server the app runs on.
	Registry bool      `json:"registry"`
	Builders []Builder `json:"builders"`
}

// Builder is one builder: its server, BuildKit's state and its settings.
type Builder struct {
	Server string       `json:"server"`
	Local  bool         `json:"local,omitempty" doc:"The control plane's own server, which builds last"`
	Status ServerStatus `json:"status"`
	// BuildKit is its BuildKit container's state: running (building or
	// idle a few minutes), stopped (it stops when idle), or unknown (the
	// server is offline or its dock too old to say).
	BuildKit BuildKitState `json:"buildkit" enum:"running,stopped,unknown"`
	// MemoryMB and CPUs cap BuildKit; every build at once shares them.
	// CPUs 0 is half the server's cores, at least two (EffectiveCPUs).
	MemoryMB      int     `json:"memory_mb"`
	CPUs          float64 `json:"cpus"`
	EffectiveCPUs float64 `json:"effective_cpus,omitempty"`
	// Cores and MemoryBytes are the server's, when known.
	Cores       int   `json:"cores,omitempty"`
	MemoryBytes int64 `json:"memory_bytes"`
	// Parallel is how many builds run at once; TimeoutMinutes fails a
	// build that runs longer.
	Parallel       int `json:"parallel"`
	TimeoutMinutes int `json:"timeout_minutes"`
	// BuildsProduction, BuildsNonProduction and BuildsPreviews are the
	// kinds it builds; Only limits it to some orgs or projects.
	BuildsProduction    bool           `json:"builds_production"`
	BuildsNonProduction bool           `json:"builds_non_production"`
	BuildsPreviews      bool           `json:"builds_previews"`
	Only                []BuilderScope `json:"only"`
	// Limited: it builds only for Only, so with Only empty (its orgs and
	// projects were deleted) for nobody. Only [] in an update ends it.
	Limited bool `json:"limited,omitempty"`
	// ScansProduction and ScansNonProduction are the kinds whose images
	// it scans for vulnerabilities.
	ScansProduction    bool `json:"scans_production"`
	ScansNonProduction bool `json:"scans_non_production"`
	// Pending: newer caps wait for the builds running there to end.
	Pending bool `json:"pending,omitempty"`
	// FromFile: its caps are still its config file's, which Dock takes
	// once its dock reports them (an older dock); saving any here ends it.
	FromFile bool `json:"from_file,omitempty"`
}

// BuildKitState is a builder's BuildKit container state.
type BuildKitState string

// BuildKit states.
const (
	BuildKitRunning BuildKitState = "running"
	BuildKitStopped BuildKitState = "stopped"
	BuildKitUnknown BuildKitState = "unknown"
)

// BuilderScope is an org, or one project of it, a builder builds for.
type BuilderScope struct {
	Org     string `json:"org"`
	Project string `json:"project,omitempty"`
}

// UpdateBuilderRequest changes a builder's settings; only fields that are
// set change. Only, when set, replaces the whole list ([] for every org).
type UpdateBuilderRequest struct {
	MemoryMB            *int            `json:"memory_mb,omitempty" minimum:"512" maximum:"262144"`
	CPUs                *float64        `json:"cpus,omitempty" minimum:"0" maximum:"256"`
	Parallel            *int            `json:"parallel,omitempty" minimum:"1" maximum:"16"`
	TimeoutMinutes      *int            `json:"timeout_minutes,omitempty" minimum:"1" maximum:"1440"`
	BuildsProduction    *bool           `json:"builds_production,omitempty"`
	BuildsNonProduction *bool           `json:"builds_non_production,omitempty"`
	BuildsPreviews      *bool           `json:"builds_previews,omitempty"`
	Only                *[]BuilderScope `json:"only,omitempty"`
	ScansProduction     *bool           `json:"scans_production,omitempty"`
	ScansNonProduction  *bool           `json:"scans_non_production,omitempty"`
}

// AddBuilderRequest makes a server a builder, with settings as in
// UpdateBuilderRequest. Unset, it builds every kind for every org, one
// build at a time, with memory sized from the server (a quarter of it,
// 2 to 8 GB).
type AddBuilderRequest struct {
	Server string `json:"server" minLength:"1"`
	UpdateBuilderRequest
}
