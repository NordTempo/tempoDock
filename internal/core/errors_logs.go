package core

import (
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/errparse"
	"github.com/NordTempo/tempoDock/internal/node"
)

// Errors in containers' logs (ADR 0062, "One place for errors"). Every
// line a log follower reads (drains_deliver.go) goes through its
// errorFollower: an errparse.Assembler that turns lines into errors, one
// per stack trace however many lines it took. A plain line costs a byte
// scan and an uncontended lock (BenchmarkErrorFollowerLine). Each error,
// its secret values masked, goes into the error sink (errors_ingest.go)
// without blocking; the statistics tick writes the sink's issues.

const errorQuiet = 2 * time.Second

type errorFollower struct {
	mu  sync.Mutex
	asm errparse.Assembler

	started, touched time.Time

	src *logSource
}

func (f *errorFollower) line(c *Core, l node.LogLine) {
	f.mu.Lock()
	wasOpen := f.asm.Open()
	ev, done := f.asm.Line(l.Text)
	at := f.started
	if f.asm.Open() {
		if done || !wasOpen {
			f.started = l.Time
		}
		f.touched = l.Time
	}
	f.mu.Unlock()
	if done {
		c.sinkLogError(f.src, ev, at)
	}
}

func (f *errorFollower) end(c *Core) {
	f.mu.Lock()
	ev, done := f.asm.Flush()
	at := f.started
	f.mu.Unlock()
	if done {
		c.sinkLogError(f.src, ev, at)
	}
}

func (c *Core) flushQuietErrors(now time.Time) {
	type ended struct {
		src *logSource
		ev  errparse.Event
		at  time.Time
	}
	var out []ended
	m := c.logDrains
	m.mu.Lock()
	for _, f := range m.follows {
		e := &f.errs
		e.mu.Lock()
		if e.asm.Open() && now.Sub(e.touched) >= errorQuiet {
			if ev, ok := e.asm.Flush(); ok {
				out = append(out, ended{e.src, ev, e.started})
			}
		}
		e.mu.Unlock()
	}
	m.mu.Unlock()
	for _, e := range out {
		c.sinkLogError(e.src, e.ev, e.at)
	}
}

func (c *Core) sinkLogError(src *logSource, ev errparse.Event, at time.Time) {
	if src == nil || src.serviceID == 0 {
		return
	}
	title, _ := src.red.line(ev.Title)
	culprit, _ := src.red.line(ev.Culprit)
	sample, _ := src.red.line(ev.Sample)
	if at.IsZero() {
		at = now()
	}
	c.issues.add(src.serviceID, ev.Fingerprint, pendingError{
		source: apitypes.ErrorFromLogs, title: title, culprit: culprit, sample: sample,
		count: 1, first: at, last: at, release: src.Release,
	})
}
