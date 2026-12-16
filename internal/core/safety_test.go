package core

import (
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/egress"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Project "a" env "b-c" and project "a-b" env "c" once shared the Docker
// network "dock-a-b-c" (and container and volume names), letting one
// project's containers reach the other's.
func TestResourceNamesDontCollideAcrossProjects(t *testing.T) {
	h := newHarness(t)
	refs := []ServiceRef{{"a", "b-c", "s-v"}, {"a-b", "c", "s-v"}}
	for _, ref := range refs {
		if _, err := h.c.CreateProject(h.ctx, testSystem, apitypes.CreateProjectRequest{Name: ref.Project}); err != nil {
			t.Fatal(err)
		}
		if _, err := h.c.CreateEnvironment(h.ctx, testSystem, ref.Project, apitypes.CreateEnvironmentRequest{Name: ref.Environment}); err != nil {
			t.Fatal(err)
		}
		if _, err := h.c.CreateService(h.ctx, testSystem, ref.Env(), apitypes.CreateServiceRequest{Name: ref.Service}); err != nil {
			t.Fatal(err)
		}
		if _, err := h.c.AddVolume(h.ctx, testSystem, ref, apitypes.AddVolumeRequest{Name: "data", MountPath: "/data"}); err != nil {
			t.Fatal(err)
		}
		if r := h.deploy(ref, "app:1"); r.Status != apitypes.ReleaseActive {
			t.Fatalf("%s: %s %s", ref, r.Status, r.Error)
		}
	}
	a, okA := h.rt.Spec(h.ctr(refs[0], 1))
	b, okB := h.rt.Spec(h.ctr(refs[1], 1))
	if !okA || !okB || a.Name == b.Name {
		t.Fatalf("container names: %q %q", a.Name, b.Name)
	}
	if a.Network == b.Network || a.Mounts[0].Volume == b.Mounts[0].Volume {
		t.Fatalf("shared resources: networks %q %q, volumes %q %q", a.Network, b.Network, a.Mounts[0].Volume, b.Mounts[0].Volume)
	}
}

// A deploy that loaded the service just before it was archived must not
// go live: startRelease re-checks inside its transaction.
func TestDeployRacingArchiveIsRefused(t *testing.T) {
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	ss, err := h.c.serviceFor(h.ctx, testSystem, web, apitypes.ScopeDeploy, "deploying")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.ArchiveService(h.ctx, testSystem, web); err != nil {
		t.Fatal(err)
	}
	_, err = h.c.startRelease(h.ctx, testSystem, ss, releaseSpec{source: apitypes.SourceImage, imageRef: "app:1"})
	if CodeOf(err) != apitypes.CodeValidation || !strings.Contains(err.Error(), "archived") {
		t.Fatalf("deploy after archive: %v", err)
	}
	if rels, _ := h.c.ListReleases(h.ctx, testSystem, web, 10); len(rels) != 0 {
		t.Fatalf("releases = %d, want none", len(rels))
	}
}

// Uploads are claimed before they stream to disk: one per service, a few
// per organization, and a small cap per server, so parallel uploads
// can't fill the disk and one organization's never hold every place:
// while its uploads wait on their clients, another organization's goes
// through.
func TestConcurrentUploadsAreLimited(t *testing.T) {
	h := newHarness(t)
	refs := []ServiceRef{h.service("a", apitypes.CreateServiceRequest{}), h.service("b", apitypes.CreateServiceRequest{}), h.service("c", apitypes.CreateServiceRequest{})}
	uploading := func() int {
		h.c.uploadsMu.Lock()
		defer h.c.uploadsMu.Unlock()
		return len(h.c.uploads)
	}
	errs := make(chan error, maxOrgUploads)
	var clients []*io.PipeWriter
	for _, ref := range refs[:maxOrgUploads] {
		pr, pw := io.Pipe()
		clients = append(clients, pw)
		go func() {
			_, err := h.c.DeploySource(h.ctx, testSystem, ref, pr, 1<<20)
			errs <- err
		}()
	}
	deadline := time.Now().Add(5 * time.Second)
	for uploading() < maxOrgUploads {
		if time.Now().After(deadline) {
			t.Fatal("uploads never started")
		}
		time.Sleep(2 * time.Millisecond)
	}

	if _, err := h.c.DeploySource(h.ctx, testSystem, refs[0], strings.NewReader("x"), 1<<20); CodeOf(err) != apitypes.CodeDeployInProgress {
		t.Fatalf("second upload to one service: %v", err)
	}
	if _, err := h.c.DeploySource(h.ctx, testSystem, refs[2], strings.NewReader("x"), 1<<20); CodeOf(err) != apitypes.CodeConflict || !strings.Contains(err.Error(), "of this organization") {
		t.Fatalf("upload over the organization's share: %v", err)
	}
	// Another organization still has a place: its upload is read (and
	// refused for what it is, not for want of a place).
	other, err := h.store.CreateOrg(h.ctx, store.CreateOrgParams{Slug: "other", Name: "Other"})
	if err != nil {
		t.Fatal(err)
	}
	them := System.InOrg(other.ID)
	if _, err := h.c.CreateProject(h.ctx, them, apitypes.CreateProjectRequest{Name: "theirs"}); err != nil {
		t.Fatal(err)
	}
	theirs := ServiceRef{"theirs", "production", "web"}
	if _, err := h.c.CreateService(h.ctx, them, theirs.Env(), apitypes.CreateServiceRequest{Name: "web"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.DeploySource(h.ctx, them, theirs, strings.NewReader("not a tar"), 1<<20); err == nil || CodeOf(err) == apitypes.CodeConflict || CodeOf(err) == apitypes.CodeDeployInProgress {
		t.Fatalf("another organization's upload while the first's wait: %v", err)
	}
	// The server's cap is above one organization's share, so it holds.
	if maxConcurrentUploads <= maxOrgUploads {
		t.Fatalf("the server takes %d uploads and one organization %d of them", maxConcurrentUploads, maxOrgUploads)
	}

	for _, pw := range clients {
		_ = pw.CloseWithError(errors.New("client went away"))
	}
	for range clients {
		if err := <-errs; err == nil {
			t.Error("an aborted upload succeeded")
		}
	}
	if n := uploading(); n != 0 {
		t.Fatalf("%d uploads still claimed after they ended", n)
	}
}

// Uploads and build contexts left by a crash are removed on the next
// start; build logs stay.
func TestStartClearsTempFiles(t *testing.T) {
	h := newHarness(t)
	dir := h.opts.Config.DataDir
	leftovers := []string{filepath.Join(dir, "uploads", "abc.tar"), filepath.Join(dir, "builds", "work", "build-123", "main.go")}
	keep := filepath.Join(dir, "builds", "1.log")
	for _, p := range append(leftovers, keep) {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	h.restart()
	for _, p := range leftovers {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s survived the start: %v", p, err)
		}
	}
	if _, err := os.Stat(keep); err != nil {
		t.Errorf("build log removed: %v", err)
	}
}

func TestHostnameValidation(t *testing.T) {
	for host, ok := range map[string]bool{
		"app.example.com": true, "Shop.Example.COM.": true, "x.co": true, "1password.com": true,
		"203.0.113.10": false, "[::1]": false, "::1": false, "10.0.0.1": false, "1.2.3.4.5": false,
		"localhost": false, "app.localhost": false, "intranet": false, "foo.123": false,
	} {
		if _, err := normalizeHostname(host); (err == nil) != ok {
			t.Errorf("normalizeHostname(%q) err = %v, want ok %v", host, err, ok)
		}
	}
}

func TestImageRefValidation(t *testing.T) {
	for ref, ok := range map[string]bool{
		"nginx": true, "nginx:1.27": true, "library/nginx": true, "ghcr.io/acme/app:v1": true,
		"registry.example.com:5000/app": true, "docker.io/traefik/whoami@sha256:" + strings.Repeat("ab", 32): true, "8.8.8.8/app": true,
		// Not a reference at all: refused before a release is made. No
		// image is fine.
		"bad image!!": false, "nginx:": false, "ghcr.io/Acme/App": false, "": true,
		"localhost/app": false, "localhost:5000/app": false, "registry.localhost/app": false,
		"127.0.0.1:5000/app": false, "10.1.2.3/app": false, "192.168.1.5:5000/app": false, "172.16.0.1/app": false,
		"169.254.169.254/app": false, "[::1]:5000/app": false, "[fd00::1]/app": false, "0.0.0.0/app": false,
		// Tailscale addresses, and the platform registry under any address.
		"100.100.1.2:5000/app": false, "100.64.0.1/app": false, "100.128.0.1/app": true,
		"registry.example.org/dock/p1_e2_s3@sha256:abc": false, "Registry.Example.Org/x": false,
		// The operator's allow_private lets pulls reach the LAN too.
		"192.168.50.2:5000/app": true, "[fd00::ec2:254]/app": false,
	} {
		g := &egress.Guard{Private: true, Allow: []netip.Prefix{netip.MustParsePrefix("192.168.50.0/24")}}
		if err := validateImageRef(ref, "registry.example.org", g); (err == nil) != ok {
			t.Errorf("validateImageRef(%q) err = %v, want ok %v", ref, err, ok)
		}
	}
}

// TestPullChecksRegistryAddress checks that an image deploy resolves its
// registry's name before the pull and refuses one that points at this
// server, cloud metadata or the LAN, or that doesn't resolve.
func TestPullChecksRegistryAddress(t *testing.T) {
	h := newHarness(t)
	ss := h.service("web", apitypes.CreateServiceRequest{Image: "nginx"})
	h.dns.setIP("registry.example.com", "203.0.113.20")
	h.dns.setIP("127-0-0-1.nip.example", "127.0.0.1")
	h.dns.setIP("metadata.nip.example", "169.254.169.254")
	h.dns.setIP("nas.nip.example", "192.168.1.10")
	for image, want := range map[string]string{
		"registry.example.com/app:1":       "",
		"127-0-0-1.nip.example:7070/x:y":   "loopback, link-local or cloud metadata",
		"metadata.nip.example/latest:x":    "loopback, link-local or cloud metadata",
		"nas.nip.example:5000/app:1":       "private address (192.168.1.10)",
		"only-on-the-lan.example:5000/a:1": "look up registry only-on-the-lan.example:5000",
	} {
		rel, err := h.c.DeployImage(h.ctx, testSystem, ss, apitypes.DeployImageRequest{Image: image})
		if err != nil {
			t.Fatalf("deploy %s: %v", image, err)
		}
		got := h.wait(ss, rel.Number)
		if want == "" {
			if got.Status != apitypes.ReleaseActive {
				t.Errorf("%s: status %s (%s), want active", image, got.Status, got.Error)
			}
			continue
		}
		if got.Status != apitypes.ReleaseFailed || !strings.Contains(got.Error, want) {
			t.Errorf("%s: status %s, error %q; want failed with %q", image, got.Status, got.Error, want)
		}
		if slices.Contains(h.rt.Ops(), "pull "+image) {
			t.Errorf("%s was pulled", image)
		}
	}
}

// Containers of no active release are reported in one drift entry per
// reconcile, naming a few: a server can't flood the audit log by listing
// many.
func TestStrayContainersAreOneDriftEntry(t *testing.T) {
	h := newHarness(t)
	for i := range 15 {
		h.rt.AddContainer(node.Container{ID: fmt.Sprintf("stray%02d", i), Name: fmt.Sprintf("s%d", i), State: node.StateRunning, Labels: node.Labels{Release: "999"}})
	}
	h.restart()
	d := h.drift()
	if len(d) != 1 || !strings.Contains(d[0].Summary, "15 containers are not part of any active release") || !strings.Contains(d[0].Summary, "and 5 more") {
		t.Fatalf("drift: %+v", d)
	}
}

// Pull tokens are only minted for the deploying project's repositories.
func TestPullAllowed(t *testing.T) {
	ss := svcScope{envScope{store.Project{ID: 12}, store.Environment{ID: 3}}, store.Service{ID: 4}}
	for repo, ok := range map[string]bool{
		"dock/p12_e3_s4": true, "dock/p12_e9_s7": true, // its own, a clone's source
		"dock/p1_e3_s4": false, "dock/p123_e3_s4": false, "dock/p12": false, "other/p12_e3_s4": false,
	} {
		if pullAllowed(ss, repo) != ok {
			t.Errorf("pullAllowed(%q) = %v", repo, !ok)
		}
	}
}

// DNS right but no certificate yet is issuing_certificate, until it has
// been so for certPatience. It runs in a synctest bubble: once
// synctest.Wait returns, the daemon's own domain checker has handled the
// new domain and sleeps on a timer that can't fire while the test runs,
// so it can't overwrite the status between a check and its read.
func TestPendingCertificateIsIssuing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t)
		web := h.service("web", apitypes.CreateServiceRequest{})
		h.rt.SetDomainCheck(func(string) node.DomainCheck { return node.DomainCheck{DNSOK: true} })
		if _, err := h.c.AddDomain(h.ctx, testSystem, web, apitypes.AddDomainRequest{Hostname: "shop.example.com"}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		ss, _ := h.c.serviceFor(h.ctx, testSystem, web, apitypes.ScopeRead, "testing")
		status := func(dnsOK time.Time) string {
			t.Helper()
			ds, err := h.store.ListDomainsByService(h.ctx, ss.svc.ID)
			if err != nil {
				t.Fatal(err)
			}
			h.c.checkDomain(h.ctx, ds[0], &dnsOK)
			ds, _ = h.store.ListDomainsByService(h.ctx, ss.svc.ID)
			return ds[0].Status
		}
		if s := status(time.Time{}); s != string(apitypes.DomainIssuingCertificate) {
			t.Fatalf("pending certificate: %s", s)
		}
		if s := status(time.Now().Add(-certPatience - time.Minute)); s != string(apitypes.DomainError) {
			t.Fatalf("certificate pending too long: %s", s)
		}
	})
}

