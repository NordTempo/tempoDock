package core

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/access"
	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/node/remote"
	"github.com/NordTempo/tempoDock/internal/store"
)

const pathHost = "shop.example.com"

// shopPaths is a harness with web, which has shop.example.com, and api,
// both live.
func shopPaths(t *testing.T) (h *harness, web, api ServiceRef) {
	h = newHarness(t)
	web, api = h.service("web", apitypes.CreateServiceRequest{Image: "app:1", Port: 8080}), h.service("api", apitypes.CreateServiceRequest{Image: "app:1", Port: 8080})
	h.deploy(web, "app:1")
	h.deploy(api, "app:1")
	if _, err := h.c.AddDomain(h.ctx, testSystem, web, apitypes.AddDomainRequest{Hostname: pathHost}); err != nil {
		t.Fatal(err)
	}
	return h, web, api
}

func (h *harness) setPath(ref ServiceRef, path string) apitypes.PathChange {
	h.t.Helper()
	ch, err := h.c.SetPath(h.ctx, testSystem, ref, apitypes.SetPathRequest{Hostname: pathHost, Path: path})
	if err != nil {
		h.t.Fatal(err)
	}
	return ch
}

// pathRoute is the route of a path of shop.example.com; ok is false when
// its requests fall through to web.
func pathRoute(routes []node.Route, path string) (r node.Route, ok bool) {
	i := slices.IndexFunc(routes, func(r node.Route) bool { return r.Path == path && slices.Contains(r.Hostnames, pathHost) })
	if i < 0 {
		return r, false
	}
	return routes[i], true
}

// A path goes to its own service, which each side lists, until it is
// removed or its domain is; a service without a port gets one.
func TestPathGoesToItsService(t *testing.T) {
	h, web, api := shopPaths(t)
	jobs := h.service("jobs", apitypes.CreateServiceRequest{Image: "app:1"})
	h.deploy(jobs, "app:1")

	if ch := h.setPath(api, "/API/"); ch.Release != nil || ch.Path.Path != "/api" || ch.Path.URL != "https://shop.example.com/api" || ch.Path.Service != "api" || ch.Path.DomainService != "web" {
		t.Fatalf("path = %+v", ch)
	}
	r, ok := pathRoute(h.rt.Routes(), "/api")
	if own := h.routeOf(pathHost); !ok || r.Key != routeKey(h.serviceID(api)) || r.Upstream == own.Upstream || !r.Traffic || r.StripPath {
		t.Fatalf("route = %+v, web's %+v", r, own)
	}
	if _, err := h.c.SetPath(h.ctx, testSystem, api, apitypes.SetPathRequest{Hostname: pathHost, Path: "/api", StripPrefix: true}); err != nil {
		t.Fatal(err)
	}
	if r, _ := pathRoute(h.rt.Routes(), "/api"); !r.StripPath {
		t.Fatal("the path stays on after it was set to be stripped")
	}

	// jobs has no port published: its release is made again with one.
	ch := h.setPath(jobs, "/jobs")
	if ch.Release == nil {
		t.Fatal("jobs wasn't deployed again to publish its port")
	}
	h.wait(jobs, ch.Release.Number)
	if r, ok := pathRoute(h.rt.Routes(), "/jobs"); !ok || r.Stopped != "" || r.Upstream == "" {
		t.Fatalf("jobs' route = %+v (%v)", r, ok)
	}

	ds, _ := h.c.ListDomains(h.ctx, testSystem, web)
	if len(ds) != 1 || len(ds[0].Paths) != 2 || ds[0].Paths[0].Path != "/api" || !ds[0].Paths[0].StripPrefix || ds[0].Paths[1].Service != "jobs" {
		t.Fatalf("web's domains = %+v", ds)
	}
	o, err := h.c.Overview(h.ctx, testSystem, "shop")
	if err != nil || !slices.ContainsFunc(o.Environments[0].Services, func(s apitypes.ServiceOverview) bool {
		return s.Service.Name == "web" && len(s.Domains) == 1 && len(s.Domains[0].Paths) == 2
	}) {
		t.Errorf("the project's overview has no paths: %+v, %v", o.Environments, err)
	}
	if ps, _ := h.c.ListPaths(h.ctx, testSystem, api); len(ps) != 1 || ps[0].Hostname != pathHost || ps[0].Path != "/api" {
		t.Fatalf("api's paths = %+v", ps)
	}

	if err := h.c.RemovePath(h.ctx, testSystem, jobs, pathHost, "/api"); CodeOf(err) != apitypes.CodeNotFound {
		t.Errorf("removing api's path from jobs: %v", err)
	}
	h.setPath(jobs, "/api/jobs")
	if err := h.c.RemovePath(h.ctx, testSystem, jobs, pathHost, "/api/jobs"); err != nil {
		t.Fatal(err)
	}
	if evs, err := h.c.ListAudit(h.ctx, testSystem, AuditFilter{Action: "domain.path_remove"}); err != nil || len(evs) != 1 || !strings.HasSuffix(evs[0].Summary, "/api/jobs, which goes to api now") {
		t.Errorf("removing /api/jobs under api's /api: %+v, %v", evs, err)
	}
	if err := h.c.RemovePath(h.ctx, testSystem, api, pathHost, "/api"); err != nil {
		t.Fatal(err)
	}
	if _, ok := pathRoute(h.rt.Routes(), "/api"); ok {
		t.Error("/api still goes to api")
	}
	if err := h.c.RemoveDomain(h.ctx, testSystem, web, pathHost); err != nil {
		t.Fatal(err)
	}
	if ps, _ := h.c.ListPaths(h.ctx, testSystem, jobs); len(ps) != 0 || h.routed(pathHost) {
		t.Errorf("after its domain went jobs has %+v; routes %+v", ps, h.rt.Routes())
	}
}

