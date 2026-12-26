package core

import (
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/relconfig"
)

func TestHealthCheckSettingsValidation(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	tests := []struct {
		name string
		req  apitypes.UpdateServiceRequest
		ok   bool
	}{
		{"interval off", apitypes.UpdateServiceRequest{HealthCheckIntervalSeconds: new(-1)}, true},
		{"interval max", apitypes.UpdateServiceRequest{HealthCheckIntervalSeconds: new(3600)}, true},
		{"interval below off", apitypes.UpdateServiceRequest{HealthCheckIntervalSeconds: new(-2)}, false},
		{"interval too long", apitypes.UpdateServiceRequest{HealthCheckIntervalSeconds: new(3601)}, false},
		{"probe timeout max", apitypes.UpdateServiceRequest{HealthCheckProbeTimeoutSeconds: new(300)}, true},
		{"probe timeout negative", apitypes.UpdateServiceRequest{HealthCheckProbeTimeoutSeconds: new(-1)}, false},
		{"probe timeout too long", apitypes.UpdateServiceRequest{HealthCheckProbeTimeoutSeconds: new(301)}, false},
		{"retries max", apitypes.UpdateServiceRequest{HealthCheckRetries: new(100)}, true},
		{"retries too many", apitypes.UpdateServiceRequest{HealthCheckRetries: new(101)}, false},
		{"start period max", apitypes.UpdateServiceRequest{HealthCheckStartPeriodSeconds: new(3600)}, true},
		{"start period negative", apitypes.UpdateServiceRequest{HealthCheckStartPeriodSeconds: new(-1)}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := h.c.UpdateService(h.ctx, testSystem, web, tt.req)
			if tt.ok != (err == nil) || (err != nil && CodeOf(err) != apitypes.CodeValidation) {
				t.Fatalf("ok = %v, err = %v", tt.ok, err)
			}
		})
	}
	if _, err := h.c.CreateService(h.ctx, testSystem, web.Env(), apitypes.CreateServiceRequest{Name: "api", HealthCheckRetries: 101}); CodeOf(err) != apitypes.CodeValidation {
		t.Fatalf("create with 101 retries: %v", err)
	}
}

// A staged health check setting shows as a change, can be discarded, and
// once applied reaches the new release's container.
func TestStagedHealthCheckSetting(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{Port: 3000})
	h.deploy(web, "app:1")

	if _, err := h.c.UpdateService(h.ctx, testSystem, web, apitypes.UpdateServiceRequest{HealthCheckIntervalSeconds: new(10)}); err != nil {
		t.Fatal(err)
	}
	pending, err := h.c.GetChanges(h.ctx, testSystem, web.Env(), false)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending.Settings) != 1 || pending.Settings[0] != (apitypes.SettingChange{Service: "web", Field: "health_check_interval_seconds", Old: "0", New: "10"}) {
		t.Fatalf("staged: %+v", pending.Settings)
	}
	discarded, err := h.c.DiscardChanges(h.ctx, testSystem, web.Env(), apitypes.DiscardChangesRequest{
		Settings: []apitypes.SettingRef{{Service: "web", Field: "health_check_interval_seconds"}},
	})
	if err != nil || discarded.Count != 0 {
		t.Fatalf("discard: %+v, %v", discarded, err)
	}

	if _, err := h.c.UpdateService(h.ctx, testSystem, web, apitypes.UpdateServiceRequest{HealthCheckIntervalSeconds: new(10), Apply: true}); err != nil {
		t.Fatal(err)
	}
	rels, err := h.c.ListReleases(h.ctx, testSystem, web, 10)
	if err != nil || len(rels) != 2 {
		t.Fatalf("a health check change needs a release: %d, %v", len(rels), err)
	}
	h.wait(web, rels[0].Number)
	svc, err := h.c.GetService(h.ctx, testSystem, web)
	if err != nil || svc.HealthCheckIntervalSeconds != 10 {
		t.Fatalf("live interval = %d, %v", svc.HealthCheckIntervalSeconds, err)
	}
	spec, ok := h.rt.Spec(h.ctr(web, rels[0].Number))
	if !ok || spec.Health == nil || spec.Health.Interval != 10*time.Second || spec.Health.Port != 3000 {
		t.Fatalf("container health: %+v", spec.Health)
	}
}

func TestResolveConfigHealthCheckDefaults(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{HealthCheckTimeoutSeconds: 45})
	ss, err := h.c.serviceFor(h.ctx, testSystem, web, apitypes.ScopeRead, "testing")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := h.c.resolveConfig(h.ctx, h.store.Queries, ss, nil, h.c.liveVars(h.store.Queries, ss.envScope))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.HealthCheckInterval != 30 || cfg.HealthCheckProbeTimeout != 5 || cfg.HealthCheckRetries != 3 || cfg.HealthCheckStartPeriod != 45 {
		t.Fatalf("defaults: %+v", cfg)
	}

	// dock.toml wins over the service's settings.
	repo := &relconfig.Repo{HealthCheckIntervalSeconds: relconfig.LivenessOff, HealthCheckRetries: 7}
	cfg, err = h.c.resolveConfig(h.ctx, h.store.Queries, ss, repo, h.c.liveVars(h.store.Queries, ss.envScope))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.HealthCheckInterval != relconfig.LivenessOff || cfg.HealthCheckRetries != 7 {
		t.Fatalf("from dock.toml: %+v", cfg)
	}
}
