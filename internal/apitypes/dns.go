package apitypes

import (
	"fmt"
	"strings"
	"time"
)

// DNSConnection is a connection to a DNS provider other than Cloudflare
// (ADR 2026-12-16-dns-providers): credentials with which Dock adds the
// A/AAAA records of domains from its zones and the DNS-01 records of
// wildcard certificates. The credentials are never returned. Like a
// Cloudflare connection it is the platform's or an org's own.
type DNSConnection struct {
	Name     string      `json:"name" example:"hetzner"`
	Provider DNSProvider `json:"provider" enum:"hetzner,route53,digitalocean,ovh,porkbun"`
	// Shared is set on a platform connection whose zones org domains may
	// use; never on an org's own.
	Shared bool `json:"shared"`
	// Status is invalid once the provider refused the credentials: its
	// records wait for new ones.
	Status       CloudflareStatus `json:"status" enum:"ok,invalid"`
	StatusReason string           `json:"status_reason,omitempty"`
	// Zones are the zones domains can be added from: those the
	// credentials can list and read records of.
	Zones []string `json:"zones"`
	// Records counts the domains whose records Dock keeps with it.
	Records   int64     `json:"records"`
	UpdatedAt time.Time `json:"updated_at"`
	UpdatedBy string    `json:"updated_by"`
	// ZonesAdded, ZonesDropped and DomainsFailed are set only in the
	// answer to new credentials or a refresh, as for Cloudflare.
	ZonesAdded    []string `json:"zones_added,omitempty"`
	ZonesDropped  []string `json:"zones_dropped,omitempty"`
	DomainsFailed []string `json:"domains_failed,omitempty"`
}

// DNSProvider names a DNS provider.
type DNSProvider string

// The DNS providers Dock speaks to besides Cloudflare.
const (
	DNSHetzner      DNSProvider = "hetzner"
	DNSRoute53      DNSProvider = "route53"
	DNSDigitalOcean DNSProvider = "digitalocean"
	DNSOVH          DNSProvider = "ovh"
	DNSPorkbun      DNSProvider = "porkbun"
)

// DNSProviders lists every provider, in the order the CLI and UI show
// them.
var DNSProviders = []DNSProvider{DNSHetzner, DNSRoute53, DNSDigitalOcean, DNSOVH, DNSPorkbun}

// Title is the provider's name as people write it.
func (p DNSProvider) Title() string {
	switch p {
	case DNSHetzner:
		return "Hetzner"
	case DNSRoute53:
		return "Route 53"
	case DNSDigitalOcean:
		return "DigitalOcean"
	case DNSOVH:
		return "OVH"
	case DNSPorkbun:
		return "Porkbun"
	}
	return string(p)
}

// Known reports whether Dock speaks to p.
func (p DNSProvider) Known() bool {
	for _, k := range DNSProviders {
		if k == p {
			return true
		}
	}
	return false
}

// UnknownDNSProvider is the error for a provider Dock doesn't speak to.
func UnknownDNSProvider(p DNSProvider) error {
	names := make([]string, len(DNSProviders))
	for i, k := range DNSProviders {
		names[i] = string(k)
	}
	return fmt.Errorf("unknown DNS provider %q; Dock speaks to %s", p, strings.Join(names, ", "))
}

// DNSCredentials are what a provider signs in with: Token for Hetzner
// and DigitalOcean; KeyID and Secret for Route 53 (access key) and
// Porkbun (API keys); KeyID, Secret and ConsumerKey for OVH (application
// key, application secret, consumer key) with its Endpoint.
type DNSCredentials struct {
	Token       string `json:"token,omitempty" doc:"Hetzner, DigitalOcean: API token with read and write"`
	KeyID       string `json:"key_id,omitempty" doc:"Route 53: access key ID; OVH: application key; Porkbun: API key"`
	Secret      string `json:"secret,omitempty" doc:"Route 53: secret access key; OVH: application secret; Porkbun: secret API key"`
	ConsumerKey string `json:"consumer_key,omitempty" doc:"OVH: consumer key"`
	Endpoint    string `json:"endpoint,omitempty" enum:"ovh-eu,ovh-ca,ovh-us" doc:"OVH: API region, ovh-eu when empty"`
}

// Check reports which credentials p is missing, as an error naming them,
// or that p is unknown.
func (c DNSCredentials) Check(p DNSProvider) error {
	need := func(fields ...string) error {
		var missing []string
		for i := 0; i+1 < len(fields); i += 2 {
			if strings.TrimSpace(fields[i+1]) == "" {
				missing = append(missing, fields[i])
			}
		}
		if len(missing) > 0 {
			return fmt.Errorf("%s needs %s", p.Title(), strings.Join(missing, " and "))
		}
		return nil
	}
	switch p {
	case DNSHetzner, DNSDigitalOcean:
		return need("an API token", c.Token)
	case DNSRoute53:
		return need("an access key ID", c.KeyID, "a secret access key", c.Secret)
	case DNSPorkbun:
		return need("an API key", c.KeyID, "a secret API key", c.Secret)
	case DNSOVH:
		switch c.Endpoint {
		case "", "ovh-eu", "ovh-ca", "ovh-us":
		default:
			return fmt.Errorf("OVH's endpoint is ovh-eu, ovh-ca or ovh-us, not %q", c.Endpoint)
		}
		return need("an application key", c.KeyID, "an application secret", c.Secret, "a consumer key", c.ConsumerKey)
	}
	return UnknownDNSProvider(p)
}

// CreateDNSConnectionRequest adds a DNS connection. Dock checks the
// credentials and lists the zones before saving it.
type CreateDNSConnectionRequest struct {
	Name        string         `json:"name" pattern:"^[a-z0-9]([a-z0-9-]{0,30}[a-z0-9])?$"`
	Provider    DNSProvider    `json:"provider" enum:"hetzner,route53,digitalocean,ovh,porkbun"`
	Credentials DNSCredentials `json:"credentials"`
	// Shared lets org domains use a platform connection's zones; only for
	// the platform's.
	Shared bool `json:"shared,omitempty" doc:"Platform connections only: organizations' domains may use its zones"`
}

// UpdateDNSConnectionRequest gives a DNS connection new credentials,
// checked like new ones, and on a platform connection shares it or stops
// sharing it. Without credentials only Shared changes.
type UpdateDNSConnectionRequest struct {
	Credentials *DNSCredentials `json:"credentials,omitempty"`
	Shared      *bool           `json:"shared,omitempty" doc:"Platform connections only: organizations' domains may use its zones"`
}

// DNSZone is a zone domains can be added from, of any provider
// Cloudflare included: Dock routes a domain from a Cloudflare zone
// through the server's tunnel, and points one from another provider's
// zone at the server's addresses.
type DNSZone struct {
	Name       string `json:"name" example:"example.com"`
	Provider   string `json:"provider" enum:"cloudflare,hetzner,route53,digitalocean,ovh,porkbun"`
	Connection string `json:"connection"`
	Platform   bool   `json:"platform,omitempty" doc:"The platform's zone, shared with organizations, not the organization's own"`
}

// DNSRetried counts the records set to be tried again.
type DNSRetried struct {
	Retried int64 `json:"retried"`
}
