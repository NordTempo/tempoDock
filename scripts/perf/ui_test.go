package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The initial fonts are cached for good and load once: each is a hashed
// file under /assets/, and a preload names the file the stylesheet does.
func TestInitialFonts(t *testing.T) {
	for _, c := range []struct{ name, preload, css, err string }{
		{"hashed", "/assets/a-1.woff2", "/assets/a-1.woff2", ""},
		{"plain name", "/fonts/a.woff2", "/fonts/a.woff2", "every page load asks for it again"},
		{"two files", "/fonts/a.woff2", "/assets/a-1.woff2", "loads its font twice"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dist := t.TempDir()
			for name, body := range map[string]string{
				"index.html": `<script type="module" src="/assets/i.js"></script><link rel="stylesheet" href="/assets/i.css">` +
					`<link rel="preload" href="` + c.preload + `" as="font">`,
				"assets/i.js":      "1",
				"assets/i.css":     "@font-face{src:url(" + c.css + ")}",
				"assets/a-1.woff2": "font",
				"fonts/a.woff2":    "font",
			} {
				p := filepath.Join(dist, name)
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			a, err := initialAssets(dist)
			if c.err == "" {
				if err != nil || a.fontFiles != 1 {
					t.Fatalf("%d fonts, %v", a.fontFiles, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Fatalf("err = %v, want %q", err, c.err)
			}
		})
	}
}