// waitOp waits until the runtime has seen op.
func (h *harness) waitOp(op string) {
	h.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !slices.Contains(h.rt.Ops(), op) {
		if time.Now().After(deadline) {
			h.t.Fatalf("no %q in ops %v", op, h.rt.Ops())
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// A replaced container keeps its host port until it is really gone: a stop
// that fails (or a drain cut short by a crash) must not hand the port to
// the next release, and the next start cleans the container up.
func TestHostPortHeldUntilContainerRemoved(t *testing.T) {
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{Port: 3000})
	h.deploy(web, "app:1") // port 20000
	h.rt.FailStop(errors.New("stuck"))
	h.deploy(web, "app:2") // port 20001; release 1 won't stop
	h.waitOp("stop " + h.ctr(web, 1))
	h.rt.FailStop(nil)

	if r := h.deploy(web, "app:3"); r.Status != apitypes.ReleaseActive {
		t.Fatalf("release 3: %s %s", r.Status, r.Error)
	}
	if spec, _ := h.rt.Spec(h.ctr(web, 3)); spec.HostPort != 20002 {
		t.Fatalf("release 3 got port %d; 20000 is still bound by release 1", spec.HostPort)
	}

	h.restart()
	h.waitRunning(h.ctr(web, 3))
	h.deploy(web, "app:4")
	if spec, _ := h.rt.Spec(h.ctr(web, 4)); spec.HostPort != 20000 {
		t.Fatalf("release 4 got port %d; release 1's port should be free after recovery", spec.HostPort)
	}
}

// A stateful recreate removes the old container first, so its port is free
// as soon as the new release is live.
func TestStatefulRecreateFreesOldPort(t *testing.T) {
	h := newHarness(t)
	db := h.service("db", apitypes.CreateServiceRequest{Port: 5432})
	if _, err := h.c.AddVolume(h.ctx, testSystem, db, apitypes.AddVolumeRequest{Name: "data", MountPath: "/data"}); err != nil {
		t.Fatal(err)
	}
	h.deploy(db, "postgres:17")
	h.deploy(db, "postgres:17.1")
	// Release 1's port is freed once its container is removed, just after
	// release 2 goes live.
	deadline := time.Now().Add(5 * time.Second)
	for {
		used, err := h.store.ListUsedHostPorts(h.ctx, 1)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(used, 20000) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("release 1's port is still in use: %v", used)
		}
		time.Sleep(2 * time.Millisecond)
	}
	h.deploy(db, "postgres:17.2")
	if spec, _ := h.rt.Spec(h.ctr(db, 3)); spec.HostPort != 20000 {
		t.Fatalf("release 3 got port %d, want release 1's freed 20000", spec.HostPort)
	}
}

// Stopping the daemon never stops app containers or waits on them: an
// in-flight deploy is abandoned and failed by recovery on the next start.
func TestShutdownLeavesContainersAlone(t *testing.T) {
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	h.deploy(web, "app:1")
	defer h.rt.HoldHealthChecks()()
	rel, err := h.c.DeployImage(h.ctx, testSystem, web, apitypes.DeployImageRequest{Image: "app:2"})
	if err != nil {
		t.Fatal(err)
	}
	h.waitStatus(web, rel.Number, apitypes.ReleaseHealthChecking)
	before := len(h.rt.Ops())

	h.c.Close()
	for _, op := range h.rt.Ops()[before:] {
		if strings.HasPrefix(op, "stop ") || strings.HasPrefix(op, "remove ") {
			t.Fatalf("shutdown touched a container: %v", h.rt.Ops()[before:])
		}
	}
	if s := h.status(web, rel.Number); s != apitypes.ReleaseHealthChecking {
		t.Fatalf("abandoned release is %s, want it left for recovery", s)
	}

	h.c = h.start()
	if s := h.status(web, rel.Number); s != apitypes.ReleaseFailed {
		t.Fatalf("after the next start release 2 is %s", s)
	}
	h.waitRunning(h.ctr(web, 1))
}

// A stateful deploy that crashed after starting the new container but
// before saving its ID must not leave two containers on one volume.
func TestRecoveryFindsContainersByLabel(t *testing.T) {
	h := newHarness(t)
	db := h.service("db", apitypes.CreateServiceRequest{})
	if _, err := h.c.AddVolume(h.ctx, testSystem, db, apitypes.AddVolumeRequest{Name: "data", MountPath: "/data"}); err != nil {
		t.Fatal(err)
	}
	h.deploy(db, "postgres:17")
	defer h.rt.HoldHealthChecks()()
	rel, err := h.c.DeployImage(h.ctx, testSystem, db, apitypes.DeployImageRequest{Image: "postgres:18"})
	if err != nil {
		t.Fatal(err)
	}
	h.waitStatus(db, rel.Number, apitypes.ReleaseHealthChecking)
	if err := h.store.SetReleaseContainer(h.ctx, store.SetReleaseContainerParams{ContainerID: "", ID: rel.ID}); err != nil {
		t.Fatal(err)
	}

	h.crash()
	if got := h.rt.Running(); !slices.Equal(got, []string{h.ctr(db, 1)}) {
		t.Fatalf("running = %v, want only release 1", got)
	}
}
