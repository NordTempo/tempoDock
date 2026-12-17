package ingest

import (
	"math/rand/v2"
	"sync"
	"time"
)

// Page requests (ADR 2026-12-17-more-bots-left-out). Dock's proxy serves
// the pages whose beacons come here, and its traffic counter hands this
// server's ingest each page request on an analytics hostname
// (PageServed), with the client's address as the proxy determined it:
// the address the beacons carry. A beacon from an address that loaded no
// page on its hostname within visitWindow was posted without one. Each
// beacon that passes renews its address's entry, so a single-page app's
// route changes keep counting as long as the visit goes on.
//
// A hostname the proxy reported no page request for within hostWindow
// isn't checked: its route isn't counted, or something in front of Dock
// serves its pages.
const (
	// visitWindow is the gap that ends a visit in the store.
	visitWindow = 30 * 60
	hostWindow  = 24 * 60 * 60

	// visitSlots is the size of the address table: 256 KB, in buckets of
	// two. A new address takes the bucket's older slot, so a full table
	// forgets the longest idle visit first.
	visitSlots = 1 << 14
	hostSlots  = 1 << 10
)

// pageTable is the ingest's record of page requests. Its zero value is
// ready to use and allocates nothing until the first page request; it is
// safe for concurrent use, one short lock per call.
type pageTable struct {
	mu sync.Mutex
	// seed keys the hashes, so a client can't pick addresses that share
	// another's slot.
	seed   uint64
	visits []pageSlot
	hosts  []pageSlot
}

// pageSlot is when key, a hostname's or an address on a hostname's, last
// loaded a page, in Unix seconds. A zero key is an empty slot.
type pageSlot struct {
	key uint64
	at  uint32
}

// PageServed records that Dock's proxy served ip a page on host at at.
// The traffic counter calls it for each page request on an analytics
// hostname. It is safe for concurrent use.
func (in *Ingest) PageServed(host, ip string, at time.Time) {
	in.pages.served(host, ip, at)
}

func (t *pageTable) served(host, ip string, at time.Time) {
	addr := addrKey(ip)
	if addr == 0 {
		return
	}
	sec := uint32(at.Unix())
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.visits == nil {
		t.seed = rand.Uint64() | 1
		t.visits = make([]pageSlot, visitSlots)
		t.hosts = make([]pageSlot, hostSlots)
	}
	h := hostKey(host, t.seed)
	t.hosts[h%hostSlots] = pageSlot{h, sec}
	t.renew(visitKey(h, addr), sec)
}

// loaded reports whether a beacon from ip on host at now follows a page
// the proxy served it, and renews the address's entry if so. It is true
// for a hostname the proxy reported no page for, and for an address that
// doesn't parse.
func (t *pageTable) loaded(host, ip string, now time.Time) bool {
	addr := addrKey(ip)
	sec := uint32(now.Unix())
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.visits == nil || addr == 0 {
		return true
	}
	h := hostKey(host, t.seed)
	if s := t.hosts[h%hostSlots]; s.key != h || !within(s.at, sec, hostWindow) {
		return true
	}
	k := visitKey(h, addr)
	b := t.visits[k%(visitSlots/2)*2:][:2]
	for i := range b {
		if b[i].key == k && within(b[i].at, sec, visitWindow) {
			b[i].at = max(b[i].at, sec)
			return true
		}
	}
	return false
}

func (t *pageTable) renew(k uint64, sec uint32) {
	b := t.visits[k%(visitSlots/2)*2:][:2]
	switch {
	case b[0].key == k:
		b[0].at = max(b[0].at, sec)
	case b[1].key == k:
		b[1].at = max(b[1].at, sec)
	case b[0].at <= b[1].at:
		b[0] = pageSlot{k, sec}
	default:
		b[1] = pageSlot{k, sec}
	}
}

// within reports whether at is no more than window seconds before now; a
// page the counter stamped a moment after the beacon's clock read counts.
func within(at, now uint32, window int64) bool {
	return at != 0 && int64(now)-int64(at) <= window
}

// hostKey hashes a hostname, any case, with FNV-1a from seed; never 0.
func hostKey(host string, seed uint64) uint64 {
	h := seed
	for i := range len(host) {
		c := host[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		h = (h ^ uint64(c)) * 1099511628211
	}
	return h | 1
}

// visitKey is an address on a hostname: splitmix64's finalizer over both;
// never 0.
func visitKey(host, addr uint64) uint64 {
	k := host ^ addr*0x9e3779b97f4a7c15
	k = (k ^ k>>30) * 0xbf58476d1ce4e5b9
	k = (k ^ k>>27) * 0x94d049bb133111eb
	return (k ^ k>>31) | 1
}
