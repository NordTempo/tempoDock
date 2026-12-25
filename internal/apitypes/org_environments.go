package apitypes

// OrgEnvironment is an environment an organization's projects can have,
// and the servers they run on. `previews` stands for the
// previews of pull requests.
type OrgEnvironment struct {
	Name string `json:"name"`
	// Kind is what a new one gets unless --kind says otherwise.
	Kind EnvironmentKind `json:"kind" enum:"production,non_production" doc:"The kind a new one gets"`
	// AnyServer: it runs on any server the organization may use,
	// otherwise only on the ones in Servers.
	AnyServer bool `json:"any_server" doc:"It runs on any server the organization may use"`
	// Servers are the ones named for it, or with any_server the ones that
	// could take it. Unset for anyone but the organization's admins and
	// platform operators; empty when it has none left.
	Servers  []OrgServer `json:"servers,omitzero" required:"false" doc:"The servers it runs on; only for the organization's admins and platform operators"`
	Projects int         `json:"projects" doc:"Projects that have it now"`
	// GeneratesDomains is Environment's, for one a new project would get
	// now: on the server Dock would place it on. Unset while no server
	// takes it.
	GeneratesDomains *bool `json:"generates_domains,omitempty" doc:"Whether Dock can generate hostnames for a new project's environment of this name, on the server it would go to now; unset while no server takes it"`
}

// OrgServer is what an organization's admins see of a server it may use.
type OrgServer struct {
	Name   string `json:"name"`
	Online bool   `json:"online"`
}

// SetOrgEnvironmentRequest says which servers an environment runs on:
// any_server, or at least one name in servers.
type SetOrgEnvironmentRequest struct {
	AnyServer bool     `json:"any_server,omitempty"`
	Servers   []string `json:"servers,omitempty" maxItems:"100"`
}

// CreateOrgRequest creates an org with the caller as its admin.
type CreateOrgRequest struct {
	Slug         string              `json:"slug" minLength:"1" maxLength:"32" doc:"Lowercase letters, digits and dashes"`
	Name         string              `json:"name,omitempty" maxLength:"100" doc:"Defaults to the slug"`
	Environments []NewOrgEnvironment `json:"environments,omitempty" maxItems:"50" doc:"Its environments and where they run; production and previews run on any server unless listed"`
}

// NewOrgEnvironment is an environment a new organization starts with, and
// the servers it runs on.
type NewOrgEnvironment struct {
	Name string `json:"name" doc:"previews stands for the previews of pull requests"`
	SetOrgEnvironmentRequest
}

// Placement is a server a project's new environments of one name are kept
// on, whatever its organization's list says.
type Placement struct {
	Environment string `json:"environment" doc:"previews stands for the previews of pull requests"`
	Server      string `json:"server"`
}
