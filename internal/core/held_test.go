package core

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/store"
)

// sourceTar is a small build context.
func sourceTar(body string) *bytes.Buffer {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	_ = tw.WriteHeader(&tar.Header{Name: "server.js", Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg})
	_, _ = tw.Write([]byte(body))
	_ = tw.Close()
	return &buf
}

// heldFiles lists the archives held for requests.
func (h *harness) heldFiles() []string {
	h.t.Helper()
	entries, _ := os.ReadDir(filepath.Join(h.opts.Config.DataDir, "requests"))
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

// TestHeldSourceDeploy: a token's upload into a locked environment is
// checked and kept as a request, a newer upload replaces it, and approving
// deploys the newer one; its archive goes with the request.
func TestHeldSourceDeploy(t *testing.T) {
	t.Parallel()
	h := newRequestHarness(t)
	web := ServiceRef{"shop", "production", "web"}
	_, err := h.c.DeploySource(h.ctx, h.agent, web, sourceTar("v1"), 1<<20)
	first, ok := errors.AsType[*LockedError](err)
	if !ok || first.Request == 0 || len(h.heldFiles()) != 1 {
		t.Fatalf("held: %v, files %v", err, h.heldFiles())
	}
	if rels, _ := h.c.ListReleases(h.ctx, testSystem, web, 10); len(rels) != 0 {
		t.Fatalf("released before approval: %+v", rels)
	}
	_, err = h.c.DeploySource(WithReason(h.ctx, "v2 fixes it"), h.agent, web, sourceTar("v2"), 1<<20)
	second, _ := errors.AsType[*LockedError](err)
	if second == nil || second.Request == first.Request || len(h.heldFiles()) != 1 {
		t.Fatalf("replaced: %v, files %v", err, h.heldFiles())
	}
	// An admin who reviewed the first upload can't approve the second.
	if _, err := h.c.DecideRequest(h.ctx, h.admin, first.Request, true, apitypes.DecideAccessRequest{}); CodeOf(err) != apitypes.CodeConflict {
		t.Fatalf("approve replaced request: %v", err)
	}
	if rels, _ := h.c.ListReleases(h.ctx, testSystem, web, 10); len(rels) != 0 {
		t.Fatalf("replaced request released: %+v", rels)
	}
	r, _ := h.c.GetRequest(h.ctx, h.admin, second.Request)
	var args heldDeploy
	_ = json.Unmarshal(r.Args, &args)
	if r.Reason != "v2 fixes it" || r.Via != "source" || args.Bytes == 0 || args.Upload != h.heldFiles()[0] {
		t.Fatalf("request: %+v %+v", r, args)
	}
	out, err := h.c.DecideRequest(h.ctx, h.admin, second.Request, true, apitypes.DecideAccessRequest{})
	if err != nil || out.Status != apitypes.RequestDone {
		t.Fatalf("approve: %+v %v", out, err)
	}
	rel := h.wait(web, 1)
	if rel.Status != apitypes.ReleaseActive || rel.CreatedBy != "claude" || len(h.heldFiles()) != 0 {
		t.Fatalf("release %+v, files %v", rel, h.heldFiles())
	}
}

// TestHeldSourceRejected: rejecting a held upload removes its archive.
func TestHeldSourceRejected(t *testing.T) {
	t.Parallel()
	h := newRequestHarness(t)
	_, err := h.c.DeploySource(h.ctx, h.agent, ServiceRef{"shop", "production", "web"}, sourceTar("v1"), 1<<20)
	le, _ := errors.AsType[*LockedError](err)
	if le == nil {
		t.Fatal(err)
	}
	if _, err := h.c.DecideRequest(h.ctx, h.admin, le.Request, false, apitypes.DecideAccessRequest{}); err != nil {
		t.Fatal(err)
	}
	if files := h.heldFiles(); len(files) != 0 {
		t.Fatalf("files after reject: %v", files)
	}
}

// TestHeldSourceEnded: a held upload's archive goes when its request
// expires or its token is revoked.
func TestHeldSourceEnded(t *testing.T) {
	t.Parallel()
	h := newRequestHarness(t)
	web := ServiceRef{"shop", "production", "web"}
	_, err := h.c.DeploySource(h.ctx, h.agent, web, sourceTar("v1"), 1<<20)
	le, _ := errors.AsType[*LockedError](err)
	if le == nil || len(h.heldFiles()) != 1 {
		t.Fatalf("held: %v", err)
	}
	if _, err := h.store.DB.ExecContext(h.ctx, "UPDATE access_requests SET expires_at = ? WHERE id = ?", now().Add(-time.Minute), le.Request); err != nil {
		t.Fatal(err)
	}
	if err := h.c.expireRequests(h.ctx, now()); err != nil {
		t.Fatal(err)
	}
	// A retention pass the harness's first stats tick started may have
	// expired the request first and still be removing the archive.
	eventually(t, "the expired request's archive to go", func() bool { return len(h.heldFiles()) == 0 })

	if _, err := h.c.DeploySource(h.ctx, h.agent, web, sourceTar("v2"), 1<<20); len(h.heldFiles()) != 1 {
		t.Fatalf("held again: %v", err)
	}
	if err := h.c.RevokeToken(h.ctx, testSystem, h.agent.TokenID); err != nil {
		t.Fatal(err)
	}
	if files := h.heldFiles(); len(files) != 0 {
		t.Fatalf("files after revoke: %v", files)
	}
}

// TestPushThroughAgentLock: a plain lock is for agents, so a GitHub push
// into it deploys as usual and files no request.
func TestPushThroughAgentLock(t *testing.T) {
	t.Parallel()
	h, _ := gitHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	k := h.connect(web, apitypes.GitConnectRequest{Repo: "acme/shop", Branch: "main"})
	h.lock("production")
	if _, err := h.push(k, pushBody("refs/heads/main", shaA, "server.js")); err != nil {
		t.Fatal(err)
	}
	if r := h.wait(web, h.waitReleases(web, 1)[0].Number); r.Status != apitypes.ReleaseActive || r.Commit == nil || r.Commit.SHA != shaA {
		t.Fatalf("release: %+v", r)
	}
	if rs, err := h.c.ListRequests(h.ctx, testSystem, RequestFilter{Status: apitypes.RequestPending}); err != nil || len(rs) != 0 {
		t.Fatalf("requests %+v, %v", rs, err)
	}
}

// TestHeldPush: a GitHub push into an environment locked for people too
// waits as an access request (the newest push replacing an older one)
// and deploys once approved; a person's Deploy isn't held.
func TestHeldPush(t *testing.T) {
	t.Parallel()
	h, _ := gitHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	k := h.connect(web, apitypes.GitConnectRequest{Repo: "acme/shop", Branch: "main"})
	h.freeze("production")
	admin := Actor{Kind: "user", OrgID: 1, Name: "saile@example.com", UserID: 1, Scope: apitypes.ScopeAdmin}

	pending := func() []apitypes.AccessRequest {
		t.Helper()
		deadline := time.Now().Add(waitLimit)
		for {
			rs, err := h.c.ListRequests(h.ctx, admin, RequestFilter{Status: apitypes.RequestPending, Limit: 10})
			if err != nil {
				t.Fatal(err)
			}
			src, _ := h.c.GitStatus(h.ctx, testSystem, web)
			if len(rs) > 0 && src.Connection != nil && strings.Contains(src.Connection.LastEvent, "waits for approval") {
				return rs
			}
			if time.Now().After(deadline) {
				t.Fatalf("no held push: %+v %+v", rs, src.Connection)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	if _, err := h.push(k, pushBody("refs/heads/main", shaA, "server.js")); err != nil {
		t.Fatal(err)
	}
	first := pending()
	if _, err := h.push(k, pushBody("refs/heads/main", shaB, "server.js")); err != nil {
		t.Fatal(err)
	}
	// The newer push is filed as a new request, so approving the one an
	// admin reviewed can't run the newer commit.
	var newer apitypes.AccessRequest
	deadline := time.Now().Add(waitLimit)
	for {
		rs := pending()
		if len(rs) == 1 && rs[0].ID != first[0].ID {
			newer = rs[0]
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("newer push didn't replace it: %+v", rs)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if newer, _ = h.c.GetRequest(h.ctx, admin, newer.ID); !strings.Contains(string(newer.Args), shaB) || newer.RequestedBy != "github:octocat" {
		t.Fatalf("pending: %+v", newer)
	}
	if _, err := h.c.DecideRequest(h.ctx, admin, first[0].ID, true, apitypes.DecideAccessRequest{}); CodeOf(err) != apitypes.CodeConflict {
		t.Fatalf("approve replaced request: %v", err)
	}
	if rels, _ := h.c.ListReleases(h.ctx, testSystem, web, 10); len(rels) != 0 {
		t.Fatalf("deployed before approval: %+v", rels)
	}
	if _, err := h.c.DecideRequest(h.ctx, admin, newer.ID, true, apitypes.DecideAccessRequest{}); err != nil {
		t.Fatal(err)
	}
	r := h.wait(web, h.waitReleases(web, 1)[0].Number)
	if r.Status != apitypes.ReleaseActive || r.Commit == nil || r.Commit.SHA != shaB {
		t.Fatalf("release: %+v", r)
	}

	// A person deploying from the UI isn't held.
	if _, err := h.c.GitDeploy(h.ctx, admin, web, apitypes.GitDeployRequest{Ref: shaA}); err != nil {
		t.Fatal(err)
	}
	if r := h.wait(web, h.waitReleases(web, 2)[0].Number); r.Commit == nil || r.Commit.SHA != shaA {
		t.Fatalf("UI deploy: %+v", r)
	}
}

// A commit is queued together with the event that says so, or not at all. A
// worker still busy with the push before would otherwise take the commit in
// between, and "queued" would replace what it says about it.
func TestQueuedWithItsEvent(t *testing.T) {
	t.Parallel()
	h, _ := gitHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	k := h.connect(web, apitypes.GitConnectRequest{Repo: "acme/shop", Branch: "main"})
	h.freeze("production")
	admin := Actor{Kind: "user", OrgID: 1, Name: "saile@example.com", UserID: 1, Scope: apitypes.ScopeAdmin}
	if _, err := h.push(k, pushBody("refs/heads/main", shaA, "server.js")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		src, err := h.c.GitStatus(h.ctx, testSystem, web)
		return err == nil && strings.Contains(src.Connection.LastEvent, "waits for approval")
	})
	held, err := h.c.ListRequests(h.ctx, admin, RequestFilter{Status: apitypes.RequestPending, Limit: 10})
	if err != nil || len(held) != 1 {
		t.Fatalf("held %+v, %v", held, err)
	}
	ss, err := h.c.loadService(h.ctx, 1, web)
	if err != nil {
		t.Fatal(err)
	}

	// The worker is done with the commit when "already queued" would be
	// written: what it said stays.
	h.exec(`CREATE TRIGGER done AFTER UPDATE OF last_push_at ON git_connections
		BEGIN UPDATE git_connections SET pending_sha = '', last_event = 'the worker is done' WHERE id = NEW.id; END`)
	h.exec("UPDATE git_connections SET pending_sha = ?", shaB)
	if _, err := h.push(k, pushBody("refs/heads/main", shaB, "server.js")); err != nil {
		t.Fatal(err)
	}
	if conn, err := h.store.GetGitConnectionByService(h.ctx, ss.svc.ID); err != nil || conn.LastEvent != "the worker is done" {
		t.Errorf("last event %q, %v", conn.LastEvent, err)
	}
	h.exec("DROP TRIGGER done")

	h.exec(`CREATE TRIGGER no_event BEFORE UPDATE OF last_event ON git_connections WHEN NEW.last_event LIKE '%queued%'
		BEGIN SELECT RAISE(ABORT, 'no event'); END`)
	for name, queue := range map[string]func() error{
		"a push": func() error {
			_, err := h.push(k, pushBody("refs/heads/main", shaB, "api.js"))
			return err
		},
		"a deploy": func() error {
			_, err := h.c.GitDeploy(h.ctx, admin, web, apitypes.GitDeployRequest{Ref: shaB})
			return err
		},
		"an approved push": func() error {
			r, err := h.c.DecideRequest(h.ctx, admin, held[0].ID, true, apitypes.DecideAccessRequest{})
			if err == nil && r.Error != "" {
				err = errors.New(r.Error)
			}
			return err
		},
		"a pull request": func() error {
			_, err := h.c.updatePreview(h.ctx, testSystem, ss.envScope, store.Preview{Number: 7, HeadSha: shaA}, previewHead{sha: shaB})
			return err
		},
	} {
		if err := queue(); err == nil {
			t.Errorf("%s is queued without its event", name)
		}
	}
	if conn, err := h.store.GetGitConnectionByService(h.ctx, ss.svc.ID); err != nil || conn.PendingSha != "" {
		t.Errorf("%q is queued, %v", conn.PendingSha, err)
	}
}

// A service disconnected while a pull request's new commit is queued doesn't
// keep the commit from the ones after it.
func TestQueuedForTheServicesThatAreLeft(t *testing.T) {
	t.Parallel()
	h, _ := gitHarness(t)
	gone, web := h.service("api", apitypes.CreateServiceRequest{}), h.service("web", apitypes.CreateServiceRequest{})
	for _, ref := range []ServiceRef{gone, web} {
		h.connect(ref, apitypes.GitConnectRequest{Repo: "acme/shop", Branch: "main"})
	}
	ss, err := h.c.loadService(h.ctx, 1, gone)
	if err != nil {
		t.Fatal(err)
	}
	h.exec(fmt.Sprintf(`CREATE TRIGGER gone AFTER UPDATE OF last_push_at ON git_connections WHEN NEW.service_id = %d
		BEGIN DELETE FROM git_connections WHERE id = NEW.id; END`, ss.svc.ID))
	if _, err := h.c.updatePreview(h.ctx, testSystem, ss.envScope, store.Preview{Number: 7, HeadSha: shaA}, previewHead{sha: shaB}); err != nil {
		t.Fatal(err)
	}
	if r := h.wait(web, h.waitReleases(web, 1)[0].Number); r.Commit == nil || r.Commit.SHA != shaB {
		t.Errorf("release %+v", r)
	}
	if _, err := h.store.GetGitConnectionByService(h.ctx, ss.svc.ID); !store.IsNotFound(err) {
		t.Errorf("api is still connected: %v", err)
	}
}

// A held push has nothing left to approve once the branch is back at the
// live commit, also when that push was queued first.
func TestHeldPushEndsWhenTheBranchGoesBack(t *testing.T) {
	t.Parallel()
	for name, back := range map[string]func(h *harness, k *hook, web ServiceRef) error{
		"at once": func(h *harness, k *hook, _ ServiceRef) error {
			_, err := h.push(k, pushBody("refs/heads/main", shaA, "server.js", "back.js"))
			return err
		},
		"queued": func(h *harness, _ *hook, web ServiceRef) error {
			id := h.scope(web).svc.ID
			conn, err := h.c.store.GetGitConnectionByService(h.ctx, id)
			if err == nil {
				err = h.c.store.SetGitPending(h.ctx, store.SetGitPendingParams{PendingSha: shaA, ID: conn.ID})
			}
			h.c.kickGit(id, true)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, _ := gitHarness(t)
			web := h.service("web", apitypes.CreateServiceRequest{})
			k := h.connect(web, apitypes.GitConnectRequest{Repo: "acme/shop", Branch: "main"})
			admin := Actor{Kind: "user", OrgID: 1, Name: "saile@example.com", UserID: 1, Scope: apitypes.ScopeAdmin}
			if _, err := h.push(k, pushBody("refs/heads/main", shaA, "server.js")); err != nil {
				t.Fatal(err)
			}
			h.wait(web, h.waitReleases(web, 1)[0].Number)
			h.freeze("production")
			if _, err := h.push(k, pushBody("refs/heads/main", shaB, "server.js")); err != nil {
				t.Fatal(err)
			}
			var held []apitypes.AccessRequest
			eventually(t, "a held push", func() bool {
				held, _ = h.c.ListRequests(h.ctx, admin, RequestFilter{Status: apitypes.RequestPending, Limit: 10})
				src, err := h.c.GitStatus(h.ctx, testSystem, web)
				return len(held) == 1 && err == nil && strings.Contains(src.Connection.LastEvent, "waits for approval")
			})
			if err := back(h, k, web); err != nil {
				t.Fatal(err)
			}
			eventually(t, "the push back to be live already", func() bool {
				src, err := h.c.GitStatus(h.ctx, testSystem, web)
				return err == nil && strings.Contains(src.Connection.LastEvent, "already live")
			})
			r, err := h.c.GetRequest(h.ctx, admin, held[0].ID)
			if err != nil || r.Status != apitypes.RequestExpired || r.Comment != "the branch went back to aaaaaaa" {
				t.Errorf("the held push's request: %+v, %v", r, err)
			}
		})
	}
}

// A held push that's rejected ends its commit's pending status as failed.
func TestHeldPushRejectedStatus(t *testing.T) {
	t.Parallel()
	h, gh := gitHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	token, on := "github_pat_secret", true
	k := h.connect(web, apitypes.GitConnectRequest{Repo: "acme/shop", Branch: "main", Token: &token, Status: &on})
	h.freeze("production")
	admin := Actor{Kind: "user", OrgID: 1, Name: "saile@example.com", UserID: 1, Scope: apitypes.ScopeAdmin}

	if _, err := h.push(k, pushBody("refs/heads/main", shaA, "server.js")); err != nil {
		t.Fatal(err)
	}
	var rs []apitypes.AccessRequest
	for deadline := time.Now().Add(waitLimit); len(rs) == 0; time.Sleep(5 * time.Millisecond) {
		rs, _ = h.c.ListRequests(h.ctx, admin, RequestFilter{Status: apitypes.RequestPending, Limit: 10})
		if time.Now().After(deadline) {
			t.Fatal("no held push")
		}
	}
	if _, err := h.c.DecideRequest(h.ctx, admin, rs[0].ID, false, apitypes.DecideAccessRequest{}); err != nil {
		t.Fatal(err)
	}
	ctx := "dock/shop/production/web"
	want := []string{"aaaaaaa pending " + ctx, "aaaaaaa failure " + ctx}
	statuses, _, _ := gh.seen()
	for deadline := time.Now().Add(waitLimit); !slices.Equal(statuses, want) && time.Now().Before(deadline); time.Sleep(2 * time.Millisecond) {
		statuses, _, _ = gh.seen()
	}
	if !slices.Equal(statuses, want) {
		t.Fatalf("statuses: %q", statuses)
	}
}

// TestHeldImageDeploy: a token's image deploy into a locked environment
// is asked as the digest its tag names then, and approving deploys that
// digest though the tag moved since. An image whose registry doesn't
// answer isn't asked at all.
func TestHeldImageDeploy(t *testing.T) {
	t.Parallel()
	h := newRequestHarness(t)
	web := ServiceRef{"shop", "production", "web"}
	asked, moved := "sha256:"+strings.Repeat("a", 64), "sha256:"+strings.Repeat("b", 64)
	h.rt.SetRemoteDigest("app:2", asked)
	_, err := h.c.DeployImage(h.ctx, h.agent, web, apitypes.DeployImageRequest{Image: "app:2"})
	err = h.c.FileRequest(h.ctx, h.agent, err, Call{Via: "api", Op: "deploy-image", Title: "Deploy an image", Args: json.RawMessage(`{"Body":{"image":"app:2"}}`)})
	le, ok := errors.AsType[*LockedError](err)
	if !ok || le.Request == 0 {
		t.Fatalf("held: %v", err)
	}
	r, _ := h.c.GetRequest(h.ctx, h.admin, le.Request)
	var args heldDeploy
	_ = json.Unmarshal(r.Args, &args)
	if r.Via != "image" || args.Image != "app:2" || args.ImageDigest != asked || args.StagedChanges != "none" {
		t.Fatalf("request: %+v %s", r, r.Args)
	}

	h.rt.SetRemoteDigest("app:2", moved)
	out, err := h.c.DecideRequest(h.ctx, h.admin, le.Request, true, apitypes.DecideAccessRequest{})
	if err != nil || out.Status != apitypes.RequestDone {
		t.Fatalf("approve: %+v %v", out, err)
	}
	if rel := h.wait(web, 1); rel.Status != apitypes.ReleaseActive || rel.ImageRef != "app:2@"+asked || !slices.Contains(h.rt.Ops(), "pull app:2@"+asked) {
		t.Fatalf("release %+v, ops %v", rel, h.rt.Ops())
	}

	_, err = h.c.DeployImage(h.ctx, h.agent, web, apitypes.DeployImageRequest{Image: "app:3"})
	if CodeOf(err) != apitypes.CodeConflict || !strings.Contains(err.Error(), "--image name@sha256:") {
		t.Fatalf("unresolved image: %v", err)
	}
}

// TestHeldImageStagedChanged: approving an image deploy refuses when
// the service's staged changes, which it would take live, changed since
// it was asked.
func TestHeldImageStagedChanged(t *testing.T) {
	t.Parallel()
	h := newRequestHarness(t)
	web := ServiceRef{"shop", "production", "web"}
	h.rt.SetRemoteDigest("app:2", "sha256:"+strings.Repeat("a", 64))
	_, err := h.c.DeployImage(h.ctx, h.agent, web, apitypes.DeployImageRequest{Image: "app:2"})
	le, _ := errors.AsType[*LockedError](h.c.FileRequest(h.ctx, h.agent, err, Call{Via: "api", Op: "deploy-image"}))
	if le == nil || le.Request == 0 {
		t.Fatalf("held: %v", err)
	}
	if _, err := h.c.SetVariables(h.ctx, testSystem, EnvRef{"shop", "production"}, apitypes.SetVariablesRequest{Service: "web", Set: map[string]string{"B": "2"}}); err != nil {
		t.Fatal(err)
	}
	if check, err := h.c.CheckRequest(h.ctx, h.admin, le.Request); err != nil || check.OK || !strings.Contains(check.Reason, "staged changes") {
		t.Fatalf("check: %+v %v", check, err)
	}
	out, err := h.c.DecideRequest(h.ctx, h.admin, le.Request, true, apitypes.DecideAccessRequest{})
	if err != nil || out.Status != apitypes.RequestFailed || !strings.Contains(out.Error, "Deploy again") {
		t.Fatalf("approve: %+v %v", out, err)
	}
	if rels, _ := h.c.ListReleases(h.ctx, testSystem, web, 10); len(rels) != 0 {
		t.Fatalf("released: %+v", rels)
	}
}

// TestHeldImageStagedSetting: a deploy of the service's image setting
// is asked as the image its staged change sets, as a direct deploy
// would deploy it.
func TestHeldImageStagedSetting(t *testing.T) {
	t.Parallel()
	h := newRequestHarness(t)
	web := ServiceRef{"shop", "production", "web"}
	staged := "app:2"
	if _, err := h.c.UpdateService(h.ctx, testSystem, web, apitypes.UpdateServiceRequest{Image: &staged}); err != nil {
		t.Fatal(err)
	}
	digest := "sha256:" + strings.Repeat("a", 64)
	h.rt.SetRemoteDigest("app:2", digest)
	_, err := h.c.DeployImage(h.ctx, h.agent, web, apitypes.DeployImageRequest{})
	le, _ := errors.AsType[*LockedError](h.c.FileRequest(h.ctx, h.agent, err, Call{Via: "api", Op: "deploy-image"}))
	if le == nil || le.Request == 0 {
		t.Fatalf("held: %v", err)
	}
	if _, err := h.c.DecideRequest(h.ctx, h.admin, le.Request, true, apitypes.DecideAccessRequest{}); err != nil {
		t.Fatal(err)
	}
	if rel := h.wait(web, 1); rel.ImageRef != "app:2@"+digest {
		t.Fatalf("release %+v", rel)
	}
}
