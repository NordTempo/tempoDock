package apitypes

import "time"

// DomainStatus is a domain's DNS and certificate progress.
type DomainStatus string

// Domain statuses: added → waiting_for_dns → issuing_certificate → active,
// or error with a reason.
const (
	DomainAdded              DomainStatus = "added"
	DomainWaitingForDNS      DomainStatus = "waiting_for_dns"
	DomainIssuingCertificate DomainStatus = "issuing_certificate"
	DomainActive             DomainStatus = "active"
	DomainError              DomainStatus = "error"
)

// DNSRecord is a record the user must create for a domain to work.
type DNSRecord struct {
	Type  string `json:"type" enum:"A,AAAA,CNAME,TXT"`
	Name  string `json:"name"`
	Value string `json:"value"`
}

// Domain is a public hostname routed to a service.
type Domain struct {
	Hostname string `json:"hostname"`
	// URL is where the domain serves: https://, or http:// when the
	// server has TLS disabled.
	URL          string       `json:"url" example:"https://shop.example.com"`
	Project      string       `json:"project"`
	Environment  string       `json:"environment"`
	Service      string       `json:"service"`
	Generated    bool         `json:"generated"`
	RedirectTo   string       `json:"redirect_to,omitempty"`
	Status       DomainStatus `json:"status" enum:"added,waiting_for_dns,issuing_certificate,active,error"`
	StatusReason string       `json:"status_reason,omitempty"`
	// DNSRecords are the records to create; any one of them is enough.
	// Empty for generated domains under their server's base domain
	// (covered by its wildcard record).
	DNSRecords []DNSRecord `json:"dns_records"`
	// CheckedAt is when the daemon last checked the domain's DNS and
	// certificate, and ResolvedIPs what the hostname resolved to then.
	// Unset until the running daemon has checked it; active domains aren't
	// checked again.
	CheckedAt   *time.Time `json:"checked_at,omitempty"`
	ResolvedIPs []string   `json:"resolved_ips,omitempty"`
	// Private says the hostname resolves to private addresses only. Where
	// the server answers at one (any status but waiting_for_dns), it works
	// on that network and nowhere else.
	Private bool `json:"private,omitempty"`
	// LocalIP is the server's address on its own network, for a private
	// hostname that names another one.
	LocalIP   string    `json:"local_ip,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	// Verified says the service's org holds the hostname (ADR 0042): it
	// proved control with Verification, or needed no proof (generated,
	// under the server's base domain, from Cloudflare, or added by an
	// operator). Only verified domains are routed and get certificates.
	Verified bool `json:"verified"`
	// Verification is the TXT record that proves control, set while the
	// domain isn't verified. The daemon looks for it with every check.
	Verification *DNSRecord `json:"verification,omitempty"`
	// DNS is set for a domain Dock routes through its server's Cloudflare
	// tunnel (added from Cloudflare, ADR 0036): how far it is. Only in a
	// service's domain list and domain changes.
	DNS *DomainDNS `json:"dns,omitempty"`
	// Certificate is set while the domain is served with a certificate
	// its org uploaded (ADR 0112) instead of one Dock gets itself.
	Certificate *DomainCertificate `json:"certificate,omitempty"`
	// Paths go to other services than the domain's own (or to that one
	// under a path that does). Only in a service's domain list, a
	// project's overview and domain events.
	Paths []DomainPath `json:"paths,omitempty"`
}

// HomeOnly says the domain reaches its server from the server's own
// network and from nowhere else.
func (d Domain) HomeOnly() bool {
	return d.Private && (d.Status == DomainActive || d.Status == DomainIssuingCertificate || d.Status == DomainError)
}

// DomainPath is a path of a domain that goes to another service, with
// everything under it: /api also takes /api/users, never /apix. The
// longest path that fits a request wins; the domain's own service gets the
// rest.
type DomainPath struct {
	Hostname string `json:"hostname"`
	Path     string `json:"path" example:"/api"`
	URL      string `json:"url" example:"https://shop.example.com/api"`
	// Service is empty when it is of a project the caller can't see.
	Service string `json:"service"`
	// OtherProject says that Service and the domain are of different
	// projects. The names of both follow, of those the caller can see.
	OtherProject      bool   `json:"other_project,omitempty"`
	Project           string `json:"project,omitempty"`
	Environment       string `json:"environment,omitempty"`
	DomainProject     string `json:"domain_project,omitempty"`
	DomainEnvironment string `json:"domain_environment,omitempty"`
	// Running is whether Service is up; while it isn't, the path answers
	// 503. A sleeping one is, as a visit wakes it.
	Running bool `json:"running"`
	// StripPrefix has the service get the URL without the path in front
	// (/users for /api/users), which X-Forwarded-Prefix then names.
	StripPrefix bool `json:"strip_prefix"`
	// DomainService is the service the domain belongs to.
	DomainService string       `json:"domain_service"`
	DomainStatus  DomainStatus `json:"domain_status" enum:"added,waiting_for_dns,issuing_certificate,active,error"`
	// DomainPrivate is the domain's Private.
	DomainPrivate bool `json:"domain_private,omitempty"`
	// Access is who can open the path: as its service says, or as the
	// domain's does when that one has no protection.
	Access    AccessMode `json:"access" enum:"public,password,login"`
	CreatedAt time.Time  `json:"created_at"`
}

// To names the service the path goes to: "api", or "site in
// blog/production" when that is another project's.
func (p DomainPath) To() string { return p.place(p.Service, p.Project, p.Environment) }

// Of names the service the domain belongs to, as To does.
func (p DomainPath) Of() string {
	return p.place(p.DomainService, p.DomainProject, p.DomainEnvironment)
}

func (p DomainPath) place(service, project, environment string) string {
	switch {
	case !p.OtherProject:
		return service
	case service == "":
		return "a service in another project"
	}
	return service + " in " + project + "/" + environment
}

// SetPathRequest sends a path of another service's domain to a service.
type SetPathRequest struct {
	Hostname    string `json:"hostname" maxLength:"253" doc:"A domain of a service in the same environment, or in another project whose environment is on the same server and where you can deploy too"`
	Path        string `json:"path" maxLength:"250" example:"/api" doc:"Takes everything under it too. Letters, digits and - . _ ~ between slashes; case doesn't matter"`
	StripPrefix bool   `json:"strip_prefix,omitempty" doc:"Give the service the URL without the path in front"`
	Move        bool   `json:"move,omitempty" doc:"Take the path from the service it goes to; without it a path that goes to another service is refused (hostname_taken)"`
}

// PathChange is the result of setting a path. Release is set when the
// service had to be redeployed to publish its port.
type PathChange struct {
	Path    DomainPath `json:"path"`
	Release *Release   `json:"release,omitempty"`
}

// AddDomainRequest adds a hostname to a service.
type AddDomainRequest struct {
	Hostname   string `json:"hostname" maxLength:"253"`
	RedirectTo string `json:"redirect_to,omitempty" doc:"Permanently redirect to this hostname instead of proxying"`
	// Cloudflare adds a hostname in a zone a Cloudflare connection
	// manages and has Dock set up all it needs: a route through the
	// server's tunnel (created or adopted if Dock runs none) and its
	// proxied CNAME. On a direct server the tunnel serves such domains next
	// to the public IP (ADR 0036).
	Cloudflare bool `json:"cloudflare,omitempty"`
	// DNS adds a hostname from any connected zone (ADR
	// 2026-12-16-dns-providers): a Cloudflare zone's as Cloudflare does,
	// another provider's with A/AAAA records to the server's addresses.
	DNS bool `json:"dns,omitempty"`
}

// DomainChange is the result of adding a domain. Release is set when the
// service had to be redeployed to publish its port.
type DomainChange struct {
	Domain  Domain   `json:"domain"`
	Release *Release `json:"release,omitempty"`
}

// AddressUse is a variable that gets a service's address
// (DOCK_PUBLIC_DOMAIN), directly or through other variables. A release
// keeps the address it was made with, so after a domain change the
// variable is stale until its service is redeployed.
type AddressUse struct {
	// Service runs with the variable, and Of is the service whose address
	// it gets. Often they are the same.
	Service  string `json:"service"`
	Variable string `json:"variable" example:"BETTER_AUTH_URL"`
	Of       string `json:"of"`
	// Address is what the next deploy gets. Empty when Of has no domain
	// left: that deploy fails until it has one, or the variable changes.
	Address string `json:"address,omitempty" example:"shop.example.com"`
	// Current says Service runs with that address, and Stale that it still
	// runs with another, which is Running where Dock knows it. Neither while
	// it doesn't run or deploys, or when Dock can't tell.
	Current bool   `json:"current"`
	Stale   bool   `json:"stale"`
	Running string `json:"running,omitempty" example:"shop-boards-k7m2q9x.apps.example.com"`
}

// AccessMode is who can open a service's domains (ADR 0030).
type AccessMode string

// Access modes: anyone, visitors with the password, or members signed in
// to Dock who can read the service.
const (
	AccessPublic   AccessMode = "public"
	AccessPassword AccessMode = "password"
	AccessLogin    AccessMode = "login"
)

// Access is who can open a service's domains. It covers every domain of
// the service, generated ones included; redirects only redirect.
type Access struct {
	Mode AccessMode `json:"mode" enum:"public,password,login"`
	// Username is what visitors type with the password (password mode).
	Username  string     `json:"username,omitempty"`
	UpdatedBy string     `json:"updated_by,omitempty"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
}

