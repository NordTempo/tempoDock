package docker

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/client"

	"github.com/NordTempo/tempoDock/internal/node"
)

// fakeDocker is a Docker API that inspects c1 as a running managed
// container and answers every other request with status and body.
func fakeDocker(t *testing.T, status int, body string) *Runtime {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/containers/c1/json"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Id": "c1", "State": map[string]any{"Running": true},
				"Config": map[string]any{"Labels": map[string]string{node.LabelManaged: "true"}},
			})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/containers/c1/wait"):
			_, _ = w.Write([]byte(`{"StatusCode":0}`))
		default:
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}
	}))
	t.Cleanup(srv.Close)
	cli, err := client.New(client.WithHost("tcp://"+strings.TrimPrefix(srv.URL, "http://")), client.WithAPIVersion("1.47"))
	if err != nil {
		t.Fatal(err)
	}
	return &Runtime{cli: cli}
}

// A container that goes between Stop's or Remove's inspect and the call
// itself is node.ErrNotFound, which callers take as done.
func TestContainerGoneMidCall(t *testing.T) {
	r := fakeDocker(t, http.StatusNotFound, `{"message":"No such container: c1"}`)
	ctx := context.Background()
	if err := r.Stop(ctx, "c1", time.Second); !errors.Is(err, node.ErrNotFound) {
		t.Errorf("Stop = %v, want node.ErrNotFound", err)
	}
	if err := r.Remove(ctx, "c1", node.RemoveOptions{}); !errors.Is(err, node.ErrNotFound) {
		t.Errorf("Remove = %v, want node.ErrNotFound", err)
	}
}

// Remove of a container another call is already removing waits for that
// removal and is node.ErrNotFound.
func TestRemoveDuringAnotherRemoval(t *testing.T) {
	r := fakeDocker(t, http.StatusConflict, `{"message":"removal of container c1 is already in progress"}`)
	if err := r.Remove(context.Background(), "c1", node.RemoveOptions{}); !errors.Is(err, node.ErrNotFound) {
		t.Errorf("Remove = %v, want node.ErrNotFound", err)
	}
}
