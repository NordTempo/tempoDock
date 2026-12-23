package core

import (
	"strings"
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/node"
)

func TestListDatabasesShowsWhatTheCallerMaySee(t *testing.T) {
	h := newHarness(t)
	h.enforce()
	db := h.templateDB("db", apitypes.TemplatePostgres)
	web := h.service("web", apitypes.CreateServiceRequest{Image: "app:1"})
	h.set(web.Env(), "web", map[string]string{"DATABASE_URL": "${{db.DATABASE_URL}}"}, true)
	if _, err := h.c.CreateProject(h.ctx, testSystem, apitypes.CreateProjectRequest{Name: "blog"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.CreateService(h.ctx, testSystem, EnvRef{"blog", "production"}, apitypes.CreateServiceRequest{Name: "cache", Template: apitypes.TemplateRedis}); err != nil {
		t.Fatal(err)
	}
	h.rt.OnJob(func(spec node.JobSpec) (node.JobResult, error) {
		if !strings.Contains(spec.Name, "_backup") {
			return node.JobResult{}, nil
		}
		return node.JobResult{ExitCode: 1, Output: "no space left on device"}, nil
	})
	h.runBackup(db)

	lines := func(a Actor) string {
		t.Helper()
		list, err := h.c.ListDatabases(h.ctx, a)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, d := range list {
			line := d.Project + "/" + d.Service + " " + string(d.Engine) + " used by " + strings.Join(d.UsedBy, ",")
			if d.Backup != nil {
				line += " backup " + string(d.Backup.Status)
			}
			out = append(out, line)
		}
		return strings.Join(out, "\n")
	}
	shop := db.Project + "/db postgres used by web backup failed"
	cache := "blog/cache redis used by "
	if got, want := lines(h.user("reader@example.com", apitypes.ScopeRead)), cache+"\n"+shop; got != want {
		t.Errorf("a reader sees:\n%s\nwant:\n%s", got, want)
	}
	if got := lines(h.token(testSystem, apitypes.CreateTokenRequest{Name: "blog", Scope: apitypes.ScopeRead, Project: "blog"})); got != cache {
		t.Errorf("a token for blog sees:\n%s\nwant:\n%s", got, cache)
	}
	admin := h.user("admin@example.com", apitypes.ScopeAdmin)
	viewer := grantedPerson(h, admin, "viewer@example.com", apitypes.GrantRequest{Role: "deploy:view", Project: db.Project})
	if got, want := lines(viewer), strings.Replace(shop, "used by web", "used by ", 1); got != want {
		t.Errorf("someone who sees one project and not its variables sees:\n%s\nwant:\n%s", got, want)
	}
}
