package docker

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/moby/moby/client"

	"github.com/NordTempo/tempoDock/internal/node"
)

// ServiceContainers asks Docker for the service's containers only and
// inspects just those that match: not another control plane's, not a
// sidecar. One removed before its inspect is left out.
func TestServiceContainersInspectsOnlyMatches(t *testing.T) {
	want := node.Labels{ControlPlane: "a", Project: "1", Environment: "2", Service: "3"}
	labels := func(change func(*node.Labels)) map[string]string {
		l := want
		l.Release = "7"
		change(&l)
		return l.Map()
	}
	sidecar := labels(func(*node.Labels) {})
	sidecar[node.LabelRole] = node.RoleSidecar
	containers := map[string]map[string]string{
		"mine":    labels(func(*node.Labels) {}),
		"older":   labels(func(l *node.Labels) { l.ControlPlane, l.Release = "", "6" }),
		"gone":    labels(func(l *node.Labels) { l.Release = "5" }),
		"foreign": labels(func(l *node.Labels) { l.ControlPlane = "b" }),
		"sidecar": sidecar,
	}
	var mu sync.Mutex
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, path, _ := strings.Cut(r.URL.Path, "/containers/")
		id := strings.TrimSuffix(path, "/json")
		mu.Lock()
		calls = append(calls, id)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case path == "json":
			if f := r.URL.Query().Get("filters"); !strings.Contains(f, node.LabelService+"=3") {
				t.Errorf("list filters = %s, want the service's label", f)
			}
			var list []map[string]any
			for id, l := range containers {
				list = append(list, map[string]any{"Id": id, "Labels": l})
			}
			_ = json.NewEncoder(w).Encode(list)
		case id == "gone":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"No such container: gone"}`))
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"Id": id, "Config": map[string]any{"Labels": containers[id]}})
		}
	}))
	defer srv.Close()
	cli, err := client.New(client.WithHost("tcp://"+strings.TrimPrefix(srv.URL, "http://")), client.WithAPIVersion("1.47"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cli.Close() }()

	got, err := (&Runtime{cli: cli}).ServiceContainers(t.Context(), want)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, c := range got {
		ids = append(ids, c.ID)
	}
	slices.Sort(ids)
	if !slices.Equal(ids, []string{"mine", "older"}) {
		t.Errorf("containers = %v, want mine and older", ids)
	}
	slices.Sort(calls)
	if !slices.Equal(calls, []string{"gone", "json", "mine", "older"}) {
		t.Errorf("Docker calls = %v, want one list and an inspect per match", calls)
	}
}
