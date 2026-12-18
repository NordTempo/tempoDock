package backupmove

import (
	"context"
	"testing"

	"github.com/NordTempo/tempoDock/internal/core/claims"
)

func TestStartExcludesBackupsAndOtherMoves(t *testing.T) {
	cl := claims.New()
	s := New(Deps{Claims: cl})
	target := Target{ConnID: 7, Name: "hetzner", Path: "dock-backups"}
	sources := []Source{{ServerID: 1, Server: "a"}, {Label: "s3:host/b/old", ServerID: 1, Server: "a"}}

	cl.Claim(42)
	if err := s.Start(target, sources); err == nil {
		t.Fatal("a move started while a backup ran")
	}
	cl.Release(42)

	if err := s.Start(target, sources); err != nil {
		t.Fatal(err)
	}
	if cl.Claim(42) {
		t.Fatal("a backup started during a move")
	}
	if err := s.Start(target, sources); err == nil {
		t.Fatal("a second move started")
	}
	if !s.MovingTo(context.Background(), 7) {
		t.Fatal("the target isn't reported as moving")
	}
	m := s.Status()
	if !m.Running || m.To != "hetzner" || len(m.Sources) != 2 {
		t.Fatalf("status %+v", m)
	}
	if m.Sources[0].Server != "a" || m.Sources[1].Server != "" || m.Sources[1].Repository != "s3:host/b/old" {
		t.Fatalf("sources %+v", m.Sources)
	}
}
