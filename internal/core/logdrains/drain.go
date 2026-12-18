package logdrains

import (
	"bytes"
	"context"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// Open starts drain id of environment envID; nothing runs until lines
// are queued.
func (s *Service) Open(id, envID int64, kind apitypes.LogDrainKind, name string, cfg Config) *Drain {
	d := &Drain{svc: s, id: id, envID: envID, kind: kind, name: name, cfg: cfg, kick: make(chan struct{}, 1)}
	d.ctx, d.cancel = context.WithCancel(s.d.Ctx)
	context.AfterFunc(d.ctx, func() { s.d.Safely("closing a log drain's connection", func() { d.conn.close() }) })
	return d
}

// ID is the drain's ID.
func (d *Drain) ID() int64 { return d.id }

// EnvID is the ID of the drain's environment.
func (d *Drain) EnvID() int64 { return d.envID }

// Config is the drain's settings.
func (d *Drain) Config() Config { return d.cfg }

// Close stops the drain; what it had queued is dropped.
func (d *Drain) Close() { d.cancel() }

// Test sends r alone, once and without retries, and records how it went
// in the drain's status like any delivery. It ends with ctx or with the
// drain.
func (d *Drain) Test(ctx context.Context, r Record) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(d.ctx, func() { d.svc.d.Safely("ending a log drain's test", func() { cancel() }) })
	defer stop()
	if err := d.svc.deliver(ctx, d, []Record{r}, nil); err != nil {
		d.failed(err)
		return err
	}
	d.delivered(1)
	return nil
}

// Drain is one drain's queue and sender. Make one with Service.Open;
// Close stops it.
type Drain struct {
	svc       *Service
	id, envID int64
	kind      apitypes.LogDrainKind
	name      string
	cfg       Config

	ctx    context.Context
	cancel context.CancelFunc

	kick chan struct{}

	mu      sync.Mutex
	queue   []Record
	queued  int
	running bool
	lastErr string
	errAt   *time.Time
	sentAt  *time.Time

	sent, dropped atomic.Int64

	conn syslogConn
}

// Record is one line of a container's output, already redacted.
type Record struct {
	Time   time.Time
	Stream string
	Text   string
	Src    *Source
}

// Source is where lines come from: a release of a service. Make one with
// NewSource and share it across the lines of a container.
type Source struct {
	Project, Environment, Service string
	Release                       int64
	ndjson                        []byte
	host                          string
}

// NewSource is the source of release of project/env/service.
func NewSource(project, env, service string, release int64) *Source {
	s := &Source{Project: project, Environment: env, Service: service, Release: release, host: project + "." + env}
	b := append([]byte(nil), `,"project":`...)
	b = appendJSONString(b, project)
	b = append(b, `,"environment":`...)
	b = appendJSONString(b, env)
	b = append(b, `,"service":`...)
	b = appendJSONString(b, service)
	b = append(b, `,"release":`...)
	b = strconv.AppendInt(b, release, 10)
	s.ndjson = append(b, "}\n"...)
	return s
}

// Enqueue queues r, never blocking: a full queue drops it and counts it.
// A sender starts once lines are queued.
func (d *Drain) Enqueue(r Record) {
	d.mu.Lock()
	if len(d.queue) >= QueueLines || d.queued+len(r.Text) > queueBytes || d.ctx.Err() != nil {
		d.mu.Unlock()
		d.dropped.Add(1)
		return
	}
	d.queue = append(d.queue, r)
	d.queued += len(r.Text)
	start, full := !d.running, len(d.queue) == BatchLines || d.queued >= batchBytes
	d.running = true
	d.mu.Unlock()
	switch {
	case start:
		d.svc.d.Go("delivering to a log drain", d.send)
	case full:
		select {
		case d.kick <- struct{}{}:
		default:
		}
	}
}

func (d *Drain) send() {
	batch := make([]Record, 0, BatchLines)
	var buf bytes.Buffer
	for {
		if !d.waitBatch() {
			return
		}
		d.mu.Lock()
		n, size := 0, 0
		for n < len(d.queue) && n < BatchLines && size < batchBytes {
			size += len(d.queue[n].Text)
			n++
		}
		if n == 0 {
			d.running = false
			d.queue = nil
			d.mu.Unlock()
			return
		}
		batch = append(batch[:0], d.queue[:n]...)
		rest := copy(d.queue, d.queue[n:])
		clear(d.queue[rest:])
		d.queue, d.queued = d.queue[:rest], d.queued-size
		d.mu.Unlock()
		if !d.deliverCaught(batch, &buf) {
			return
		}
		clear(batch)
	}
}

func (d *Drain) deliverCaught(batch []Record, buf *bytes.Buffer) bool {
	more := true
	d.svc.d.Safely("delivering to a log drain", func() { more = d.deliverBatch(batch, buf) })
	return more
}

func (d *Drain) waitBatch() bool {
	select {
	case <-d.kick:
	default:
	}
	d.mu.Lock()
	full := len(d.queue) >= BatchLines || d.queued >= batchBytes
	d.mu.Unlock()
	if full {
		return d.ctx.Err() == nil
	}
	t := time.NewTimer(d.svc.d.BatchWait)
	defer t.Stop()
	select {
	case <-t.C:
	case <-d.kick:
	case <-d.ctx.Done():
		return false
	}
	return true
}

func (d *Drain) deliverBatch(batch []Record, buf *bytes.Buffer) bool {
	wait := retryMin
	for {
		err := d.svc.deliver(d.ctx, d, batch, buf)
		if err == nil {
			d.delivered(len(batch))
			return true
		}
		if d.ctx.Err() != nil {
			return false
		}
		if d.failed(err) {
			d.svc.d.Log.Warn("log drain failing", "drain", d.name, "environment", d.envID, "err", err)
		}
		t := time.NewTimer(wait)
		select {
		case <-t.C:
		case <-d.ctx.Done():
			t.Stop()
			return false
		}
		wait = min(wait*2, retryMax)
	}
}

func (d *Drain) delivered(n int) {
	d.sent.Add(int64(n))
	t := now()
	d.mu.Lock()
	d.sentAt, d.lastErr, d.errAt = &t, "", nil
	d.mu.Unlock()
}

func (d *Drain) failed(err error) (wasOK bool) {
	msg := err.Error()
	if len(msg) > 500 {
		msg = msg[:500]
	}
	t := now()
	d.mu.Lock()
	wasOK, d.lastErr, d.errAt = d.lastErr == "", msg, &t
	d.mu.Unlock()
	return wasOK
}

// Status is how the drain's delivery goes.
func (d *Drain) Status() apitypes.LogDrainStatus {
	d.mu.Lock()
	defer d.mu.Unlock()
	return apitypes.LogDrainStatus{
		Sent: d.sent.Load(), Dropped: d.dropped.Load(), LastError: d.lastErr, LastErrorAt: d.errAt, LastSentAt: d.sentAt,
	}
}
