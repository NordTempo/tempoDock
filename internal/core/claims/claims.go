// Package claims keeps one job at a time on a service's data. A backup,
// restore, snapshot, move or delete claims the service first and
// releases it when done; while the backups move to other storage
// nothing can be claimed, and a move starts only when nothing is.
package claims

import (
	"context"
	"sync"
	"time"
)

// ControlPlane is the key the control plane backup claims: it runs
// alone, and a backup move starts only once it is released.
const ControlPlane int64 = -1

// Set holds the claims. The zero value is not usable; call New.
type Set struct {
	mu     sync.Mutex
	held   map[int64]bool
	moving bool
	freed  chan struct{}
}

// New returns a Set with nothing claimed.
func New() *Set {
	return &Set{held: map[int64]bool{}, freed: make(chan struct{})}
}

// Claim claims id, or reports false when it is claimed already or the
// backups are moving. Pair a true result with Release.
func (s *Set) Claim(id int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.held[id] || s.moving {
		return false
	}
	s.held[id] = true
	return true
}

// Wait claims id, waiting until it can; false means ctx ended first.
func (s *Set) Wait(ctx context.Context, id int64) bool {
	for {
		s.mu.Lock()
		if !s.held[id] && !s.moving {
			s.held[id] = true
			s.mu.Unlock()
			return true
		}
		freed := s.freed
		s.mu.Unlock()
		select {
		case <-freed:
		case <-ctx.Done():
			return false
		}
	}
}

// Within is Claim when wait is 0, and otherwise Wait for at most wait.
func (s *Set) Within(ctx context.Context, id int64, wait time.Duration) bool {
	if wait == 0 {
		return s.Claim(id)
	}
	wctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	return s.Wait(wctx, id)
}

// Release ends a claim and wakes everyone waiting for one.
func (s *Set) Release(id int64) {
	s.mu.Lock()
	delete(s.held, id)
	s.wake()
	s.mu.Unlock()
}

// Busy reports whether id cannot be claimed right now.
func (s *Set) Busy(id int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.held[id] || s.moving
}

// Held counts the claims.
func (s *Set) Held() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.held)
}

// StartMove marks the backups moving, or reports false when they are
// moving already or anything is claimed. Pair a true result with EndMove.
func (s *Set) StartMove() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.moving || len(s.held) > 0 {
		return false
	}
	s.moving = true
	return true
}

// EndMove lets claims through again and wakes everyone waiting for one.
func (s *Set) EndMove() {
	s.mu.Lock()
	s.moving = false
	s.wake()
	s.mu.Unlock()
}

// Moving reports whether the backups are moving.
func (s *Set) Moving() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.moving
}

func (s *Set) wake() {
	close(s.freed)
	s.freed = make(chan struct{})
}
