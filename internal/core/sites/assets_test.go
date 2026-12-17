package sites

import (
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/store"
	"github.com/NordTempo/tempoDock/internal/store/storetest"
)

// A replay loads a site's images and fonts from its own hostnames only,
// and only images and fonts; the guard still keeps the daemon off its
// own addresses.
func TestSiteAsset(t *testing.T) {
	st := storetest.Open(t, filepath.Join(t.TempDir(), "dock.db"))
	t.Cleanup(func() { _ = st.Close() })
	s := newService(t, st)
	s.AllowLoopback(true)
	ctx := t.Context()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/logo.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("png"))
		case "/font.woff2":
			w.Header().Set("Content-Type", "font/woff2")
			_, _ = w.Write([]byte("woff2"))
		case "/huge.jpg":
			w.Header().Set("Content-Type", "image/jpeg")
			w.Header().Set("Content-Length", strconv.Itoa(siteAssetMax+1))
		case "/moved.png":
			http.Redirect(w, r, "/logo.png", http.StatusFound)
		default:
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<html>"))
		}
	}))
	t.Cleanup(srv.Close)
	host := strings.TrimPrefix(srv.URL, "http://")
	hosts := []string{"shop.example.com", "*.tempo.run", host}

	for path, want := range map[string]string{"/logo.png": "png", "/font.woff2": "woff2"} {
		body, _, err := s.fetchAsset(ctx, 0, hosts, srv.URL+path, func() {})
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		got, _ := io.ReadAll(body)
		_ = body.Close()
		if string(got) != want {
			t.Errorf("%s: %q, want %q", path, got, want)
		}
	}
	for raw, want := range map[string]string{
		srv.URL + "/page":                    "\"text/html\", not an image or font",
		srv.URL + "/huge.jpg":                "up to 8 MB",
		srv.URL + "/moved.png":               "answered 302",
		"https://cdn.example.com/a.png":      "isn't one of the site's hostnames",
		"http://shop.example.com.evil/a.png": "isn't one of the site's hostnames",
		// A wildcard covers one label, not more, and not its parent.
		"https://a.b.tempo.run/a.png":    "isn't one of the site's hostnames",
		"https://tempo.run/a.png":        "isn't one of the site's hostnames",
		"javascript:alert(1)":            "isn't an http or https address",
		"http://user@" + host + "/a.png": "isn't an http or https address",
	} {
		if _, _, err := s.fetchAsset(ctx, 0, hosts, raw, func() {}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", raw, err, want)
		}
	}
	// A wildcard domain covers a host one label under it: here
	// "*.0.0.1:port" covers 127.0.0.1:port.
	body, _, err := s.fetchAsset(ctx, 0, []string{wildcardOf(host)}, srv.URL+"/logo.png", func() {})
	if err != nil {
		t.Fatalf("under a wildcard: %v", err)
	}
	_ = body.Close()
	// Under the wildcard, but another service's own domain: not the site's.
	other := otherService(t, st)
	verified := time.Now()
	if _, err := st.CreateDomain(ctx, store.CreateDomainParams{Hostname: "127.0.0.1", ServiceID: other, VerifiedAt: &verified}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.fetchAsset(ctx, 0, []string{wildcardOf(host)}, srv.URL+"/logo.png", func() {}); err == nil || !strings.Contains(err.Error(), "another service's domain") {
		t.Errorf("a wildcard let another service's domain through: %v", err)
	}
	s.AllowLoopback(false)
	if _, _, err := s.fetchAsset(ctx, 0, hosts, srv.URL+"/logo.png", func() {}); err == nil || !strings.Contains(err.Error(), "this server itself") {
		t.Errorf("the guard let a loopback address through: %v", err)
	}
}

// otherService adds a service to st and returns its ID.
func otherService(t *testing.T, st *store.Store) int64 {
	t.Helper()
	ctx := t.Context()
	srv, err := st.CreateServer(ctx, store.CreateServerParams{Name: "cp", Local: true, AcceptsProduction: true, AcceptsNonProduction: true})
	if err != nil {
		t.Fatal(err)
	}
	p, err := st.CreateProject(ctx, store.CreateProjectParams{OrgID: 1, Name: "shop"})
	if err != nil {
		t.Fatal(err)
	}
	e, err := st.CreateEnvironment(ctx, store.CreateEnvironmentParams{ProjectID: p.ID, Name: "production", Kind: "production", ServerID: srv.ID})
	if err != nil {
		t.Fatal(err)
	}
	svc, err := st.CreateService(ctx, store.CreateServiceParams{EnvironmentID: e.ID, Name: "other", Image: "app:1", Port: 3000})
	if err != nil {
		t.Fatal(err)
	}
	return svc.ID
}
