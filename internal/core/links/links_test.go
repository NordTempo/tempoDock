package links

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestLinkTargets(t *testing.T) {
	f := finder{
		hosts:  map[string]string{"db": "db", "cache": "cache", "api": "api", "api.shop.example": "api", "shop.example": "web", "shop.example/docs": "docs", "shop.example/docs/api": "api", "shop.example/blog": ""},
		shared: map[string]string{"A": "${{shared.B}}", "B": "${{shared.A}} ${{db.URL}}", "TARGET": "db", "PORT": "6379", "SHOP": "shop.example"},
	}
	for _, tt := range []struct{ key, value, want string }{
		{"URL", "postgres://app:p%40ss@db:5432/app?sslmode=disable", "db"},
		{"URL", "jdbc:postgresql://db/app", "db"},
		{"URL", "HTTPS://API.shop.example", "api"},
		{"URL", "http://${{api.DOCK_PRIVATE_DOMAIN}}:${{api.PORT}}", "api"},
		{"BROKERS", "db:9092, cache:9092", "db cache"},
		{"REDIS", "cache:6379", "cache"},
		{"DB_HOST", "db", "db"},
		{"DATABASE", "db", ""},
		{"GHOST", "db", ""},
		{"DBHOST", "db", "db"},
		{"DSN", "host=db user=app password=${{db.POSTGRES_PASSWORD}}", "db"},
		{"DSN", "Server=cache;Port=1;Host = DB:5432;Password=x", "cache db"},
		{"DSN", `host="db" user=app`, "db"},
		{"URL", "postgresql:///app?user=app&host=db", "db"},
		{"CONFIG", `{"user":"app","host":"db","port":5432}`, "db"},
		{"DB_HOST_RW", "db", "db"},
		{"NOTE", "the host is db", ""},
		{"URL", "https://db.example.com", ""},
		{"URL", "https://example.com/db:5432", ""},
		{"LOOP", "${{shared.A}}", "db"},
		{"ORG", "${{org.DSN}}", ""},
		{"DB_HOST", "${{shared.TARGET}}", "db"},
		{"URL", "http://${{shared.TARGET}}:8080", "db"},
		{"REDIS", "redis://cache:${{shared.PORT}}", "cache"},
		{"REDIS", "redis://cache:${{org.PORT}}", "cache"},
		{"URL", "https://cache${{org.SUFFIX}}:443", ""},
		{"URL", "https://shop.example/", "web"},
		{"URL", "https://shop.example/docs/start?x=/docs/api", "docs"},
		{"URL", "https://shop.example/docs/api/v1/", "api"},
		{"URL", "https://shop.example/docsx", "web"},
		{"URL", "https://shop.example/blog/feed", ""},
		{"HOSTS", "https://www.${{shared.SHOP}},https://api.${{shared.SHOP}}", "api"},
	} {
		if got := strings.Join(f.targets(tt.key, tt.value), " "); got != tt.want {
			t.Errorf("%s=%s points at %q, want %q", tt.key, tt.value, got, tt.want)
		}
	}
}

// Shared values that name each other twice over double at every step.
func TestLinkTargetsEnd(t *testing.T) {
	f := finder{hosts: map[string]string{"db": "db"}, shared: map[string]string{}}
	for i := range 60 {
		next := fmt.Sprintf("${{shared.K%d}}", i+1)
		f.shared[fmt.Sprintf("K%d", i)] = next + next
	}
	if got := f.targets("URL", "${{shared.K0}},http://db"); !slices.Equal(got, []string{"db"}) {
		t.Errorf("points at %q, want db", got)
	}
}
