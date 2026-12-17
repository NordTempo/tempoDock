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

// A container that goes between Stop's or Remove's inspect and the call
// itself is node.ErrNotFound, which callers take as done.
func TestContainerGoneMidCall(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/containers/c1/json") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Id": "c1", "State": map[string]any{"Running": true},
				"Config": map[string]any{"Labels": map[string]string{node.LabelManaged: "true"}},
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"message":"No such container: c1"}`))
	}))
	defer srv.Close()
	cli, err := client.New(client.WithHost("tcp://"+strings.TrimPrefix(srv.URL, "http://")), client.WithAPIVersion("1.47"))
	if err != nil {
		t.Fatal(err)
	}
	r := &Runtime{cli: cli}
	ctx := context.Background()
	if err := r.Stop(ctx, "c1", time.Second); !errors.Is(err, node.ErrNotFound) {
		t.Errorf("Stop = %v, want node.ErrNotFound", err)
	}
	if err := r.Remove(ctx, "c1", node.RemoveOptions{}); !errors.Is(err, node.ErrNotFound) {
		t.Errorf("Remove = %v, want node.ErrNotFound", err)
	}
}
