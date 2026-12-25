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

func TestHost(t *testing.T) {
	h := NewHost("db")
	for text, want := range map[string]bool{
		"wait-for db:5432 && work":        true,
		"psql postgres://app:pw@db/app":   true,
		"curl http://db/health":           true,
		"pg_dump -h db app":               true,
		"redis-cli --host=db ping":        true,
		"migrate --hostname 'db'":         true,
		"migrate --db-host=db":            true,
		"migrate --db-host db up":         true,
		"DB_HOST=db migrate":              true,
		"nc -z db 5432":                   true,
		"root:pw@tcp(db:3306)/app":        true,
		"http://api:80 http://db:80":      true,
		"api:1;db:2":                      true,
		"jdbc:sqlserver://db;user=app":    true,
		`{"host": "db", "port": 5432}`:    true,
		"dock-db:5432":                    false,
		"curl http://db.example.com":      false,
		"make db":                         false,
		"rake db:migrate":                 false,
		"curl https://example.com/db/one": false,
		"the host is db":                  false,
		"":                                false,
		"postgres://db:pw@pg:5432/app":    false,
		"postgres://db@pg/app":            false,
		"db:1234@tcp(pg:3306)/app":        false,
		"db:1234@tcp(db:3306)/app":        true,

		`{"redis":"db:6379","from":"me@example.com"}`: true,
		"run --brokers=db:9092,u:p@k:9092":            true,
	} {
		if got := h.InText(text); got != want {
			t.Errorf("InText(%q) = %v", text, got)
		}
	}
	for _, tt := range []struct {
		key, value string
		want       bool
	}{
		{"DB_HOST", "db", true},
		{"UPSTREAM", "db", true},
		{"APP_NAME", "db", false},
		{"DATABASE", "db", false},
		{"PGUSER", "db", false},
		{"PGHOST", "db", true},
		{"DB_CONNECTION", "db", false},
		{"URL", "postgres://app@${{db.DOCK_PRIVATE_DOMAIN}}/app", false},
		{"URL", "postgres://app:${{db.POSTGRES_PASSWORD}}@db/app", true},
	} {
		if got := h.InVariable(tt.key, tt.value); got != tt.want {
			t.Errorf("InVariable(%s, %q) = %v", tt.key, tt.value, got)
		}
	}
}
