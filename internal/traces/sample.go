package traces

import (
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
)

// Sampling, at ingest (ADR 0075). Apps send every span and the ingest
// decides, per trace:
//
//   - A trace's first span decides it: kept when the trace ID's random
//     bits fall under the service's threshold, so every span of a trace
//     gets the same answer for the same threshold. The threshold adapts
//     each minute to keep about Budget traces a minute a service, and
//     never more than that in a minute. Later spans, of any service on
//     this server, follow the decision.
//   - A span with an error, an exception or a 5xx, or an entry span at
//     least Slow long, rescues its trace: the trace's dropped spans are
//     pulled out of a ring of recently dropped ones, and later spans
//     follow. Children end before their parents, so a slow or failing
//     root still finds its children there.
//   - Dock's health probe sends its own trace context, with a trace ID
//     that says so, and its uptime probe a user agent that does: a probe's
//     trace is never sampled and a slow one isn't rescued, but an error
//     still rescues it, so a failing health check stays visible.
//
// The ring, the decisions and the per-service state exist only while
// spans arrive: one timer frees them two quiet minutes after the last.

// Defaults of the sampler's limits (Limits' zero values).
const (
	// DefaultBudget is the traces a minute a service keeps by sampling.
	DefaultBudget = 3000
	// DefaultSlow is how long an entry span takes to rescue its trace.
	DefaultSlow = time.Second
	// DefaultRescues caps the traces a service keeps for an error or for
	// being slow a minute, beyond those it samples: past it they are
	// dropped like any, so a flood of failing requests (a 5xx route on
	// the internet) can't spend the day's error cap in seconds.
	DefaultRescues = 600
	// DefaultRingBytes is the ring of dropped spans, per server.
	DefaultRingBytes = 4 << 20
)

// ProbeTraceHi is the first half of the trace IDs Dock's health probe
// (cmd/dock-probe) sends: "dockprbe".
const ProbeTraceHi = 0x646f636b70726265

const (
	ringChunk = 1 << 20

	decidedCap = 32 << 10

	idleRelease = 2 * time.Minute

	randomBits = 56
)

type sampler struct {
	mu       sync.Mutex
	services map[int64]*serviceSample

	dropped, kept generations
	ring          ring

	last    time.Time
	release *time.Timer

	line []byte
}

type traceKey struct {
	org   int64
	trace analytics.TraceID
}

type generations struct{ cur, old map[traceKey]decision }

func (g *generations) get(k traceKey) (decision, bool) {
	if d, ok := g.cur[k]; ok {
		return d, true
	}
	d, ok := g.old[k]
	return d, ok
}

func (g *generations) put(k traceKey, d decision) {
	if g.cur == nil {
		g.cur = make(map[traceKey]decision, 1024)
	}
	if _, ok := g.cur[k]; !ok && len(g.cur) >= decidedCap {
		g.old, g.cur = g.cur, make(map[traceKey]decision, decidedCap)
	}
	g.cur[k] = d
	delete(g.old, k)
}

func (g *generations) remove(k traceKey) {
	delete(g.cur, k)
	delete(g.old, k)
}

type decision struct {
	kept   bool
	reason analytics.Kept
}

type serviceSample struct {
	minute time.Time

	seen, kept, rescued int

	threshold uint64
}

type sampleLimits struct {
	budget, rescues, ringBytes int
	slow                       time.Duration
}

type emit func(line []byte) error

type signals struct {
	exception bool

	probe bool
}

func signalsOf(sp *rawSpan) signals {
	var sig signals
	for _, e := range sp.events {
		sig.exception = sig.exception || e.name == "exception"
	}
	for _, a := range sp.attrs {
		if (a.key == "user_agent.original" || a.key == "http.user_agent") && a.val.kind == valueString &&
			(strings.HasPrefix(a.val.s, "dock-probe") || strings.HasPrefix(a.val.s, "dock-uptime/")) {
			sig.probe = true
		}
	}
	return sig
}

func (sm *sampler) span(s *analytics.Span, line []byte, sig signals, l sampleLimits, now time.Time, out emit) error {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	sm.touch(now)
	svc := sm.service(s.Service, l, now)
	hi, _ := s.Trace.Halves()
	probe := sig.probe || hi == ProbeTraceHi
	k := traceKey{s.Org, s.Trace}
	d, ok := sm.lookup(k)
	if !ok {
		d = sm.decide(k, svc, probe, l)
	}
	reason, rescue := trigger(s, sig.exception, probe, l)
	switch {
	case rescue && !d.kept && svc.rescued < l.rescues:
		svc.rescued++
		d = decision{kept: true, reason: reason}
		sm.remember(k, d)
		if err := sm.rescue(k, reason, out); err != nil {
			return err
		}
	case rescue && d.kept && strength(reason) > strength(d.reason):
		d.reason = reason
		sm.remember(k, d)
	case probe && d.kept && d.reason == analytics.KeptSampled:

		d = decision{}
		sm.remember(k, d)
	}
	if !d.kept {
		sm.ring.add(k, line, l.ringBytes)
		return nil
	}
	return out(withKept(&sm.line, line, d.reason))
}

