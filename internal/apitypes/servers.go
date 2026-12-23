package apitypes

// UpdateServerRequest changes a server's settings: its name, what may be
// placed on it, whether it builds and for which kinds, which kinds it
// scans, and its base domain. Only fields that are set change.
type UpdateServerRequest struct {
	// Name renames the server. Its environments, link and history stay;
	// only the name it is shown and addressed by changes.
	Name                 *string `json:"name,omitempty" minLength:"1" maxLength:"32"`
	AcceptsProduction    *bool   `json:"accepts_production,omitempty"`
	AcceptsNonProduction *bool   `json:"accepts_non_production,omitempty"`
	DisabledForPlacement *bool   `json:"disabled_for_placement,omitempty"`
	Builder              *bool   `json:"builder,omitempty"`
	// BuildsProduction and BuildsNonProduction choose which kinds' images
	// a builder builds; a builder builds at least one.
	BuildsProduction    *bool `json:"builds_production,omitempty"`
	BuildsNonProduction *bool `json:"builds_non_production,omitempty"`
	// ScansProduction and ScansNonProduction choose which kinds' images
	// a builder scans; both off scans nothing there.
	ScansProduction    *bool `json:"scans_production,omitempty"`
	ScansNonProduction *bool `json:"scans_non_production,omitempty"`
	// ParallelBuilds sets how many builds a builder runs at once (1 to
	// 16); they share its BuildKit memory and CPU caps.
	ParallelBuilds *int `json:"parallel_builds,omitempty" minimum:"1" maximum:"16"`
	// BaseDomain is a domain like up.example.dev with a wildcard DNS
	// record pointing at the server (or its tunnel); "" removes it.
	BaseDomain *string `json:"base_domain,omitempty" maxLength:"253"`
	// Tunnel sends a direct server's domains through the Cloudflare tunnel
	// Dock runs for it, as if it were installed in tunnel mode: its
	// generated hostnames get records to the tunnel, and new domains are
	// told to point there. False sends it back to its public IP. No new
	// install either way (ADR 0036).
	Tunnel *bool `json:"tunnel,omitempty"`
	// Shell turns root shells on the server on or off for operators;
	// off ends the ones open there.
	Shell *bool `json:"shell,omitempty"`
	// Orgs limits the server to the organizations with these slugs, none
	// when empty; AllOrgs opens it to every one. What an organization
	// runs there stays when it no longer may use it.
	Orgs    *[]string `json:"orgs,omitempty"`
	AllOrgs *bool     `json:"all_orgs,omitempty"`
}
