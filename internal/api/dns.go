package api

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core"
)

// DNSInput addresses a DNS connection of the org or, with platform, the
// platform's.
type DNSInput struct {
	DNS string `path:"dns" doc:"DNS connection name"`
	CloudflarePlatform
}

// registerDNS registers the endpoints of DNS connections besides
// Cloudflare (ADR 2026-12-16-dns-providers), shaped like Cloudflare's:
// the org's, for its admins, or with platform=true the platform's, for
// operators.
func registerDNS(s *Server, a huma.API) {
	tags := []string{"dns"}
	const one = Prefix + "/dns/{dns}"
	const who = " Organization admins; operators for the platform's."
	authed(s, a, huma.Operation{
		OperationID: "list-dns", Method: http.MethodGet, Path: Prefix + "/dns",
		Summary: "List DNS connections", Tags: tags,
		Description: "The organization's own connections to DNS providers (Hetzner, Route 53, DigitalOcean, OVH, Porkbun; with platform, the platform's), their zones and how many domains' records Dock keeps with each. Credentials are never returned." + who,
	}, func(ctx context.Context, actor core.Actor, in *CloudflarePlatform) (*out[[]apitypes.DNSConnection], error) {
		return reply(s.core.ListDNS(ctx, actor, in.Platform))
	})
	authed(s, a, huma.Operation{
		OperationID: "create-dns", Method: http.MethodPost, Path: Prefix + "/dns",
		Summary: "Add a DNS connection", Tags: tags, DefaultStatus: http.StatusCreated,
		Description: "Dock signs in with the credentials and lists the zones before saving them, so a mistake fails here (400, saying what to fix); zones whose records it can't read are left out. " +
			"With one, `dns: true` on a new domain points it at its server's addresses, and a base domain in its zones (platform connections) gets a wildcard certificate. " +
			"A platform connection may be shared: organizations' domains may then use its zones." + who,
	}, func(ctx context.Context, actor core.Actor, in *struct {
		CloudflarePlatform
		Body apitypes.CreateDNSConnectionRequest
	}) (*out[apitypes.DNSConnection], error) {
		return reply(s.core.AddDNS(ctx, actor, in.Platform, in.Body))
	})
	authed(s, a, huma.Operation{
		OperationID: "update-dns", Method: http.MethodPatch, Path: one,
		Summary: "Give a DNS connection new credentials, or share it", Tags: tags,
		Description: "New credentials are checked like new ones; its zones are listed again and its failed records tried again. " +
			"shared (platform connections only) lets organizations' domains use its zones." + who,
	}, func(ctx context.Context, actor core.Actor, in *struct {
		DNSInput
		Body apitypes.UpdateDNSConnectionRequest
	}) (*out[apitypes.DNSConnection], error) {
		return reply(s.core.UpdateDNS(ctx, actor, in.Platform, in.DNS, in.Body))
	})
	authed(s, a, huma.Operation{
		OperationID: "refresh-dns", Method: http.MethodPost, Path: one + "/refresh",
		Summary: "List a DNS connection's zones again", Tags: tags,
		Description: "After zones were added or taken away at the provider, or a permission was fixed; its failed records are tried again." + who,
	}, func(ctx context.Context, actor core.Actor, in *DNSInput) (*out[apitypes.DNSConnection], error) {
		return reply(s.core.RefreshDNS(ctx, actor, in.Platform, in.DNS))
	})
	authed(s, a, huma.Operation{
		OperationID: "remove-dns", Method: http.MethodDelete, Path: one,
		Summary: "Remove a DNS connection", Tags: tags, DefaultStatus: http.StatusNoContent,
		Description: "Its domains' records move to another connection that holds their zone; Dock forgets the rest, whose records stay at the provider." + who,
	}, func(ctx context.Context, actor core.Actor, in *DNSInput) (*struct{}, error) {
		return nil, s.core.RemoveDNS(ctx, actor, in.Platform, in.DNS)
	})
	authed(s, a, huma.Operation{
		OperationID: "list-dns-zones", Method: http.MethodGet, Path: Prefix + "/dns/zones",
		Summary: "List every zone domains can be added from", Tags: tags,
		Description: "The zones of the organization's own connections and of those the platform shares, Cloudflare's and other providers', one per name, for `dns: true` on a new domain. Scope: deploy.",
	}, func(ctx context.Context, actor core.Actor, _ *struct{}) (*out[[]apitypes.DNSZone], error) {
		return reply(s.core.ListDNSZones(ctx, actor))
	})
	authed(s, a, huma.Operation{
		OperationID: "retry-dns", Method: http.MethodPost, Path: Prefix + "/dns/retry",
		Summary: "Retry failed DNS changes", Tags: tags,
		Description: "Every domain record and wildcard certificate that failed is tried again, in the background. Operators only.",
	}, func(ctx context.Context, actor core.Actor, _ *struct{}) (*out[apitypes.DNSRetried], error) {
		return reply(s.core.RetryDNS(ctx, actor))
	})
}