// A path never falls through to the domain's service while its own is
// stopped, archived or not deployed yet: it says that one isn't running.
func TestPathOfADownServiceStays(t *testing.T) {
	h, _, api := shopPaths(t)
	never := h.service("never", apitypes.CreateServiceRequest{Image: "app:1"})
	h.setPath(api, "/api")
	h.setPath(never, "/never")
	down := func(path, service string) {
		t.Helper()
		if r, ok := pathRoute(h.rt.Routes(), path); !ok || r.Stopped != service || r.Traffic {
			t.Errorf("%s: %+v (%v), want %s's 503", path, r, ok, service)
		}
	}
	if ps, _ := h.c.ListPaths(h.ctx, testSystem, never); len(ps) != 1 || ps[0].Running {
		t.Errorf("never's path is listed as running: %+v", ps)
	}
	down("/never", "never")
	if _, err := h.c.StopService(h.ctx, testSystem, api); err != nil {
		t.Fatal(err)
	}
	down("/api", "api")
	rel, err := h.c.StartService(h.ctx, testSystem, api)
	if err != nil {
		t.Fatal(err)
	}
	h.wait(api, rel.Number)
	if r, _ := pathRoute(h.rt.Routes(), "/api"); r.Stopped != "" {
		t.Errorf("started again: %+v", r)
	}
	if _, err := h.c.ArchiveService(h.ctx, testSystem, api); err != nil {
		t.Fatal(err)
	}
	down("/api", "api")
}

