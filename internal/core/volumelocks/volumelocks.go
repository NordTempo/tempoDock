// Package volumelocks keeps apart the writers of a service's volumes:
// a restore, a deploy, a start and a `dock run` writing them. A Locks
// lives in memory; what a restart interrupts, core settles when it
// starts.
//
// Core authorizes and audits; a Locks never sees an Actor.
package volumelocks

import (
	"context"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/scope"
	"github.com/NordTempo/tempoDock/internal/datapanel"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Host is what the locks need from core.
type Host interface {
	// NotMoving refuses what ("restore") while e moves to another server.
	NotMoving(ctx context.Context, e scope.Env, what string) error
	// DeployInProgress is the error that names r, s's deploying release.
	DeployInProgress(s scope.Service, r store.Release) error
}

// Locks holds what writes each service's volumes. Make one with New.
type Locks struct {
	store  *store.Store
	host   Host
	writes writers
	starts startHolds
}

// New returns a Locks with nothing held.
func New(st *store.Store, host Host) *Locks {
	return &Locks{
		store: st, host: host,
		writes: writers{restoring: map[int64]Restore{}, running: map[int64]bool{}},
		starts: startHolds{held: map[int64]chan struct{}{}},
	}
}

// writers keeps apart the writers of a service's volumes that must
// never overlap. A restore replacing them (a snapshot copied in place, or
// a snapshot or backup filling a new service's volume) shuts out every
// other writer: deploys, stops and starts, a server's recovery starting
// the service again, and `dock run` with the volumes open for writing.
// Only one such run writes at a time; it may run next to the service
// itself, which is what --volumes write is for.
//
// Deploys are kept out by their in-flight release row, not by an entry
// here: LockForRestore marks the service and checks for one in a write
// transaction, and core checks for the mark (RestoreWriting) in the ones
// that create a release or stop the service. Write transactions take
// SQLite's write lock first, so the two are ordered and the later one
// always sees the earlier. mu is never held while waiting for the store.
type writers struct {
	mu sync.Mutex
	// restoring is the restore writing each service's volumes, by
	// service ID.
	restoring map[int64]Restore
	// running holds the services a run writes the volumes of.
	running map[int64]bool
}

// Restore names a restore for the errors it causes: What is "the
// restore of snapshot 4", Watch the command that shows how it goes.
type Restore struct{ What, Watch string }

// LockForRestore shuts every other writer out of s's volumes for restore
// r, or says what writes them now. Unlock ends it. The caller holds the
// service's claim, so no move begins while the restore runs.
func (l *Locks) LockForRestore(ctx context.Context, s scope.Service, r Restore) error {
	if err := l.host.NotMoving(ctx, scope.Env{Project: s.Project, Env: s.Env}, "restore"); err != nil {
		return err
	}
	id := s.Svc.ID
	marked := false
	err := l.store.Tx(ctx, func(q *store.Queries) error {
		l.writes.mu.Lock()
		cur, restoring := l.writes.restoring[id]
		running := l.writes.running[id]
		if !restoring && !running {
			l.writes.restoring[id], marked = r, true
		}
		l.writes.mu.Unlock()
		switch {
		case restoring:
			return datapanel.Errorf(apitypes.CodeConflict, "%s is writing %s's volumes; wait for it to finish (%s shows it)", cur.What, s, cur.Watch)
		case running:
			return datapanel.Errorf(apitypes.CodeConflict, "a command (`dock run`) has %s's volumes open for writing; restore once it ends (`dock runs %s` shows it)", s, s.Svc.Name)
		}
		if rel, err := q.GetInFlightRelease(ctx, id); err == nil {
			return l.host.DeployInProgress(s, rel)
		} else if !store.IsNotFound(err) {
			return err
		}
		return nil
	})
	if err != nil && marked {
		l.Unlock(id)
	}
	return err
}

// Unlock ends a restore's LockForRestore.
func (l *Locks) Unlock(serviceID int64) {
	l.writes.mu.Lock()
	delete(l.writes.restoring, serviceID)
	l.writes.mu.Unlock()
}

// RestoreWriting refuses verb ("deploy", "stop it") while a restore
// writes s's volumes, saying which and what to do; nil when none does.
func (l *Locks) RestoreWriting(s scope.Service, verb string) error {
	l.writes.mu.Lock()
	r, ok := l.writes.restoring[s.Svc.ID]
	l.writes.mu.Unlock()
	if !ok {
		return nil
	}
	return datapanel.Errorf(apitypes.CodeConflict, "%s is writing %s's volumes; %s once it finishes (%s shows it)", r.What, s, verb, r.Watch)
}

// HoldRun takes s's one slot for a run writing its volumes until done is
// called, or says which restore or run has them.
func (l *Locks) HoldRun(s scope.Service) (done func(), err error) {
	id := s.Svc.ID
	l.writes.mu.Lock()
	defer l.writes.mu.Unlock()
	if r, ok := l.writes.restoring[id]; ok {
		return nil, datapanel.Errorf(apitypes.CodeConflict, "%s is writing %s's volumes; run the command once it finishes (%s shows it), or mount them read-only", r.What, s.Svc.Name, r.Watch)
	}
	if l.writes.running[id] {
		return nil, datapanel.Errorf(apitypes.CodeConflict, "another command has %s's volumes open for writing; wait for it to end, or mount them read-only", s.Svc.Name)
	}
	l.writes.running[id] = true
	return func() {
		l.writes.mu.Lock()
		delete(l.writes.running, id)
		l.writes.mu.Unlock()
	}, nil
}

// startHolds are the services whose containers a path is starting
// outside a deploy's own flow, or a stateful deploy is replacing.
type startHolds struct {
	mu   sync.Mutex
	held map[int64]chan struct{}
	// waiting, when set (tests), is told each time HoldStart has to wait
	// for a service's hold: a barrier at the contested hold.
	waiting func(serviceID int64)
}

// HoldStart waits until nothing else starts serviceID's container and
// claims that; release ends the claim. False once ctx ended, even with
// the hold free. A stateful deploy holds it from stopping the old release
// until its outcome is recorded, and recovery from its look for a deploy
// in flight until the active release runs again; a move holds its
// services' from its start until it records its end or its driver
// returns, and a stop while it removes the container. Otherwise a deploy
// made between the two would start its container, and recovery the old
// release's next to it, on the same volumes, or recovery would start a
// service a move just stopped.
func (l *Locks) HoldStart(ctx context.Context, serviceID int64) (release func(), ok bool) {
	for ctx.Err() == nil {
		release, running := l.claimStart(serviceID)
		if release != nil {
			return release, true
		}
		l.starts.mu.Lock()
		waiting := l.starts.waiting
		l.starts.mu.Unlock()
		if waiting != nil {
			waiting(serviceID)
		}
		select {
		case <-running:
		case <-ctx.Done():
		}
	}
	return nil, false
}

// startHoldWait bounds how long a stop or a move waits for a service's
// start hold: a deploy keeps it a moment past its outcome, and
// recovery for one start.
const startHoldWait = 10 * time.Second

// HoldStartSoon is HoldStart waiting at most startHoldWait.
func (l *Locks) HoldStartSoon(ctx context.Context, serviceID int64) (release func(), ok bool) {
	ctx, cancel := context.WithTimeout(ctx, startHoldWait)
	defer cancel()
	return l.HoldStart(ctx, serviceID)
}

// TryHoldStart is HoldStart without the wait: false while another path
// holds it.
func (l *Locks) TryHoldStart(serviceID int64) (release func(), ok bool) {
	release, _ = l.claimStart(serviceID)
	return release, release != nil
}

// claimStart claims serviceID's start hold, or returns the channel the
// holder closes when it ends.
func (l *Locks) claimStart(serviceID int64) (release func(), held <-chan struct{}) {
	l.starts.mu.Lock()
	defer l.starts.mu.Unlock()
	if running, busy := l.starts.held[serviceID]; busy {
		return nil, running
	}
	done := make(chan struct{})
	l.starts.held[serviceID] = done
	return func() {
		l.starts.mu.Lock()
		delete(l.starts.held, serviceID)
		l.starts.mu.Unlock()
		close(done)
	}, nil
}

// Held is how many services a restore or a run writes the volumes of.
func (l *Locks) Held() (restores, runs int) {
	l.writes.mu.Lock()
	defer l.writes.mu.Unlock()
	return len(l.writes.restoring), len(l.writes.running)
}

// OnStartWait has fn told the service each time HoldStart has to wait: a
// barrier for tests at the contested hold.
func (l *Locks) OnStartWait(fn func(serviceID int64)) {
	l.starts.mu.Lock()
	l.starts.waiting = fn
	l.starts.mu.Unlock()
}
