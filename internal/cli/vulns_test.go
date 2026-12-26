package cli

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/NordTempo/tempoDock/internal/clientconfig"
)

// `dock vulns --all` says when the server left findings out, and then never
// that there are none, also when --fixable drops all it got.
func TestVulnsAllTruncated(t *testing.T) {
	setup(t)
	body := `{"truncated":true,"findings":[{"id":"CVE-2020-1","severity":"critical","package":"libc","version":"1"}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	t.Setenv(clientconfig.EnvURL, srv.URL)
	t.Setenv(clientconfig.EnvToken, "dock_x")
	for _, args := range [][]string{{"vulns", "--all"}, {"vulns", "--all", "--fixable"}} {
		code, stdout, stderr := exec(t, args...)
		if all := stdout + stderr; code != 0 || strings.Contains(all, "No findings") || !strings.Contains(all, "There are more findings than this covers") {
			t.Errorf("%v: exit %d\n%s", args, code, all)
		}
	}
	body = `{"findings":[]}`
	if _, stdout, stderr := exec(t, "vulns", "--all"); !strings.Contains(stdout+stderr, "No findings at that severity") {
		t.Errorf("nothing found: %s%s", stdout, stderr)
	}
}