func trigger(s *analytics.Span, exception, probe bool, l sampleLimits) (analytics.Kept, bool) {
	switch {
	case s.Error() || exception:
		return analytics.KeptError, true
	case s.Entry && !probe && s.Duration >= l.slow.Microseconds():
		return analytics.KeptSlow, true
	}
	return 0, false
}

func strength(k analytics.Kept) int {
	return [...]int{analytics.KeptSampled: 0, analytics.KeptSlow: 1, analytics.KeptError: 2, analytics.KeptForced: 3}[min(int(k), 3)]
}

func (sm *sampler) decide(id traceKey, svc *serviceSample, probe bool, l sampleLimits) decision {
	_, lo := id.trace.Halves()
	svc.seen++
	d := decision{}
	if !probe && lo&(1<<randomBits-1) < svc.threshold && svc.kept < l.budget {
		svc.kept++
		d = decision{kept: true, reason: analytics.KeptSampled}
	}
	sm.remember(id, d)
	return d
}

func (sm *sampler) service(id int64, l sampleLimits, now time.Time) *serviceSample {
	minute := now.Truncate(time.Minute)
	svc := sm.services[id]
	if svc == nil {
		svc = &serviceSample{minute: minute, threshold: 1 << randomBits}
		sm.services[id] = svc
	}
	if minute.After(svc.minute) {
		share := 1.0
		if minute.Sub(svc.minute) == time.Minute && svc.seen > l.budget {
			share = float64(l.budget) / float64(svc.seen)
		}
		*svc = serviceSample{minute: minute, threshold: uint64(share * (1 << randomBits))}
	}
	return svc
}

func (sm *sampler) lookup(k traceKey) (decision, bool) {
	if d, ok := sm.kept.get(k); ok {
		return d, true
	}
	return sm.dropped.get(k)
}

func (sm *sampler) remember(k traceKey, d decision) {
	if d.kept {
		sm.kept.put(k, d)
		sm.dropped.remove(k)
		return
	}
	sm.dropped.put(k, d)
	sm.kept.remove(k)
}

func (sm *sampler) rescue(id traceKey, reason analytics.Kept, out emit) error {
	var err error
	sm.ring.take(id, func(line []byte) {
		if err == nil {
			err = out(withKept(&sm.line, line, reason))
		}
	})
	return err
}

func withKept(buf *[]byte, line []byte, reason analytics.Kept) []byte {
	if reason == analytics.KeptSampled || len(line) < 2 {
		return line
	}
	b := append((*buf)[:0], `{"kept":`...)
	b = strconv.AppendUint(b, uint64(reason), 10)
	b = append(b, ',')
	b = append(b, line[1:]...)
	*buf = b
	return b
}

func (sm *sampler) touch(now time.Time) {
	sm.last = now
	if sm.services != nil {
		return
	}
	sm.services = map[int64]*serviceSample{}
	if sm.release == nil {

		sm.release = time.AfterFunc(idleRelease, sm.free)
	} else {
		sm.release.Reset(idleRelease)
	}
}

func (sm *sampler) free() {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	if left := idleRelease - time.Since(sm.last); left > 0 {
		sm.release.Reset(left)
		return
	}
	sm.services, sm.dropped, sm.kept, sm.line = nil, generations{}, generations{}, nil
	sm.ring = ring{}
}

type ring struct {
	chunks []*chunk
	cur    int
}

type chunk struct {
	data []byte
	recs []rec
	orgs []int64
}

type rec struct {
	trace     analytics.TraceID
	off, size int32
}

func (r *ring) add(key traceKey, line []byte, size int) {
	if len(line) > ringChunk {
		return
	}
	if len(r.chunks) == 0 {
		r.chunks = append(r.chunks, newChunk())
	}
	c := r.chunks[r.cur]
	if len(c.data)+len(line) > ringChunk {
		r.cur++
		if r.cur == len(r.chunks) && len(r.chunks) < max(size/ringChunk, 1) {
			r.chunks = append(r.chunks, newChunk())
		}
		r.cur %= len(r.chunks)
		c = r.chunks[r.cur]
		c.data, c.recs, c.orgs = c.data[:0], c.recs[:0], c.orgs[:0]
	}
	c.recs = append(c.recs, rec{trace: key.trace, off: int32(len(c.data)), size: int32(len(line))})
	c.orgs = append(c.orgs, key.org)
	c.data = append(c.data, line...)
}

func newChunk() *chunk {
	return &chunk{data: make([]byte, 0, ringChunk), recs: make([]rec, 0, ringChunk/512), orgs: make([]int64, 0, ringChunk/512)}
}

func (r *ring) take(key traceKey, fn func(line []byte)) {
	for i := range r.chunks {
		c := r.chunks[(r.cur+1+i)%len(r.chunks)]
		for j := range c.recs {
			rc := &c.recs[j]
			if rc.trace != key.trace || c.orgs[j] != key.org {
				continue
			}
			fn(c.data[rc.off : rc.off+rc.size])
			rc.trace = analytics.TraceID{}
		}
	}
}