// A path is as protected as its service, or as the domain when that has
// no protection; a visitor signs in to the one that protects it.
func TestPathProtection(t *testing.T) {
	h, web, api := shopPaths(t)
	docs := h.service("docs", apitypes.CreateServiceRequest{Image: "app:1", Port: 8080})
	h.deploy(docs, "app:1")
	h.setPath(api, "/api")
	h.setPath(docs, "/docs")
	protect := func(ref ServiceRef, req apitypes.SetAccessRequest) {
		t.Helper()
		if _, err := h.c.SetServiceAccess(h.ctx, testSystem, ref, req); err != nil {
			t.Fatal(err)
		}
	}
	accessOf := func(path string) *node.Access {
		r, ok := pathRoute(h.rt.Routes(), path)
		if !ok {
			t.Fatalf("no route for %s", path)
		}
		return r.Access
	}
	if accessOf("/api") != nil || accessOf("/docs") != nil {
		t.Fatal("public services ask for something")
	}
	protect(web, apitypes.SetAccessRequest{Mode: apitypes.AccessPassword, Username: "team", Password: "correct horse battery"})
	if own, a := h.routeOf(pathHost), accessOf("/docs"); a == nil || a.PasswordHash != own.Access.PasswordHash || a.Realm != "" {
		t.Fatalf("/docs on a domain with a password: %+v", a)
	}
	protect(api, apitypes.SetAccessRequest{Mode: apitypes.AccessPassword, Username: "api", Password: "another horse battery"})
	if a := accessOf("/api"); a.Username != "api" || a.Realm != "api" {
		t.Fatalf("/api with a password of its own: %+v", a)
	}
	ds, _ := h.c.ListDomains(h.ctx, testSystem, web)
	if p := ds[0].Paths; p[0].Access != apitypes.AccessPassword || p[1].Access != apitypes.AccessPassword {
		t.Errorf("listed as %+v", p)
	}

	protect(web, apitypes.SetAccessRequest{Mode: apitypes.AccessLogin})
	protect(api, apitypes.SetAccessRequest{Mode: apitypes.AccessLogin})
	webKey, apiKey := h.routeOf(pathHost).Access.Key, accessOf("/api").Key
	if slices.Equal(webKey, apiKey) || !slices.Equal(webKey, accessOf("/docs").Key) {
		t.Fatal("api signs in with its own key, docs with web's")
	}
	ada := h.member("ada@x", map[string]apitypes.Scope{"test": apitypes.ScopeRead})
	for path, want := range map[string]struct {
		key     []byte
		service string
	}{"": {webKey, "web"}, "/api": {apiKey, "api"}, "/docs": {webKey, "web"}} {
		g, err := h.c.GrantAccess(h.ctx, ada, apitypes.AccessGrantRequest{Hostname: pathHost, Path: path, To: path + "/x"})
		if err != nil {
			t.Fatal(err)
		}
		u, _ := url.Parse(g.URL)
		if _, ok := access.Verify(want.key, u.Query().Get("grant"), access.Grant, pathHost, time.Now()); !ok || u.Path != path+access.CallbackPath || g.Service != want.service {
			t.Errorf("signing in at %q: %s for %s, key ok %v", path, g.URL, g.Service, ok)
		}
	}
	if _, err := h.c.GrantAccess(h.ctx, ada, apitypes.AccessGrantRequest{Hostname: pathHost, Path: "/gone"}); CodeOf(err) != apitypes.CodeNotFound {
		t.Errorf("signing in at a path that went: %v", err)
	}
}

