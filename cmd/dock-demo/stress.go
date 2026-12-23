package main

import (
	"crypto/rand"
	"fmt"
	"net/http"
	"strings"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// The stress org's names, each as long as Dock allows (32 characters).
// web/scripts/shots.ts opens its pages by these.
const (
	stressOrg     = "international-customer-platforms"
	stressProject = "customer-subscription-management"
	stressEnv     = "international-acceptance-testing"
	stressService = "payment-gateway-webhook-consumer"
	stressHost    = "payment-gateway-webhooks.international-acceptance.customer-platforms.example.com"
)

// stress adds an org whose every value is as long as real ones get: ten
// admins with long emails, long names, images, domains and reasons. The
// UI's checks open its pages to see that nothing is wider than its
// place. Only -seed makes it, never the public demo.
func (s *seeder) stress() {
	s.call(http.MethodPost, "/orgs", apitypes.CreateOrgRequest{Slug: stressOrg, Name: "International customer platforms and partner integrations"}, nil)
	was := s.c.org
	s.c.org = stressOrg
	defer func() { s.c.org = was }()

	email := func(name string) string {
		return name + ".featherstonehaugh-cholmondeley@engineering.customer-platforms.example"
	}
	for _, name := range []string{"adelaide", "bartholomew", "clementine", "desdemona", "evangeline", "ferdinand", "guinevere", "hildegard", "ignatius"} {
		s.call(http.MethodPost, "/users", apitypes.CreateUserRequest{
			Email: email(name), Name: strings.ToUpper(name[:1]) + name[1:] + " Featherstonehaugh-Cholmondeley", Password: rand.Text(), Org: stressOrg, Role: apitypes.ScopeAdmin,
		}, nil)
	}
	s.call(http.MethodPost, "/org/invites", apitypes.CreateInviteRequest{Email: email("maximiliana"), Role: apitypes.ScopeDeploy}, nil)
	s.call(http.MethodPost, "/groups", apitypes.CreateGroupRequest{Name: "Payment gateway maintainers and on-call engineers, Europe"}, nil)

	registry := "registry.engineering.customer-platforms.example.com"
	// ghcr.io, as acme's: a deploy looks its registry's host up.
	image := "ghcr.io/" + stressOrg + "/" + stressProject + "/" + stressService
	s.call(http.MethodPut, "/org/environments/"+stressEnv, apitypes.SetOrgEnvironmentRequest{AnyServer: true}, nil)
	s.call(http.MethodPost, "/projects", apitypes.CreateProjectRequest{Name: stressProject, Environments: []string{"production", stressEnv}}, nil)
	s.service(stressProject, "production", apitypes.CreateServiceRequest{Name: stressService, Image: image + ":2026.12.20", Port: 3000})
	s.service(stressProject, stressEnv, apitypes.CreateServiceRequest{Name: stressService, Image: image + ":2026.12.20-acceptance", Port: 3000, StartCommand: "node --enable-source-maps dist/consumers/payment-gateway-webhooks.js --concurrency 16"})
	for i := range 12 {
		s.service(stressProject, stressEnv, apitypes.CreateServiceRequest{Name: fmt.Sprintf("subscription-renewal-worker-%02d", i+1), Image: image + ":2026.12.20-acceptance"})
	}
	path := svc(stressProject, stressEnv, stressService)
	s.deploy(svc(stressProject, "production", stressService), image+":2026.12.20")
	s.deploy(path, image+":2026.12.20-acceptance")
	s.deploy(path, image+"@sha256:"+strings.Repeat("4f9c2ab17de0", 6)[:64])

	s.call(http.MethodPatch, "/projects/"+stressProject+"/environments/"+stressEnv+"/variables", apitypes.SetVariablesRequest{
		Service: stressService, Apply: true,
		Set: map[string]string{"PAYMENT_GATEWAY_WEBHOOK_SIGNATURE_VERIFICATION_PUBLIC_KEY": strings.Repeat("MIIBIjANBgkq", 20)},
	}, nil)
	s.call(http.MethodPut, "/org/variables/INTERNATIONAL_CUSTOMER_PLATFORMS_ERROR_REPORTING_ENDPOINT", apitypes.SetOrgVariableRequest{Value: "https://" + registry + "/errors"}, nil)
	s.call(http.MethodPost, path+"/domains", apitypes.AddDomainRequest{Hostname: stressHost}, nil)
	s.call(http.MethodPut, path+"/analytics", nil, nil)
	s.call(http.MethodPost, path+"/uptime-checks", apitypes.AddUptimeCheckRequest{URL: "https://" + stressHost + "/internal/health/dependencies/payment-gateway?verbose=true&timeout=10", IntervalSeconds: 60}, nil)
	s.call(http.MethodPost, path+"/volumes", apitypes.AddVolumeRequest{Name: "undelivered-webhook-dead-letters", MountPath: "/var/lib/payment-gateway/webhooks/undelivered/dead-letters", Apply: true}, nil)
	s.call(http.MethodPut, path+"/jobs/reconcile-undelivered-payments", apitypes.SetJobRequest{Command: "node --enable-source-maps dist/jobs/reconcile-undelivered-payments.js --since 7d --batch 500", Schedule: "*/15 6-22 * * 1-5", Timezone: "America/Argentina/ComodRivadavia"}, nil)
	s.call(http.MethodPost, path+"/jobs/reconcile-undelivered-payments/runs", nil, nil)

	s.call(http.MethodPut, "/org/registry-credentials/"+registry, apitypes.SetRegistryCredentialRequest{Username: email("payment-gateway-robot"), Password: rand.Text()}, nil)
	s.call(http.MethodPost, "/tokens", apitypes.CreateTokenRequest{Name: "Continuous deployment of the payment gateway's webhook consumer", Scope: apitypes.ScopeDeploy, Project: stressProject, Environment: stressEnv, ExpiresInDays: 90}, nil)
	s.call(http.MethodPost, "/alerts/channels", apitypes.CreateAlertChannelRequest{Name: "payment-gateway-on-call-europe", Kind: apitypes.ChannelEmail, To: []string{email("adelaide"), email("bartholomew"), email("clementine")}}, nil)
	s.call(http.MethodPost, "/status-pages", apitypes.CreateStatusPageRequest{Slug: stressOrg, Title: "International customer platforms and partner integrations"}, nil)
	s.call(http.MethodPost, "/projects/"+stressProject+"/environments/production/lock", apitypes.LockEnvironmentRequest{
		Reason: "Frozen until the payment gateway's new webhook signatures are accepted by every partner in every region",
	}, nil)
}
