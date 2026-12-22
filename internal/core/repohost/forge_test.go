package repohost

import (
	"net/http"
	"testing"
)

// A redirect keeps the token only on the scheme and host it was meant for.
func TestKeepAuthOnOrigin(t *testing.T) {
	first, _ := http.NewRequest(http.MethodGet, "https://git.example.com/api/v4/x", nil)
	for target, keep := range map[string]bool{
		"https://git.example.com/other":       true,
		"http://git.example.com/other":        false,
		"https://cdn.git.example.com/archive": false,
		"https://storage.example.net/archive": false,
	} {
		req, _ := http.NewRequest(http.MethodGet, target, nil)
		req.Header.Set("Authorization", "Bearer t")
		if err := keepAuthOnOrigin(req, []*http.Request{first}); err != nil || (req.Header.Get("Authorization") != "") != keep {
			t.Errorf("%s: auth %q, %v", target, req.Header.Get("Authorization"), err)
		}
	}
}
