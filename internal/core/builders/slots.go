package builders

import (
	"context"
	"slices"
	"sync"
	"time"
)

// Slots is every builder's build slots and the releases waiting for
// them, in the order they came (deploy queue view): a builder runs as
// many builds at once as its parallel builds setting says (one by
// default), all sharing its BuildKit memory and CPU caps. It replaces a
// channel semaphore so the queue can be read: which releases build
// where, what waits behind them, and since when. Only in memory, like
// the deploys themselves (deployRuns): after a restart, recovery fails
// what was in flight.
type Slots struct {
	mu     sync.Mutex
	queues map[int64]*queue // by builder server ID, while not empty
	// slots is each builder's slot count, by server ID, as setSlots last
	// set it (Service.Configure, the one writer); 1 when unset.
	slots map[int64]int
	// changed is called after the queue of a builder changed, outside mu,
	// with the orgs of the releases in it then and before.
	changed func(orgs []int64)
}

// queue is one builder's slot holders and its waiters, oldest
// first.
type queue struct {
	holders []*Ticket
	waiting []*Ticket
}

// Ticket is one release's place at a builder, from Join to Leave.
type Ticket struct {
	server, release, org int64
	// since is when it joined the queue, then when it got a slot.
	since time.Time
	// ready closes when the slot is handed to it.
	ready chan struct{}
	// left is set once Leave ran.
	left bool
}

// Place is a ticket as the deploy queue view reads it.
type Place struct {
	Server  int64
	Holding bool
	// Position is its place among the waiters, 1 first; 0 while holding.
	Position int
	Since    time.Time
}

// Join puts release in server's queue: in a slot when one is free, else
// last in line. ahead is how many builds come first: 0 when it holds a
// slot.
func (b *Slots) Join(server, release, org int64) (t *Ticket, ahead int) {
	t = &Ticket{server: server, release: release, org: org, since: time.Now().UTC(), ready: make(chan struct{})}
	b.mu.Lock()
	if b.queues == nil {
		b.queues = map[int64]*queue{}
	}
	q := b.queues[server]
	if q == nil {
		q = &queue{}
		b.queues[server] = q
	}
	q.waiting = append(q.waiting, t)
	q.fill(b.slotsOf(server))
	ahead = slices.Index(q.waiting, t) + 1
	orgs := q.orgs()
	b.mu.Unlock()
	b.notify(orgs)
	return t, ahead
}

// Wait blocks until t holds a slot, or ctx ends: then it leaves the
// queue and returns ctx's error.
func (b *Slots) Wait(ctx context.Context, t *Ticket) error {
	select {
	case <-t.ready:
		return nil
	case <-ctx.Done():
		b.Leave(t)
		return ctx.Err()
	}
}

// Leave gives up t's place: its slot goes to the next waiter, or t leaves
// the line. Calling it again does nothing.
func (b *Slots) Leave(t *Ticket) {
	b.mu.Lock()
	q := b.queues[t.server]
	if t.left || q == nil {
		b.mu.Unlock()
		return
	}
	t.left = true
	before := q.orgs()
	if i := slices.Index(q.holders, t); i >= 0 {
		q.holders = slices.Delete(q.holders, i, i+1)
		q.fill(b.slotsOf(t.server))
	} else if i := slices.Index(q.waiting, t); i >= 0 {
		q.waiting = slices.Delete(q.waiting, i, i+1)
	}
	if len(q.holders) == 0 && len(q.waiting) == 0 {
		delete(b.queues, t.server)
	}
	b.mu.Unlock()
	b.notify(before)
}

// setSlots sets how many builds server runs at once (at least 1):
// waiters move into new slots now; past a lower count, builds running
// finish and the next waits for them.
func (b *Slots) setSlots(server int64, slots int) {
	b.mu.Lock()
	if b.slots == nil {
		b.slots = map[int64]int{}
	}
	b.slots[server] = max(slots, 1)
	q := b.queues[server]
	if q == nil {
		b.mu.Unlock()
		return
	}
	q.fill(b.slots[server])
	orgs := q.orgs()
	b.mu.Unlock()
	b.notify(orgs)
}

// slotsOf is server's slot count; mu is held.
func (b *Slots) slotsOf(server int64) int {
	return max(b.slots[server], 1)
}

// fill hands free slots, of slots, to the oldest waiters; mu is held.
func (q *queue) fill(slots int) {
	for len(q.holders) < slots && len(q.waiting) > 0 {
		next := q.waiting[0]
		q.waiting = slices.Delete(q.waiting, 0, 1)
		next.since = time.Now().UTC()
		q.holders = append(q.holders, next)
		close(next.ready)
	}
}

// Places is where each release at a builder stands, by release ID.
func (b *Slots) Places() map[int64]Place {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := map[int64]Place{}
	for server, q := range b.queues {
		for _, t := range q.holders {
			out[t.release] = Place{Server: server, Holding: true, Since: t.since}
		}
		for i, t := range q.waiting {
			out[t.release] = Place{Server: server, Position: i + 1, Since: t.since}
		}
	}
	return out
}

// orgs are the orgs of the releases in the queue, each once; mu is held.
func (q *queue) orgs() []int64 {
	var out []int64
	add := func(t *Ticket) {
		if t != nil && !slices.Contains(out, t.org) {
			out = append(out, t.org)
		}
	}
	for _, t := range q.holders {
		add(t)
	}
	for _, t := range q.waiting {
		add(t)
	}
	return out
}

// notify tells changed, when set, which orgs' view of the queue moved.
func (b *Slots) notify(orgs []int64) {
	if b.changed != nil {
		b.changed(orgs)
	}
}
