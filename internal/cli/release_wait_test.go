package cli

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/cli/output"
	"github.com/NordTempo/tempoDock/internal/clientconfig"
	"github.com/NordTempo/tempoDock/internal/core"
)

// TestReleaseWaitQueued: without a number, `dock release wait` follows the
// release a queued `dock git deploy` starts, not the one before it, and
// fails when the commit starts none.
func TestReleaseWaitQueued(t *testing.T) {
	const sha = "cccccccccccccccccccccccccccccccccccccccc"
	download := make(chan bool)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/acme/shop/commits", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `[{"sha":"`+sha+`","commit":{"message":"ship it","author":{"name":"Ada"}}}]`)
	})
	mux.HandleFunc("GET /repos/acme/shop/tarball/{sha}", func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
			return
		case ok := <-download:
			if !ok {
				http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
				return
			}
		}
		gz := gzip.NewWriter(w)
		tw := tar.NewWriter(gz)
		_ = tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "acme-shop-ccccccc/Dockerfile", Mode: 0o644, Size: 12})
		_, _ = io.WriteString(tw, "FROM scratch")
		_ = tw.Close()
		_ = gz.Close()
	})
	gh := httptest.NewServer(mux)
	t.Cleanup(gh.Close)

	setup(t)
	srv := newTestServerWith(t, func(o *core.Options) { o.GitHubAPI = gh.URL })
	appDir(t)
	t.Setenv(clientconfig.EnvURL, srv.url)
	t.Setenv(clientconfig.EnvToken, srv.tokens[apitypes.ScopeDeploy])
	exec(t, "project", "create", "shop")
	at := func(args ...string) []string { return append(args, "-p", "shop", "-e", "production", "-s", "web") }
	ok[apitypes.Release](t, at("deploy")...)
	ok[apitypes.GitConnectResult](t, at("git", "connect", "acme/shop")...)

	// queue queues the commit and waits for its release while it downloads,
	// which then goes well or not.
	queue := func(goesWell bool, meanwhile ...string) (code int, stdout, stderr string) {
		t.Helper()
		if code, stdout, stderr := exec(t, at("git", "deploy")...); code != 0 || !strings.Contains(stdout, "`dock release wait -p shop -e production -s web`") {
			t.Fatalf("git deploy: exit %d\n%s%s", code, stdout, stderr)
		}
		var out, errOut syncBuffer
		done := make(chan int, 1)
		go func() {
			done <- run(context.Background(), at("release", "wait"), &output.IO{In: strings.NewReader(""), Out: &out, Err: &errOut})
		}()
		waitUntil(t, "the wait for the queued deploy", func() bool {
			return strings.Contains(errOut.String(), "Waiting for the queued deploy of ccccccc ship it") || len(done) > 0
		})
		if len(meanwhile) > 0 {
			ok[apitypes.Release](t, at(meanwhile...)...)
		}
		download <- goesWell
		return <-done, out.String(), errOut.String()
	}

	if code, stdout, stderr := queue(true); code != 0 || !strings.Contains(stdout, "Release 2 of web is live") {
		t.Errorf("the queued deploy: exit %d\n%s%s", code, stdout, stderr)
	}
	// The same commit again, a second after release 2 went live from it:
	// a release's times have whole seconds.
	live := ok[[]apitypes.Release](t, at("release", "list")...)[0]
	waitUntil(t, "the next second", func() bool { return time.Since(live.CreatedAt) >= time.Second })
	if code, stdout, stderr := queue(false); code != int(output.ExitDeployFailed) || !strings.Contains(stderr, "started no release: push ccccccc: not deployed") {
		t.Errorf("a deploy that can't start: exit %d\n%s%s", code, stdout, stderr)
	}
	// Also when it ended before the wait began.
	if code, stdout, stderr := exec(t, at("release", "wait")...); code != int(output.ExitDeployFailed) {
		t.Errorf("after a deploy that couldn't start: exit %d\n%s%s", code, stdout, stderr)
	}
	// A later deploy is the newest again.
	ok[apitypes.Release](t, at("deploy")...)
	if code, stdout, stderr := exec(t, at("release", "wait")...); code != 0 || !strings.Contains(stdout, "Release 3 of web is live") {
		t.Errorf("after a later deploy: exit %d\n%s%s", code, stdout, stderr)
	}

	// Another deploy that starts meanwhile isn't the queued one's.
	if code, stdout, stderr := queue(false, "restart"); code != int(output.ExitDeployFailed) {
		t.Errorf("a deploy that can't start beside another: exit %d\n%s%s", code, stdout, stderr)
	}

	exec(t, at("git", "deploy")...)
	if code, _, stderr := exec(t, at("release", "wait", "--timeout", "500ms")...); code != int(output.ExitError) || !strings.Contains(stderr, "stays queued") {
		t.Errorf("wait --timeout: exit %d\n%s", code, stderr)
	}
}
