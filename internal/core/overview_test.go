package core

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/node"
)

// The overview reads a whole project in bulk. Each service must match the
// per-service reads, and carry its active, in-flight and latest releases.
func TestOverviewMatchesPerServiceReads(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{Port: 3000})
	api := h.service("api", apitypes.CreateServiceRequest{Port: 3000})
	if _, err := h.c.AddDomain(h.ctx, testSystem, web, apitypes.AddDomainRequest{Hostname: "shop.example.com"}); err != nil {
		t.Fatal(err)
	}
	h.deploy(web, "web:1")
	h.rt.FailHealthCheck(func(node.ContainerSpec) error { return errors.New("not ready") })
	failed := h.deploy(web, "web:2")
	h.rt.FailHealthCheck(nil)
	release := h.rt.HoldHealthChecks()
	defer release()
	inFlight, err := h.c.DeployImage(h.ctx, testSystem, api, apitypes.DeployImageRequest{Image: "api:1"})
	if err != nil {
		t.Fatal(err)
	}

	// The domain checker moves the domain on from "added" in the
	// background; let it settle so both reads below see the same status.
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		ds, err := h.c.ListDomains(h.ctx, testSystem, web)
		if err != nil {
			t.Fatal(err)
		}
		if len(ds) == 1 && ds[0].Status != apitypes.DomainAdded {
			break
		}
	}

	ov, err := h.c.Overview(h.ctx, testSystem, "shop")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]apitypes.ServiceOverview{}
	for _, so := range ov.Environments[0].Services {
		got[so.Service.Name] = so
	}

	w := got["web"]
	if w.ActiveRelease == nil || w.ActiveRelease.Number != 1 || w.Deploying != nil {
		t.Fatalf("web active %+v, deploying %+v", w.ActiveRelease, w.Deploying)
	}
	if l := w.LatestRelease; l == nil || l.Number != failed.Number || l.Status != apitypes.ReleaseFailed ||
		l.ErrorCode != failed.ErrorCode || l.Error != failed.Error {
		t.Fatalf("web latest %+v, want failed release %d", l, failed.Number)
	}
	a := got["api"]
	if a.ActiveRelease != nil || a.Deploying == nil || a.Deploying.Number != inFlight.Number ||
		a.LatestRelease == nil || a.LatestRelease.Number != inFlight.Number {
		t.Fatalf("api active %+v, deploying %+v, latest %+v", a.ActiveRelease, a.Deploying, a.LatestRelease)
	}

	for _, ref := range []ServiceRef{web, api} {
		svc, err := h.c.GetService(h.ctx, testSystem, ref)
		if err != nil {
			t.Fatal(err)
		}
		domains, err := h.c.ListDomains(h.ctx, testSystem, ref)
		if err != nil {
			t.Fatal(err)
		}
		so := got[ref.Service]
		// Status is live runtime state, not read from the database.
		svc.Status, so.Service.Status = apitypes.ServiceStatus{}, apitypes.ServiceStatus{}
		if !reflect.DeepEqual(so.Service, svc) || !reflect.DeepEqual(so.Domains, domains) {
			t.Fatalf("%s: overview %+v %+v\nper-service %+v %+v", ref.Service, so.Service, so.Domains, svc, domains)
		}
	}
}

// Audit reads filter by project through their own query, carry project and
// environment names, and page backwards.
func TestListAuditFiltersAndPages(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.service("web", apitypes.CreateServiceRequest{})
	if _, err := h.c.CreateProject(h.ctx, testSystem, apitypes.CreateProjectRequest{Name: "blog"}); err != nil {
		t.Fatal(err)
	}

	all, err := h.c.ListAudit(h.ctx, testSystem, AuditFilter{})
	if err != nil {
		t.Fatal(err)
	}
	shop, err := h.c.ListAudit(h.ctx, testSystem, AuditFilter{Project: "shop"})
	if err != nil {
		t.Fatal(err)
	}
	var want []apitypes.AuditEvent
	for _, e := range all {
		if e.Project == "shop" {
			want = append(want, e)
		}
	}
	if len(want) == 0 || len(want) == len(all) || !reflect.DeepEqual(shop, want) {
		t.Fatalf("shop events %+v, want %+v (of %d)", shop, want, len(all))
	}
	named := false
	for _, e := range shop {
		named = named || e.Environment == "production"
	}
	if !named {
		t.Fatalf("no shop event names its environment: %+v", shop)
	}

	page, err := h.c.ListAudit(h.ctx, testSystem, AuditFilter{Before: all[0].ID, Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(page) != 1 || page[0].ID != all[1].ID {
		t.Fatalf("page before %d = %+v, want event %d", all[0].ID, page, all[1].ID)
	}
}

// The overview's last failed deploy outlives a rollback and clears once a
// later deploy succeeds.
func TestOverviewLastFailedDeploy(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{Port: 3000, HealthCheckPath: "/healthz"})
	h.deploy(web, "app:1")
	h.rt.FailHealthCheck(func(s node.ContainerSpec) error {
		if strings.HasSuffix(s.Name, "_r2") {
			return errors.New("GET /healthz: 500")
		}
		return nil
	})
	lastFailed := func() *apitypes.ReleaseSummary {
		t.Helper()
		o, err := h.c.Overview(h.ctx, testSystem, "shop")
		if err != nil {
			t.Fatal(err)
		}
		return o.Environments[0].Services[0].LastFailedDeploy
	}
	if f := lastFailed(); f != nil {
		t.Fatalf("before a failure: %+v", f)
	}
	if r := h.deploy(web, "app:bad"); r.Status != apitypes.ReleaseFailed {
		t.Fatalf("r2 = %s", r.Status)
	}
	if f := lastFailed(); f == nil || f.Number != 2 {
		t.Fatalf("after r2 failed: %+v", f)
	}
	rb, err := h.c.Rollback(h.ctx, testSystem, web, 1)
	if err != nil {
		t.Fatal(err)
	}
	h.wait(web, rb.Number)
	if f := lastFailed(); f == nil || f.Number != 2 {
		t.Fatalf("after a rollback: %+v", f)
	}
	h.deploy(web, "app:2")
	if f := lastFailed(); f != nil {
		t.Fatalf("after a good deploy: %+v", f)
	}
}
