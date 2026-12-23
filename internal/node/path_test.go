package node

import (
	"strings"
	"testing"
)

func TestNormalizePath(t *testing.T) {
	for in, want := range map[string]string{
		"/api": "/api", "/API/": "/api", "api": "/api", " /api/* ": "/api", "/api/v1.2/a_b~c-d": "/api/v1.2/a_b~c-d", "/.well-known/x": "/.well-known/x",
	} {
		if got, err := NormalizePath(in); err != nil || got != want {
			t.Errorf("NormalizePath(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{
		"", "/", "/*", "/api*", "/*/api", "//api", "/api//x", "/a/../b", "/a/.", "/a b", "/a?x=1", "/a#b", "/%61pi", "/{x}", "/æ",
		// Dock's own: analytics events, and where a path's visitors sign in.
		"/_dock", "/_dock/a", "/.dock/access", "/api/.dock", "/" + strings.Repeat("a", maxPath),
	} {
		if got, err := NormalizePath(in); err == nil {
			t.Errorf("NormalizePath(%q) = %q, want an error", in, got)
		}
	}
}
