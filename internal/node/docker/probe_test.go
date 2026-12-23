package docker

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moby/moby/client"

	"github.com/NordTempo/tempoDock/internal/node"
)

// An HTTP probe's errors read back as what they mean (a deploy diagnosis
// depends on it, node.ParseHealthFailure).
func TestProbeErrorsParse(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	err := probeHTTP(context.Background(), srv.URL+"/health")
	if got := node.ParseHealthFailure(err.Error()); got.Kind != node.HealthFailStatus || got.Status != 404 {
		t.Errorf("404: %v parsed as %+v", err, got)
	}
}

// An exit ends the health check at once, though the probe under way got no
// answer: the check's own timeout is shorter than a probe's here, so a
// check that waited for the probe would report that instead.
func TestExitDuringAHungProbe(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	probing := make(chan struct{})
	go func() {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		close(probing)
		_, _ = io.Copy(io.Discard, conn) // until the probe gives up
		_ = conn.Close()
	}()
	port := l.Addr().(*net.TCPAddr).Port

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if !strings.HasSuffix(r.URL.Path, "/events") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Id": "c1", "State": map[string]any{"Status": "running", "Running": true},
				"Config":          map[string]any{"Labels": map[string]string{node.LabelManaged: "true"}},
				"NetworkSettings": map[string]any{"Ports": map[string]any{"80/tcp": []map[string]string{{"HostIp": "127.0.0.1", "HostPort": strconv.Itoa(port)}}}},
			})
			return
		}
		w.WriteHeader(http.StatusOK)
		_ = http.NewResponseController(w).Flush()
		select {
		case <-probing:
		case <-r.Context().Done():
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"Type": "container", "Action": "die",
			"Actor": map[string]any{"ID": "c1", "Attributes": map[string]string{"exitCode": "3"}},
		})
		_ = http.NewResponseController(w).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	cli, err := client.New(client.WithHost("tcp://"+strings.TrimPrefix(srv.URL, "http://")), client.WithAPIVersion("1.47"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cli.Close() }()

	err = (&Runtime{cli: cli}).HealthCheck(t.Context(), node.Container{ID: "c1"}, node.HealthCheck{Path: "/", Timeout: probeTimeout / 2})
	if err == nil || !strings.Contains(err.Error(), "container exited with code 3 during health check") {
		t.Fatalf("err = %v", err)
	}
}

// A check whose time runs out while Docker still looks up the container's
// address reports what its earlier probes found.
func TestTimeoutDuringALookup(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close() // nothing listens there now

	var lookups atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/events"):
			_ = http.NewResponseController(w).Flush()
			<-r.Context().Done()
		case strings.Contains(r.URL.Path, "/networks/"):
			if lookups.Add(1) > 1 {
				<-r.Context().Done()
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"Id": "n1", "Labels": map[string]string{node.LabelManaged: "true"}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Id": "c1", "State": map[string]any{"Status": "running", "Running": true},
				"Config": map[string]any{"Labels": map[string]string{node.LabelManaged: "true"}},
				"NetworkSettings": map[string]any{
					"Ports":    map[string]any{strconv.Itoa(port) + "/tcp": []map[string]string{{"HostIp": "127.0.0.1", "HostPort": "1"}}},
					"Networks": map[string]any{"n": map[string]string{"NetworkID": "n1", "IPAddress": "127.0.0.1"}},
				},
			})
		}
	}))
	defer srv.Close()
	cli, err := client.New(client.WithHost("tcp://"+strings.TrimPrefix(srv.URL, "http://")), client.WithAPIVersion("1.47"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cli.Close() }()

	err = (&Runtime{cli: cli}).HealthCheck(t.Context(), node.Container{ID: "c1"}, node.HealthCheck{Timeout: time.Second})
	if err == nil || lookups.Load() < 2 {
		t.Fatalf("err = %v after %d lookups", err, lookups.Load())
	}
	if f := node.ParseHealthFailure(err.Error()); f.Kind != node.HealthFailNotListening {
		t.Errorf("%v parsed as %+v", err, f)
	}
}
