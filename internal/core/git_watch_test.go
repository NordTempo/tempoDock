package core

import (
	"strings"
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

func TestSkipReason(t *testing.T) {
	t.Parallel()
	commit := func(files ...string) []pushCommit { return []pushCommit{{Modified: files}} }
	for name, tc := range map[string]struct {
		watch   []string
		dir     string
		commits []pushCommit
		skip    string // substring; "" means it deploys
	}{
		"no dir, no watch":        {nil, "", commit("README.md"), ""},
		"in dir":                  {nil, "apps/web", commit("apps/web/src/a.ts"), ""},
		"outside dir":             {nil, "apps/web", commit("apps/api/main.go", "apps/webby/x"), "changed apps/api/main.go and apps/webby/x, none watched"},
		"many outside":            {nil, "apps/web", commit("a", "b", "c", "a"), "changed a, b and 1 more"},
		"removed in dir":          {nil, "apps/web", []pushCommit{{Removed: []string{"apps/web/old.ts"}}}, ""},
		"files unknown":           {nil, "apps/web", nil, ""},
		"empty commit":            {nil, "apps/web", commit(), ""},
		"glob includes shared":    {[]string{"apps/web/**", "packages/ui/**"}, "apps/web", commit("packages/ui/button.tsx"), ""},
		"watch replaces dir":      {[]string{"packages/ui/**"}, "apps/web", commit("apps/web/a.ts"), "not watched"},
		"plain path is a prefix":  {[]string{"packages/ui"}, "", commit("packages/ui/src/x.ts"), ""},
		"plain path is a file":    {[]string{"go.mod"}, "", commit("go.mod"), ""},
		"star stays in a segment": {[]string{"apps/*.json"}, "", commit("apps/web/x.json"), "not watched"},
		"double star at the root": {[]string{"**/*.go"}, "", commit("main.go"), ""},
		"exclude wins":            {[]string{"apps/web/**", "!**/*.md"}, "", commit("apps/web/README.md"), "not watched"},
		"exclude alone keeps dir": {[]string{"!**/*.md"}, "apps/web", commit("apps/web/README.md", "apps/api/x.go"), "none watched"},
		"exclude alone, in dir":   {[]string{"!**/*.md"}, "apps/web", commit("apps/web/README.md", "apps/web/x.ts"), ""},
		"many double stars":       {[]string{strings.Repeat("**/", 84) + "x"}, "", commit(strings.Repeat("a/", 40) + "b"), "not watched"},
		"double stars between":    {[]string{"**/src/**/*.ts"}, "", commit("apps/web/src/lib/a.ts"), ""},
	} {
		got := skipReason(tc.commits, newWatchSet(tc.watch, tc.dir))
		if tc.skip == "" && got != "" || tc.skip != "" && !strings.Contains(got, tc.skip) {
			t.Errorf("%s: got %q, want %q", name, got, tc.skip)
		}
	}
}

func TestValidWatch(t *testing.T) {
	t.Parallel()
	got, err := validWatch([]string{" apps/web/** ", "/packages/ui/", "", "apps/web/**", "!**/*.md"})
	if err != nil || strings.Join(got, ",") != "apps/web/**,packages/ui/,!**/*.md" {
		t.Fatalf("got %q, %v", got, err)
	}
	for _, bad := range []string{"!", "../x", "a/[b", "!!a", "a\\b", "it's/**", "a\tb"} {
		if _, err := validWatch([]string{bad}); CodeOf(err) != apitypes.CodeValidation {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

// A push that changes nothing watched is listed for History and deploys
// nothing; deploying its commit by hand deploys it and takes it off.
func TestGitWatchSkipsAndManualDeploy(t *testing.T) {
	t.Parallel()
	h, _ := gitHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	watch := []string{"apps/web/**", "!**/*.md"}
	k := h.connect(web, apitypes.GitConnectRequest{Repo: "acme/shop", Branch: "main", Dir: "apps/web", Watch: &watch})

	msg, err := h.push(k, pushBody("refs/heads/main", shaA, "apps/web/README.md"))
	if err != nil || msg != "push aaaaaaa: skipped, changed apps/web/README.md, not watched" {
		t.Fatalf("push: %q, %v", msg, err)
	}
	src, err := h.c.GitStatus(h.ctx, testSystem, web)
	if err != nil || len(src.Skipped) != 1 || src.Skipped[0].Commit != (apitypes.Commit{SHA: shaA, Message: "fix checkout", Author: "octocat"}) {
		t.Fatalf("skipped: %+v, %v", src.Skipped, err)
	}
	if got := src.Connection.Watch; strings.Join(got, " ") != "apps/web/** !**/*.md" {
		t.Fatalf("watch: %q", got)
	}

	if _, err := h.c.GitDeploy(h.ctx, testSystem, web, apitypes.GitDeployRequest{Ref: shaA}); err != nil {
		t.Fatal(err)
	}
	if r := h.wait(web, h.waitReleases(web, 1)[0].Number); r.Status != apitypes.ReleaseActive || r.Commit.SHA != shaA {
		t.Fatalf("release: %+v", r)
	}
	if src, _ := h.c.GitStatus(h.ctx, testSystem, web); len(src.Skipped) != 0 {
		t.Fatalf("still skipped: %+v", src.Skipped)
	}

	// Omitted keeps the paths; empty goes back to the directory.
	if _, err := h.c.GitConnect(h.ctx, testSystem, web, apitypes.GitConnectRequest{Repo: "acme/shop", Branch: "main", Dir: "apps/web"}); err != nil {
		t.Fatal(err)
	}
	if src, _ := h.c.GitStatus(h.ctx, testSystem, web); len(src.Connection.Watch) != 2 {
		t.Fatalf("watch dropped: %+v", src.Connection.Watch)
	}
	if _, err := h.c.GitConnect(h.ctx, testSystem, web, apitypes.GitConnectRequest{Repo: "acme/shop", Branch: "main", Dir: "apps/web", Watch: &[]string{}}); err != nil {
		t.Fatal(err)
	}
	if src, _ := h.c.GitStatus(h.ctx, testSystem, web); len(src.Connection.Watch) != 0 {
		t.Fatalf("watch kept: %+v", src.Connection.Watch)
	}

	// Skips are of the branch they were pushed to.
	if msg, err := h.push(k, pushBody("refs/heads/main", shaB, "README.md")); err != nil || !strings.Contains(msg, "skipped") {
		t.Fatalf("push: %q, %v", msg, err)
	}
	if _, err := h.c.GitConnect(h.ctx, testSystem, web, apitypes.GitConnectRequest{Repo: "acme/shop", Branch: "dev", Dir: "apps/web"}); err != nil {
		t.Fatal(err)
	}
	if src, _ := h.c.GitStatus(h.ctx, testSystem, web); len(src.Skipped) != 0 {
		t.Fatalf("skips kept across branches: %+v", src.Skipped)
	}
}

func BenchmarkSkipReason(b *testing.B) {
	w := newWatchSet([]string{"apps/web/**", "packages/ui/**", "!**/*.md"}, "apps/web")
	commits := make([]pushCommit, 20)
	for i := range commits {
		commits[i].Modified = []string{"apps/api/internal/handlers/users.go", "apps/api/go.mod", "docs/guide/setup.md"}
	}
	for b.Loop() {
		skipReason(commits, w)
	}
}

// A project file carries the watch paths: its export plans nothing, and a
// file without them says how to clear the live ones.
func TestPlanWatchPaths(t *testing.T) {
	t.Parallel()
	h, _ := gitHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	watch := []string{"apps/web/**", "!**/*.md"}
	h.connect(web, apitypes.GitConnectRequest{Repo: "acme/shop", Branch: "main", Dir: "apps/web", Watch: &watch})

	_, file := h.exportTOML(web.Project)
	plan, err := h.c.PlanProject(h.ctx, testSystem, web.Project, apitypes.ApplyRequest{File: file})
	if err != nil || len(plan.Manual) != 0 {
		t.Fatalf("plan of the export: %v, %v\n%s", lines(plan.Manual), err, file)
	}
	bare := strings.Replace(file, `, watch = ['apps/web/**', '!**/*.md']`, "", 1)
	if bare == file {
		t.Fatalf("no watch in the export:\n%s", file)
	}
	plan, err = h.c.PlanProject(h.ctx, testSystem, web.Project, apitypes.ApplyRequest{File: bare})
	if err != nil || len(plan.Manual) != 1 || !strings.Contains(plan.Manual[0].Note, "--no-watch") || !strings.Contains(plan.Manual[0].Old, "watching apps/web/**") {
		t.Fatalf("plan without watch: %+v, %v", plan.Manual, err)
	}
}

// Settings says whether pushes reach Dock: a manual deploy or a push to
// something else isn't one, and it starts over with another branch.
func TestGitLastPush(t *testing.T) {
	t.Parallel()
	h, _ := gitHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	arrived := func() bool {
		t.Helper()
		src, err := h.c.GitStatus(h.ctx, testSystem, web)
		if err != nil || src.Connection == nil {
			t.Fatalf("status: %+v, %v", src, err)
		}
		return src.Connection.LastPushAt != nil
	}
	k := h.connect(web, apitypes.GitConnectRequest{Repo: "acme/shop", Branch: "v1.2.0"})
	if _, err := h.c.GitDeploy(h.ctx, testSystem, web, apitypes.GitDeployRequest{Ref: shaA}); err != nil {
		t.Fatal(err)
	}
	h.wait(web, h.waitReleases(web, 1)[0].Number)
	if msg, err := h.push(k, pushBody("refs/tags/v1.2.0", shaB, "server.js")); err != nil || !strings.Contains(msg, "ignored") {
		t.Fatalf("tag push: %q, %v", msg, err)
	}
	if arrived() {
		t.Fatal("a manual deploy and a pushed tag count as a push to the branch")
	}

	if _, err := h.c.GitConnect(h.ctx, testSystem, web, apitypes.GitConnectRequest{Repo: "acme/shop", Branch: "main"}); err != nil {
		t.Fatal(err)
	}
	if msg, err := h.push(k, pushBody("refs/heads/main", shaA, "server.js")); err != nil || !strings.Contains(msg, "already live") {
		t.Fatalf("branch push: %q, %v", msg, err)
	}
	if !arrived() {
		t.Fatal("a push to the branch isn't recorded")
	}
	if _, err := h.c.GitConnect(h.ctx, testSystem, web, apitypes.GitConnectRequest{Repo: "acme/shop", Branch: "main", Dir: "apps/web"}); err != nil {
		t.Fatal(err)
	}
	if !arrived() {
		t.Fatal("another directory forgets the last push")
	}
	rotated, err := h.c.GitConnect(h.ctx, testSystem, web, apitypes.GitConnectRequest{Repo: "acme/shop", Branch: "main", RotateSecret: true})
	if err != nil || rotated.Connection.LastPushAt != nil {
		t.Fatalf("kept with a new webhook: %+v, %v", rotated.Connection, err)
	}
	res, err := h.c.GitConnect(h.ctx, testSystem, web, apitypes.GitConnectRequest{Repo: "acme/shop", Branch: "dev"})
	if err != nil || res.Connection.LastPushAt != nil || arrived() {
		t.Fatalf("kept across branches: %+v, %v", res.Connection, err)
	}
}
