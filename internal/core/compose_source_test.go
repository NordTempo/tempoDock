package core

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/dbtemplates"
)

// An environment follows a Compose file through the GitHub App: following
// syncs the branch's head and stages its changes; a push changing the
// file queues a sync that stages the next version, with a removal only
// once prune is on (admin), and a push not touching it is ignored.
// Auto-apply applies a sync that only adds and changes, never one that
// removes.
func TestComposeFollow(t *testing.T) {
	t.Parallel()
	h, gh, appHook := appHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{Image: "web:1"})
	env := web.Env()
	setFile := func(content string) {
		gh.mu.Lock()
		gh.files["deploy/compose.yaml"] = content
		gh.mu.Unlock()
	}
	setFile("services:\n  web:\n    image: web:1\n  worker:\n    image: worker:1\n    environment:\n      API_TOKEN: tok-1\n")

	deployer := Actor{Name: "ci", Kind: "token", OrgID: 1, Scope: apitypes.ScopeDeploy}
	if _, err := h.c.FollowCompose(h.ctx, deployer, env, apitypes.ComposeSourceRequest{Repo: "acme/shop", Path: "deploy/compose.yaml", Prune: true}); CodeOf(err) != apitypes.CodeForbidden {
		t.Fatalf("a deploy token turned on prune: %v", err)
	}
	if _, err := h.c.FollowCompose(h.ctx, testSystem, env, apitypes.ComposeSourceRequest{Repo: "acme/shop", Path: "deploy/missing.yaml"}); CodeOf(err) != apitypes.CodeNotFound {
		t.Fatalf("a missing file: %v", err)
	}
	res, err := h.c.FollowCompose(h.ctx, deployer, env, apitypes.ComposeSourceRequest{Repo: "acme/shop", Path: "deploy/compose.yaml"})
	if err != nil {
		t.Fatal(err)
	}
	last := res.Source.Last
	if res.Source.Branch != "main" || last == nil || last.Outcome != apitypes.ComposeStaged || last.Commit.SHA != shaC || last.Summary != "+1 service, 2 other changes" {
		t.Fatalf("first sync: %+v %+v", res.Source, last)
	}
	if b, _ := json.Marshal(res); strings.Contains(string(b), "tok-1") {
		t.Fatalf("the sync shows a secret: %s", b)
	}
	if _, err := h.c.ApplyChanges(h.ctx, testSystem, env); err != nil {
		t.Fatal(err)
	}
	worker := ServiceRef{"shop", "production", "worker"}
	if vars := h.revealed(worker); vars["API_TOKEN"] != "tok-1" {
		t.Fatalf("worker's variables = %v", vars)
	}
	// A secret set in Dock since keeps its value at the next sync.
	h.set(env, "worker", map[string]string{"API_TOKEN": "rotated"}, true)

	n := 0
	pushAt := func(sha string, files ...string) string {
		n++
		var p map[string]any
		_ = json.Unmarshal(pushBody("refs/heads/main", sha, files...), &p)
		p["repository"] = map[string]any{"id": fakeRepoID, "full_name": "acme/shop"}
		p["installation"] = map[string]any{"id": fakeInstall}
		body, _ := json.Marshal(p)
		msg, err := h.c.GitWebhook(h.ctx, GitDelivery{HookID: appHook, Event: "push", ID: fmt.Sprintf("c%d", n), Signature: sign("app-secret", body), Body: body})
		if err != nil {
			t.Fatal(err)
		}
		return msg
	}
	push := func(files ...string) string { return pushAt(shaA, files...) }
	synced := func(sha string) apitypes.ComposeSync {
		t.Helper()
		var got apitypes.ComposeSourceStatus
		waitFor(t, func() bool {
			got, err = h.c.ComposeSource(h.ctx, testSystem, env)
			return err == nil && got.Source.Pending == "" && got.Source.Last != nil && got.Source.Last.Commit.SHA == sha
		})
		return *got.Source.Last
	}
	if msg := push("README.md"); !strings.Contains(msg, "shop/production (Compose): push aaaaaaa: ignored, deploy/compose.yaml didn't change") {
		t.Fatalf("unrelated push: %q", msg)
	}
	// A push older than deliveries are remembered could be a replay:
	// it queues nothing.
	var stale map[string]any
	_ = json.Unmarshal(pushBody("refs/heads/main", shaB, "deploy/compose.yaml"), &stale)
	stale["repository"] = map[string]any{"id": fakeRepoID, "full_name": "acme/shop", "pushed_at": time.Now().Add(-2 * gitReplayWindow).Unix()}
	stale["installation"] = map[string]any{"id": fakeInstall}
	body, _ := json.Marshal(stale)
	msg, err := h.c.GitWebhook(h.ctx, GitDelivery{HookID: appHook, Event: "push", ID: "stale", Signature: sign("app-secret", body), Body: body})
	if err != nil || !strings.Contains(msg, "(Compose) push bbbbbbb: ignored, it was pushed") {
		t.Fatalf("stale push: %q, %v", msg, err)
	}
	if got, _ := h.c.ComposeSource(h.ctx, testSystem, env); got.Source.Pending != "" {
		t.Fatalf("a stale push queued %s", got.Source.Pending)
	}

	// The next version bumps web only: worker's secret isn't restaged.
	setFile("services:\n  web:\n    image: web:2\n  worker:\n    image: worker:1\n    environment:\n      API_TOKEN: tok-1\n")
	if msg := push("deploy/compose.yaml"); !strings.Contains(msg, "shop/production (Compose): push aaaaaaa: queued") {
		t.Fatalf("push: %q", msg)
	}
	if s := synced(shaA); s.Outcome != apitypes.ComposeStaged || s.Summary != "1 other change" {
		t.Fatalf("sync: %+v", s)
	}

	// Dropping worker: kept without prune; with prune (and auto-apply)
	// its archive is staged, never applied on its own.
	setFile("services:\n  web:\n    image: web:2\n")
	if _, err := h.c.SyncCompose(h.ctx, deployer, env); err != nil {
		t.Fatal(err)
	}
	got, _ := h.c.ComposeSource(h.ctx, testSystem, env)
	if s := got.Source.Last; s.Outcome != apitypes.ComposeUnchanged {
		t.Fatalf("sync without prune: %+v", s)
	}
	if _, err := h.c.FollowCompose(h.ctx, testSystem, env, apitypes.ComposeSourceRequest{Repo: "acme/shop", Path: "deploy/compose.yaml", Prune: true, AutoApply: true}); err != nil {
		t.Fatal(err)
	}
	got, _ = h.c.ComposeSource(h.ctx, testSystem, env)
	if s := got.Source.Last; s.Outcome != apitypes.ComposeStaged || !strings.Contains(s.Summary, "−1 service") || !strings.Contains(s.Summary, "not applied: it removes something") {
		t.Fatalf("sync with prune: %+v", s)
	}
	// worker's own releases settle first: an archive waits for a deploy.
	wrels := h.waitReleases(worker, 1)
	h.wait(worker, wrels[0].Number)
	if _, err := h.c.ApplyChanges(h.ctx, testSystem, env); err != nil {
		t.Fatal(err)
	}
	if s, _ := h.c.GetService(h.ctx, testSystem, worker); s.ArchivedAt == nil {
		t.Fatal("worker wasn't archived")
	}
	// Its release settles first: applying skips a service that is deploying.
	rels := h.waitReleases(web, 1)
	h.wait(web, rels[0].Number)

	// Only additions and changes, nothing else waiting: applied.
	setFile("services:\n  web:\n    image: web:3\n")
	pushAt(shaB, "deploy/compose.yaml")
	if s := synced(shaB); s.Outcome != apitypes.ComposeApplied {
		t.Fatalf("auto-apply: %+v", s)
	}
	if p, _ := h.c.GetChanges(h.ctx, testSystem, env, false); p.Count != 0 {
		t.Fatalf("left staged: %+v", p)
	}

	if err := h.c.UnfollowCompose(h.ctx, testSystem, env); err != nil {
		t.Fatal(err)
	}
	if got, err := h.c.ComposeSource(h.ctx, testSystem, env); err != nil || got.Source != nil {
		t.Fatalf("after unfollowing: %+v, %v", got, err)
	}
}

