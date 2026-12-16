package egress

import (
	"context"
	"errors"
	"sync"
	"time"
)

// ErrGone is what an attempt returns when what it delivers to was removed
// meanwhile: Retry stops without counting it as a failure.
var ErrGone = errors.New("removed meanwhile")

const maxRetryAfter = 15 * time.Minute

// Retry calls attempt until it succeeds, waiting backoff[i] before the
// i-th call (longer when the receiver asked with Retry-After, up to 15
// minutes). It stops early at ErrGone, a Final *Error or ctx's end, and
// returns the last attempt's error.
func Retry(ctx context.Context, backoff []time.Duration, attempt func() error) error {
	var err error
	var after time.Duration
	for _, wait := range backoff {
		if wait > 0 {
			wait = max(wait, after)
			t := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				t.Stop()
				return ctx.Err()
			case <-t.C:
			}
		}
		if err = attempt(); err == nil || errors.Is(err, ErrGone) || ctx.Err() != nil {
			return err
		}
		after = 0
		if e, ok := errors.AsType[*Error](err); ok {
			if e.Final() {
				return err
			}
			after = min(e.RetryAfter, maxRetryAfter)
		}
	}
	return err
}

// MaxQueued is how many items a Queue holds for one receiver before Add
// drops new ones.
const MaxQueued = 32

// Queue holds what waits to be sent to each receiver (by ID), so one
// sender per receiver sends it in order. The zero Queue is ready to use.
type Queue[T any] struct {
	mu     sync.Mutex
	queues map[int64][]T
}

// Add queues item for id. start says the caller should start id's sender
// (SendAll or SendGroups), since none runs; full that item was dropped,
// because id has MaxQueued waiting, unless keep.
func (q *Queue[T]) Add(id int64, item T, keep bool) (start, full bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.queues == nil {
		q.queues = map[int64][]T{}
	}
	cur, running := q.queues[id]
	if len(cur) >= MaxQueued && !keep {
		return false, true
	}
	q.queues[id] = append(cur, item)
	return !running, false
}

// SendAll sends id's items one at a time, including those added
// meanwhile, until none is left or ctx ends.
func (q *Queue[T]) SendAll(ctx context.Context, id int64, send func(T)) {
	for {
		q.mu.Lock()
		cur := q.queues[id]
		if len(cur) == 0 || ctx.Err() != nil {
			delete(q.queues, id)
			q.mu.Unlock()
			return
		}
		item := cur[0]
		q.mu.Unlock()
		send(item)
		q.mu.Lock()
		q.queues[id] = q.queues[id][1:]
		q.mu.Unlock()
	}
}

// SendGroups sends everything id has waiting as one group, again and
// again while more is added, until none is left or ctx ends. send says
// how many of the group it sent; what ctx's end leaves unsent is
// returned.
func (q *Queue[T]) SendGroups(ctx context.Context, id int64, send func([]T) (done int)) (left []T) {
	for {
		q.mu.Lock()
		cur := q.queues[id]
		if len(cur) == 0 || ctx.Err() != nil {
			delete(q.queues, id)
			q.mu.Unlock()
			return cur
		}
		group := append([]T(nil), cur...)
		q.mu.Unlock()
		done := send(group)
		q.mu.Lock()
		q.queues[id] = q.queues[id][done:]
		q.mu.Unlock()
	}
}

// Busy says whether id has items queued or its sender is still sending.
func (q *Queue[T]) Busy(id int64) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	_, busy := q.queues[id]
	return busy
}

// Empty says whether no receiver has anything queued or being sent.
func (q *Queue[T]) Empty() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.queues) == 0
}
