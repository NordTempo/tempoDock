package claims

import (
	"context"
	"testing"
	"testing/synctest"
	"time"
)

func TestClaimsAndMoveExcludeEachOther(t *testing.T) {
	s := New()
	if !s.Claim(1) || s.Claim(1) || !s.Busy(1) {
		t.Fatal("a claimed service must not be claimed twice")
	}
	if s.StartMove() {
		t.Fatal("a move started while a service was claimed")
	}
	s.Release(1)
	if !s.StartMove() || s.StartMove() {
		t.Fatal("a move must start once nothing is claimed, and only once")
	}
	if s.Claim(2) || s.Claim(ControlPlane) || !s.Busy(2) {
		t.Fatal("a claim went through during a move")
	}
	s.EndMove()
	if !s.Claim(2) || s.Held() != 1 {
		t.Fatalf("claim after the move: held %d", s.Held())
	}
}

func TestWaitWakesOnReleaseAndMoveEnd(t *testing.T) {
	for name, end := range map[string]func(*Set){
		"release": func(s *Set) { s.Release(1) },
		"move":    func(s *Set) { s.EndMove() },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := New()
				if name == "move" {
					s.StartMove()
				} else {
					s.Claim(1)
				}
				if s.Within(t.Context(), 1, 0) {
					t.Fatal("Within with no wait claimed a busy service")
				}
				got := make(chan bool)
				go func() { got <- s.Wait(t.Context(), 1) }()
				synctest.Wait()
				end(s)
				if !<-got {
					t.Fatal("Wait gave up before the service was free")
				}
			})
		})
	}
}

func TestWaitStopsWithContext(t *testing.T) {
	s := New()
	s.Claim(1)
	if s.Within(context.Background(), 1, 10*time.Millisecond) {
		t.Fatal("claimed a service someone else holds")
	}
}
