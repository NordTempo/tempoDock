package scope

import (
	"testing"

	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Containers, volumes and networks on servers already have these names
// and labels: one that changes orphans them, and a volume's data with it.
func TestDockerNamesStay(t *testing.T) {
	s := Service{
		Project: store.Project{ID: 3, Name: "shop"},
		Env:     store.Environment{ID: 4, Name: "production"},
		Svc:     store.Service{ID: 5, Name: "web"},
	}
	moved := s
	moved.Env.Network = "dock_p1_e4"
	for want, got := range map[string]string{
		"dock_p3_e4":          s.Network(),
		"dock_p1_e4":          moved.Network(),
		"dock_p3_e4_s5_r12":   s.Container(12),
		"dock_p3_e4_s5_data":  s.DockerName("data"),
		"dock/p3_e4_s5:12":    s.BuildTag(12),
		"shop/production/web": s.String(),
	} {
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	want := node.Labels{ControlPlane: "me", Project: "3", Environment: "4", Service: "5"}
	if got := s.Labels("me", 0); got != want {
		t.Errorf("labels = %+v, want %+v", got, want)
	}
	want.Release = "9"
	if got := s.Labels("me", 9); got != want {
		t.Errorf("a release's labels = %+v, want %+v", got, want)
	}
}
