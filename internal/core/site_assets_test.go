package core

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

// A replay loads a site's images and fonts from its own hostnames only,
// and only images and fonts; the guard still keeps the daemon off its
// own addresses.
func TestSiteAsset(t *testing.T) {
	h := newHarness(t)
	h.c.AllowLoopbackSiteChecks(true)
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
	hosts := []string{"shop.example.com", host}

	for path, want := range map[string]string{"/logo.png": "png", "/font.woff2": "woff2"} {
		body, _, err := h.c.fetchSiteAsset(h.ctx, hosts, srv.URL+path, func() {})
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
		"javascript:alert(1)":                "isn't an http or https address",
		"http://user@" + host + "/a.png":     "isn't an http or https address",
	} {
		if _, _, err := h.c.fetchSiteAsset(h.ctx, hosts, raw, func() {}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", raw, err, want)
		}
	}
	h.c.AllowLoopbackSiteChecks(false)
	if _, _, err := h.c.fetchSiteAsset(h.ctx, hosts, srv.URL+"/logo.png", func() {}); err == nil || !strings.Contains(err.Error(), "this server itself") {
		t.Errorf("the guard let a loopback address through: %v", err)
	}
}
