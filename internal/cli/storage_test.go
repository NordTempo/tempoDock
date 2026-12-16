package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/cli/output"
	"github.com/NordTempo/tempoDock/internal/clientconfig"
)

// Adding an SFTP server without --host-key asks the daemon for the key
// without the password, so a daemon that would sign in to check refuses
// instead, and with no terminal it stops naming the fingerprint to pass.
func TestStorageAddSFTPAsksKeyWithoutPassword(t *testing.T) {
	setup(t)
	var asked []apitypes.CreateStorageRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != apiPrefix+"/storage/check" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var req apitypes.CreateStorageRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		asked = append(asked, req)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(apitypes.StorageCheck{HostKey: "ssh-ed25519 AAAA", Fingerprint: "ED25519 SHA256:abc"})
	}))
	t.Cleanup(srv.Close)
	t.Setenv(clientconfig.EnvURL, srv.URL)
	t.Setenv(clientconfig.EnvToken, "dock_test")

	code, _, stderr := execStdin(t, "s3cret\n", "storage", "add", "box", "--sftp", "u@box.example:22", "--password-stdin")
	if code != int(output.ExitUsage) || !strings.Contains(stderr, "--host-key SHA256:abc") {
		t.Fatalf("exit %d %q", code, stderr)
	}
	if len(asked) != 1 || asked[0].Password != "" || asked[0].PrivateKey != "" || asked[0].User != "u" {
		t.Fatalf("asked = %+v", asked)
	}
}
