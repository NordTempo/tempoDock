package core

import (
	"context"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/errorissues"
	"github.com/NordTempo/tempoDock/internal/errparse"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Errors in containers' logs (ADR 0062, "One place for errors"). Every
// line a log follower reads (drains_deliver.go) goes through its
// errorFollower: an errparse.Assembler that turns lines into errors, one
// per stack trace however many lines it took. A plain line costs a byte
// scan and an uncontended lock (BenchmarkErrorFollowerLine). Each error,
// its secret values masked, goes into the error sink (errorissues.Add)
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
	began := f.asm.Started()
	ev, done := f.asm.Line(l.Text)
	at := f.started
	if f.asm.Started() != began {
		f.started = l.Time
	}
	f.touched = l.Time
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
	title, _ := src.red.Line(ev.Title)
	culprit, _ := src.red.Line(ev.Culprit)
	sample, _ := src.red.Line(ev.Sample)
	if at.IsZero() {
		at = now()
	}
	c.errorIssues.Add(src.serviceID, ev.Fingerprint, errorissues.Error{
		Source: apitypes.ErrorFromLogs, Title: title, Culprit: culprit, Sample: sample,
		Count: 1, First: at, Last: at, Release: src.Release, Expected: ev.Expected,
	})
}

// errorsTick ends the log errors that waited errorQuiet for their next
// line and writes the error issues (ADR 0062), on the statistics tick.
func (c *Core) errorsTick(ctx context.Context, now time.Time) {
	c.flushQuietErrors(now)
	c.errorIssues.Tick(ctx, now)
}

// trafficErrors adds the minute at of the services' traffic to the error
// issues.
func (c *Core) trafficErrors(services map[int64]*serviceTraffic, at int64) {
	minute := time.Unix(at, 0)
	for id, st := range services {
		c.errorIssues.Traffic(id, st.counts.Status[3], st.counts.Requests, minute)
	}
}

// errorIssuesHost is core as errorissues.Host.
type errorIssuesHost struct{ c *Core }

var _ errorissues.Host = errorIssuesHost{}

func (h errorIssuesHost) HealthPath(r store.Release) string {
	cfg, err := h.c.openConfig(r)
	if err != nil {
		return ""
	}
	return cfg.HealthCheckPath
}