func TestSetPathRefuses(t *testing.T) {
	h, web, api := shopPaths(t)
	h.setPath(api, "/api")
	if _, err := h.c.AddDomain(h.ctx, testSystem, web, apitypes.AddDomainRequest{Hostname: "www.example.com", RedirectTo: pathHost}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.CreateEnvironment(h.ctx, testSystem, "shop", apitypes.CreateEnvironmentRequest{Name: "staging"}); err != nil {
		t.Fatal(err)
	}
	staging := ServiceRef{"shop", "staging", "web"}
	if _, err := h.c.CreateService(h.ctx, testSystem, staging.Env(), apitypes.CreateServiceRequest{Name: "web", Image: "app:1"}); err != nil {
		t.Fatal(err)
	}
	org, err := h.store.CreateOrg(h.ctx, store.CreateOrgParams{Slug: "other", Name: "other"})
	if err != nil {
		t.Fatal(err)
	}
	them, theirs := System.InOrg(org.ID), ServiceRef{"theirs", "production", "web"}
	if _, err := h.c.CreateProject(h.ctx, them, apitypes.CreateProjectRequest{Name: "theirs"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.CreateService(h.ctx, them, theirs.Env(), apitypes.CreateServiceRequest{Name: "web", Port: 8080}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.SetPath(h.ctx, them, theirs, apitypes.SetPathRequest{Hostname: pathHost, Path: "/x"}); CodeOf(err) != apitypes.CodeNotFound {
		t.Errorf("a path on another organization's domain: %v", err)
	}
	for name, tc := range map[string]struct {
		ref  ServiceRef
		req  apitypes.SetPathRequest
		code apitypes.ErrorCode
		says string
	}{
		"goes elsewhere":      {web, apitypes.SetPathRequest{Hostname: pathHost, Path: "/API/"}, apitypes.CodeHostnameTaken, "goes to api already"},
		"everything":          {api, apitypes.SetPathRequest{Hostname: pathHost, Path: "/"}, apitypes.CodeValidation, "a path needs a name"},
		"Dock's own":          {api, apitypes.SetPathRequest{Hostname: pathHost, Path: "/_dock/a"}, apitypes.CodeValidation, "Dock's own"},
		"a redirect":          {api, apitypes.SetPathRequest{Hostname: "www.example.com", Path: "/x"}, apitypes.CodeValidation, "redirects to shop.example.com"},
		"a wildcard":          {api, apitypes.SetPathRequest{Hostname: "*.example.com", Path: "/x"}, apitypes.CodeValidation, "wildcard"},
		"no domain":           {api, apitypes.SetPathRequest{Hostname: "nope.example.com", Path: "/x"}, apitypes.CodeNotFound, "not a domain in Dock"},
		"another environment": {staging, apitypes.SetPathRequest{Hostname: pathHost, Path: "/x"}, apitypes.CodeValidation, "in the environment of its domain"},
	} {
		if _, err := h.c.SetPath(h.ctx, testSystem, tc.ref, tc.req); CodeOf(err) != tc.code || !strings.Contains(err.Error(), tc.says) {
			t.Errorf("%s: %v, want %s with %q", name, err, tc.code, tc.says)
		}
	}
	ch, err := h.c.SetPath(h.ctx, testSystem, web, apitypes.SetPathRequest{Hostname: pathHost, Path: "/api", Move: true})
	if err != nil || ch.Path.Service != "web" {
		t.Fatalf("moving it: %+v, %v", ch, err)
	}
	if r, _ := pathRoute(h.rt.Routes(), "/api"); r.Key != routeKey(h.serviceID(web)) {
		t.Errorf("after the move /api is %+v", r)
	}
}

// A path's requests count for the service that got them, and a server
// can't have them count for a service that has no path there.
func TestPathTraffic(t *testing.T) {
	h, web, api := shopPaths(t)
	h.setPath(api, "/api")
	if _, err := h.c.AddDomain(h.ctx, testSystem, web, apitypes.AddDomainRequest{Hostname: "www.example.com"}); err != nil {
		t.Fatal(err)
	}
	key := routeKey(h.serviceID(api))
	base := time.Date(2031, 1, 1, 10, 1, 0, 0, time.UTC)
	h.trafficTick(newCollector(), base,
		node.HostTraffic{Host: pathHost, Requests: 5},
		node.HostTraffic{Host: pathHost, Key: key, Requests: 3, Status: [4]uint64{2, 0, 0, 1}},
		node.HostTraffic{Host: "www.example.com", Key: key, Requests: 50},
		node.HostTraffic{Host: pathHost, Key: "s999", Requests: 70},
	)
	for ref, want := range map[ServiceRef]int64{web: 5, api: 3} {
		got, err := h.c.ServiceTraffic(h.ctx, testSystem, ref, TrafficQuery{Range: apitypes.TrafficRange24h})
		if err != nil || got.Totals.Requests != want {
			t.Errorf("%s = %+v, %v; want %d requests", ref, got.Totals, err, want)
		}
	}
}

// A page of a path counts in the analytics of the domain's site, as the
// service and release that served it.
func TestPathAnalytics(t *testing.T) {
	h, web, api := shopPaths(t)
	if _, err := h.c.EnableServiceAnalytics(h.ctx, testSystem, web); err != nil {
		t.Fatal(err)
	}
	h.setPath(api, "/api")
	own, r := h.routeOf(pathHost), node.Route{}
	for _, x := range h.rt.Routes() {
		if x.Path == "" && slices.Contains(x.Hostnames, pathHost) {
			own = x
		}
	}
	r, _ = pathRoute(h.rt.Routes(), "/api")
	if len(own.Analytics) != 1 || len(r.Analytics) != 1 {
		t.Fatalf("analytics = %+v and %+v", own.Analytics, r.Analytics)
	}
	site, _, _ := strings.Cut(own.Analytics[0].Tag, ".")
	if got := r.Analytics[0]; !strings.HasPrefix(got.Tag, site+"."+strings.TrimPrefix(r.Key, "s")+".") || got.Script != own.Analytics[0].Script {
		t.Errorf("path's analytics = %+v, the domain's %+v", got, own.Analytics[0])
	}
}

// Moving an environment takes its paths along: the server it left
// forwards them each to its own service, and one too old for paths is
// refused as the target.
func TestPathsMoveWithTheirEnvironment(t *testing.T) {
	p, lab, _, _, _ := movePool(t)
	staging := EnvRef{"shop", "staging"}
	api := p.createService("staging", "api", apitypes.CreateServiceRequest{Image: "app:1", Port: 8080})
	p.deploy(api, "app:1")
	p.setPath(api, "/api")

	labID := p.ids["homelab"]
	p.nodes.add(labID, lab, remote.Hello{Protocol: remote.PathProtocol - 1, Ingress: remote.IngressDirect})
	if _, err := p.c.SetPath(p.ctx, testSystem, api, apitypes.SetPathRequest{Hostname: pathHost, Path: "/v2"}); CodeOf(err) != apitypes.CodeValidation {
		t.Errorf("a path on an older server: %v", err)
	}
	p.nodes.add(labID, lab, remote.Hello{Protocol: remote.Protocol, Ingress: remote.IngressDirect})

	if _, err := p.c.MoveEnvironment(p.ctx, testSystem, staging, apitypes.MoveEnvironmentRequest{To: p.ids2name("cp")}); err != nil {
		t.Fatal(err)
	}
	if m := p.waitMove(staging); m.Status != apitypes.MoveSucceeded {
		t.Fatalf("move = %+v", m)
	}
	if err := p.c.applyRoutes(p.ctx, labID); err != nil {
		t.Fatal(err)
	}
	fwd, ok := pathRoute(lab.Routes(), "/api")
	own, _ := pathRoute(lab.Routes(), "")
	if !ok || fwd.Stopped != "" || !fwd.Hold || fwd.Upstream == own.Upstream {
		t.Errorf("homelab's /api = %+v, web's %+v", fwd, own)
	}
	cpWeb, _ := pathRoute(p.rt.Routes(), "")
	if r, ok := pathRoute(p.rt.Routes(), "/api"); !ok || r.Stopped != "" || r.Hold != cpWeb.Hold || r.Upstream == cpWeb.Upstream {
		t.Errorf("cp's /api = %+v (%v), web's %+v", r, ok, cpWeb)
	}

	// A path added since goes to its service through homelab too, which
	// had nothing of docs to forward.
	docs := p.createService("staging", "docs", apitypes.CreateServiceRequest{Image: "app:1", Port: 8080})
	p.deploy(docs, "app:1")
	p.setPath(docs, "/docs")
	r, ok := pathRoute(lab.Routes(), "/docs")
	if !ok || r.Stopped != "" || r.Upstream == own.Upstream || r.Upstream == fwd.Upstream {
		t.Errorf("homelab's /docs = %+v (%v)", r, ok)
	}
	if err := p.c.RemovePath(p.ctx, testSystem, docs, pathHost, "/docs"); err != nil {
		t.Fatal(err)
	}
	if r, ok := pathRoute(lab.Routes(), "/docs"); ok {
		t.Errorf("homelab still has the removed /docs: %+v", r)
	}

	p.nodes.add(labID, lab, remote.Hello{Protocol: remote.PathProtocol - 1, Ingress: remote.IngressDirect})
	if _, err := p.c.SetPath(p.ctx, testSystem, docs, apitypes.SetPathRequest{Hostname: pathHost, Path: "/docs"}); CodeOf(err) != apitypes.CodeValidation {
		t.Errorf("a path while an older server forwards the domain: %v", err)
	}
	if _, err := p.c.MoveEnvironment(p.ctx, testSystem, staging, apitypes.MoveEnvironmentRequest{To: "homelab"}); CodeOf(err) != apitypes.CodeValidation || !strings.Contains(err.Error(), "too old for the paths") {
		t.Errorf("moving back to an older server: %v", err)
	}
}

// When the release that would publish a service's port fails, its path
// says the service isn't running instead of leaving requests to web.
func TestPathOfAFailedPublish(t *testing.T) {
	h, _, _ := shopPaths(t)
	jobs := h.service("jobs", apitypes.CreateServiceRequest{Image: "app:1"})
	h.deploy(jobs, "app:1")
	h.rt.FailStart(errors.New("exited with code 1"))
	ch := h.setPath(jobs, "/jobs")
	if ch.Release == nil || ch.Path.Running {
		t.Fatalf("path = %+v", ch)
	}
	h.wait(jobs, ch.Release.Number)
	if r, ok := pathRoute(h.rt.Routes(), "/jobs"); !ok || r.Stopped != "jobs" {
		t.Errorf("/jobs = %+v (%v)", r, ok)
	}
}

// A path that is there can change on a domain that has as many as it may.
func TestPathsAreCapped(t *testing.T) {
	h, _, api := shopPaths(t)
	for i := range maxDomainPaths {
		h.setPath(api, fmt.Sprintf("/p%d", i))
	}
	if _, err := h.c.SetPath(h.ctx, testSystem, api, apitypes.SetPathRequest{Hostname: pathHost, Path: "/more"}); CodeOf(err) != apitypes.CodeConflict {
		t.Errorf("one more path: %v", err)
	}
	if ch, err := h.c.SetPath(h.ctx, testSystem, api, apitypes.SetPathRequest{Hostname: pathHost, Path: "/p7", StripPrefix: true}); err != nil || !ch.Path.StripPrefix {
		t.Errorf("changing one of them: %+v, %v", ch, err)
	}
}
