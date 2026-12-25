package core

import (
	"fmt"
	"strings"
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

func linkLines(links []apitypes.ServiceLink) string {
	lines := make([]string, len(links))
	for i, l := range links {
		lines[i] = fmt.Sprintf("%s>%s %s", l.From, l.To, strings.Join(l.Variables, ","))
	}
	return strings.Join(lines, "\n")
}

func TestServiceLinksReadLiveVariables(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{Image: "app:1"})
	h.service("api", apitypes.CreateServiceRequest{Image: "app:1"})
	h.service("worker", apitypes.CreateServiceRequest{Image: "app:1"})
	h.templateDB("db", apitypes.TemplatePostgres)
	env := web.Env()
	if _, err := h.c.AddDomain(h.ctx, testSystem, ServiceRef{env.Project, env.Environment, "api"}, apitypes.AddDomainRequest{Hostname: "api.shop.example"}); err != nil {
		t.Fatal(err)
	}
	h.set(env, "", map[string]string{"MAIN_DB": "${{db.DATABASE_URL}}", "LOG_LEVEL": "info"}, true)
	h.set(env, "web", map[string]string{
		"API_URL": "https://api.shop.example/v1", "API_INTERNAL": "http://${{api.DOCK_PRIVATE_DOMAIN}}:8080",
		"SELF": "http://web:3000", "NODE_ENV": "production", "OTHER": "https://example.com",
	}, true)
	h.set(env, "worker", map[string]string{"DATABASE_URL": "${{shared.MAIN_DB}}"}, true)
	h.set(env, "worker", map[string]string{"API_HOST": "api"}, false)

	reader := h.user("kari@example.com", apitypes.ScopeRead)
	links, err := h.c.ServiceLinks(h.ctx, reader, env)
	if err != nil {
		t.Fatal(err)
	}
	want := ">db MAIN_DB\nweb>api API_INTERNAL,API_URL\nworker>db DATABASE_URL"
	if got := linkLines(links); got != want {
		t.Errorf("links:\n%s\nwant (staged API_HOST isn't live):\n%s", got, want)
	}

	if _, err := h.c.ArchiveService(h.ctx, testSystem, ServiceRef{env.Project, env.Environment, "api"}); err != nil {
		t.Fatal(err)
	}
	if links, err = h.c.ServiceLinks(h.ctx, reader, env); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(linkLines(links), "api") {
		t.Errorf("an archived service is still linked:\n%s", linkLines(links))
	}
}