// SetAccessRequest changes who can open a service's domains.
type SetAccessRequest struct {
	Mode     AccessMode `json:"mode" enum:"public,password,login"`
	Username string     `json:"username,omitempty" maxLength:"64" doc:"Password mode: the username visitors type"`
	Password string     `json:"password,omitempty" maxLength:"72" doc:"Password mode: at least 12 characters, kept only as a hash. Empty keeps the current password"`
}

// AccessGrantRequest asks to open a login-protected domain as the caller.
type AccessGrantRequest struct {
	Hostname string `json:"hostname" maxLength:"253"`
	// To is the path to open on it, "/" by default.
	To string `json:"to,omitempty" maxLength:"4096"`
	// Path is the `path` the domain's server sent along: a path that goes
	// to another service, whose protection the visitor signs in to.
	Path string `json:"path,omitempty" maxLength:"250"`
	// Nonce is the `n` the domain's server sent the browser to Dock
	// with: the hash of a nonce it left in that browser. The grant then
	// works in that browser only. Empty for a server that sends none.
	Nonce string `json:"nonce,omitempty" maxLength:"43" doc:"The n parameter the service's server sent along; the grant then works only in the browser it came from"`
}

// AccessGrant is where to send the browser to sign in to a protected
// domain: the domain's sign-in callback with a one-minute grant.
type AccessGrant struct {
	URL         string `json:"url"`
	Hostname    string `json:"hostname"`
	Project     string `json:"project"`
	Environment string `json:"environment"`
	Service     string `json:"service"`
}

// DomainStaging is a staged domain addition or removal. A generated domain
// to add has no hostname yet; a path of a domain is a hostname with a path,
// shop.example.com/api.
type DomainStaging struct {
	Service     string       `json:"service"`
	Hostname    string       `json:"hostname,omitempty"`
	Action      ChangeAction `json:"action" enum:"add,remove"`
	Generated   bool         `json:"generated,omitempty"`
	RedirectTo  string       `json:"redirect_to,omitempty"`
	StripPrefix bool         `json:"strip_prefix,omitempty"`
}

// DomainRef names a staged domain change of a service; an empty hostname
// is a generated domain still to be generated.
type DomainRef struct {
	Service  string `json:"service"`
	Hostname string `json:"hostname,omitempty"`
}