// A MongoDB service made with the template's old start command keeps it,
// and doesn't restart, when a file that names no command is applied: a
// project file, or a followed Compose file whose push changed only web.
// Another command goes back to the template's, which a new service gets.
func TestApplyKeepsTheOldMongoDBCommand(t *testing.T) {
	t.Parallel()
	h, gh, appHook := appHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{Image: "web:1"})
	env := web.Env()
	db := h.templateDB("db", apitypes.TemplateMongoDB)
	command := func(name string) string {
		t.Helper()
		s, err := h.c.GetService(h.ctx, testSystem, ServiceRef{"shop", "production", name})
		if err != nil {
			t.Fatal(err)
		}
		return s.StartCommand
	}
	if command("db") != dbtemplates.MongoCmd {
		t.Fatalf("a new MongoDB starts with %q", command("db"))
	}
	setCommand := func(cmd string) {
		t.Helper()
		if _, err := h.c.store.DB.ExecContext(h.ctx, `UPDATE services SET start_command = ? WHERE name = 'db'`, cmd); err != nil {
			t.Fatal(err)
		}
	}
	file := `version = 1
[[environments]]
  name = "production"
  [[environments.services]]
    name = "db"
    template = "mongodb"
`
	oldMongoCmd := dbtemplates.All[apitypes.TemplateMongoDB].OldCmds[0]
	setCommand(oldMongoCmd)
	plan, err := h.c.PlanProject(h.ctx, testSystem, "shop", apitypes.ApplyRequest{File: file})
	if err != nil || len(plan.Changes) != 0 {
		t.Fatalf("plan for the old command: %v, %v", lines(plan.Changes), err)
	}
	setCommand("mongod --quiet")
	plan, err = h.c.PlanProject(h.ctx, testSystem, "shop", apitypes.ApplyRequest{File: file})
	if err != nil || len(plan.Changes) != 1 || plan.Changes[0].Name != "start_command" || plan.Changes[0].New != dbtemplates.MongoCmd {
		t.Fatalf("plan for another command: %v, %v", lines(plan.Changes), err)
	}

	setCommand(oldMongoCmd)
	compose := func(webImage string) {
		gh.mu.Lock()
		gh.files["compose.yaml"] = "services:\n  web:\n    image: " + webImage + "\n  db:\n    image: mongo:8.0\n    volumes: [data:/data/db]\nvolumes:\n  data:\n"
		gh.mu.Unlock()
	}
	compose("web:1")
	if _, err := h.c.FollowCompose(h.ctx, testSystem, env, apitypes.ComposeSourceRequest{Repo: "acme/shop", Path: "compose.yaml", AutoApply: true}); err != nil {
		t.Fatal(err)
	}
	compose("web:2")
	var push map[string]any
	_ = json.Unmarshal(pushBody("refs/heads/main", shaA, "compose.yaml"), &push)
	push["repository"] = map[string]any{"id": fakeRepoID, "full_name": "acme/shop"}
	push["installation"] = map[string]any{"id": fakeInstall}
	body, _ := json.Marshal(push)
	if _, err := h.c.GitWebhook(h.ctx, GitDelivery{HookID: appHook, Event: "push", ID: "c1", Signature: sign("app-secret", body), Body: body}); err != nil {
		t.Fatal(err)
	}
	var last apitypes.ComposeSync
	waitFor(t, func() bool {
		got, err := h.c.ComposeSource(h.ctx, testSystem, env)
		if err != nil || got.Source.Pending != "" || got.Source.Last == nil || got.Source.Last.Commit.SHA != shaA {
			return false
		}
		last = *got.Source.Last
		return true
	})
	if last.Outcome != apitypes.ComposeApplied || command("db") != oldMongoCmd {
		t.Errorf("sync %+v, db starts with %q", last, command("db"))
	}
	if rels, err := h.c.ListReleases(h.ctx, testSystem, db, 10); err != nil || len(rels) != 1 {
		t.Errorf("the push gave db %d releases, %v", len(rels), err)
	}
}
