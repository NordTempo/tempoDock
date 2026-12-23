package docker

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/client"
)

// Events asks Docker for what happened since the call, not since the
// stream opened: a caller that lists the containers next misses nothing.
func TestEventsStartAtTheCall(t *testing.T) {
	since := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		since <- r.URL.Query().Get("since")
		_ = http.NewResponseController(w).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	cli, err := client.New(client.WithHost("tcp://"+strings.TrimPrefix(srv.URL, "http://")), client.WithAPIVersion("1.47"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cli.Close() }()

	ctx, stop := context.WithCancel(t.Context())
	defer stop() // before srv.Close, which waits for the stream to end
	if _, err := (&Runtime{cli: cli}).Events(ctx); err != nil {
		t.Fatal(err)
	}
	called := time.Now()
	got := <-since
	secs, nanos, _ := strings.Cut(got, ".")
	s, err := strconv.ParseInt(secs, 10, 64)
	if err != nil {
		t.Fatalf("since = %q", got)
	}
	n, err := strconv.ParseInt(nanos, 10, 64)
	if err != nil {
		t.Fatalf("since = %q", got)
	}
	if at := time.Unix(s, n); at.After(called.Add(time.Second)) || called.Sub(at) > time.Minute {
		t.Errorf("since = %s, called at %s", at, called)
	}
}
