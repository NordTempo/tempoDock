package mcp_test

import (
	"strings"
	"testing"
)

// An agent sends a path of web's domain to api, sees it on api and takes
// it back; removing the path leaves the domain.
func TestDomainPathTools(t *testing.T) {
	f := newFixture(t)
	s := f.connect("shop-agent", nil)
	do := func(tool string, args map[string]any) (string, bool) {
		res := call(t, s, tool, args)
		return res.summary, res.isError
	}
	for _, svc := range []string{"path-web", "path-api"} {
		if got, bad := do("create_service", map[string]any{"name": svc}); bad {
			t.Fatalf("create %s: %s", svc, got)
		}
	}
	if got, bad := do("add_domain", map[string]any{"service": "path-web", "hostname": "shop.example.com"}); bad {
		t.Fatalf("add the domain: %s", got)
	}
	path := map[string]any{"service": "path-api", "hostname": "shop.example.com", "path": "/api"}
	if got, bad := do("add_domain", path); bad || !strings.Contains(got, "the rest of shop.example.com stays with path-web") {
		t.Fatalf("add the path: %s", got)
	}
	if got, bad := do("list_domains", map[string]any{"service": "path-api"}); bad || !strings.Contains(got, "It also gets https://shop.example.com/api") {
		t.Errorf("list: %s", got)
	}
	if got, bad := do("remove_domain", path); bad || !strings.Contains(got, "shop.example.com/api no longer goes to") {
		t.Errorf("remove the path: %s", got)
	}
	if got, bad := do("list_domains", map[string]any{"service": "path-web"}); bad || !strings.Contains(got, "1 domains") {
		t.Errorf("the domain after its path: %s", got)
	}
}
