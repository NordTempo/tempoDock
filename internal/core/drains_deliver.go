package core

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/egress"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Log followers and log drain delivery (ADR 0046, ADR 0062). Each
// running service container has a follower: one runtime Logs stream
// (through the node link for a remote server) that ends with the
// container's output. Followers start from container start events, when
// the daemon starts, when a remote server reconnects or resyncs and when
// an environment gets its first drain. Every line is read for errors
// (errors_logs.go: a byte scan, no allocation for a plain line); in an
// environment with drains it also goes into a bounded queue per drain
// without blocking, and a full queue drops the line and counts it. Each
// drain with lines queued has one sender goroutine that posts them in
// batches and exits once the queue is empty.
//
// A remote server's followers share its node link's HTTP/2 connection,
// one stream each, so at most maxServerFollows containers of a server
// are followed for errors alone; containers of environments with drains
// are always followed.

const (
	drainQueueLines = 10_000
	drainQueueBytes = 4 << 20

	drainBatchLines = 1000
	drainBatchBytes = 1 << 20

	drainSendTimeout = 15 * time.Second

	maxDrainResume = 10_000

	maxServerFollows = 150
)

var drainBatchWait = time.Second

type drainManager struct {
	guard  egress.Guard
	client *http.Client

	mu sync.Mutex

	envs map[int64]*drainEnv

	byID map[int64]*drain

	follows map[string]*follower

	perServer map[int64]int

	last map[string]time.Time

	restart map[string]drainRestart
}

type follower struct {
	env    *drainEnv
	server int64
	errs   errorFollower
}

type drainRestart struct {
	serverID, releaseID int64
	row                 *store.ListDrainContainersRow
	labels              *node.Labels
}

type drainEnv struct {
	id int64

	drains atomic.Pointer[[]*drain]

	followers int
}

func newDrainEnv(id int64) *drainEnv {
	env := &drainEnv{id: id}
	env.drains.Store(&[]*drain{})
	return env
}

func (env *drainEnv) drained() bool { return len(*env.drains.Load()) > 0 }

type drain struct {
	id, envID int64
	kind      apitypes.LogDrainKind
	name      string
	cfg       drainConfig

	ctx    context.Context
	cancel context.CancelFunc

	kick chan struct{}

	mu      sync.Mutex
	queue   []drainRecord
	queued  int
	running bool
	lastErr string
	errAt   *time.Time
	sentAt  *time.Time

	sent, dropped atomic.Int64

	conn syslogConn
}

type drainRecord struct {
	Time   time.Time
	Stream string
	Text   string
	src    *logSource
}

type logSource struct {
	Project, Environment, Service string
	Release                       int64
	ndjson                        []byte
	host                          string
	red                           *redactor

	serviceID int64
}

func newLogSource(project, env, service string, release int64) *logSource {
	s := &logSource{Project: project, Environment: env, Service: service, Release: release, host: project + "." + env}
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

func drainLine(l node.LogLine, src *logSource) drainRecord {
	text, _ := src.red.line(l.Text)
	return drainRecord{Time: l.Time, Stream: l.Stream, Text: text, src: src}
}

func (c *Core) releaseLogSource(rel store.Release, project, env, service string) (*logSource, error) {
	red, err := c.releaseRedactor(rel)
	if err != nil {
		return nil, err
	}
	src := newLogSource(project, env, service, rel.Number)
	src.red, src.serviceID = red, rel.ServiceID
	return src, nil
}

func newDrainManager(allow []netip.Prefix) *drainManager {
	m := &drainManager{
		envs: map[int64]*drainEnv{}, byID: map[int64]*drain{},
		follows: map[string]*follower{}, perServer: map[int64]int{}, last: map[string]time.Time{},
		restart: map[string]drainRestart{},
	}
	m.guard.What, m.guard.Private, m.guard.Allow = "logs", true, allow
	m.client = newDrainClient(&m.guard)
	return m
}

func newDrainClient(g *egress.Guard) *http.Client {
	return &http.Client{
		Timeout:       drainSendTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			Proxy:               nil,
			DialContext:         (&net.Dialer{Timeout: drainSendTimeout, Control: g.Control}).DialContext,
			TLSHandshakeTimeout: drainSendTimeout,
			MaxIdleConnsPerHost: 1,
			IdleConnTimeout:     90 * time.Second,
			ForceAttemptHTTP2:   true,
		},
	}
}

// AllowLoopbackLogDrains lets log drains deliver to this server's own
// addresses, which they never may in production (egress.Guard.AddrErr).
// For tests whose receivers listen on 127.0.0.1.
func (c *Core) AllowLoopbackLogDrains(allow bool) { c.logDrains.guard.AllowLoopback(allow) }

func (m *drainManager) get(id int64) *drain {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.byID[id]
}

func (c *Core) addLogDrain(r store.LogDrain, cfg drainConfig) (first bool) {
	m := c.logDrains
	m.mu.Lock()
	defer m.mu.Unlock()
	if c.ctx.Err() != nil {
		return false
	}
	d := &drain{
		id: r.ID, envID: r.EnvironmentID, kind: apitypes.LogDrainKind(r.Kind), name: r.Name, cfg: cfg,
		kick: make(chan struct{}, 1),
	}
	d.ctx, d.cancel = context.WithCancel(c.ctx)
	context.AfterFunc(d.ctx, d.conn.close)
	m.byID[d.id] = d
	env := m.envs[d.envID]
	if env == nil {
		env = newDrainEnv(d.envID)
		m.envs[d.envID] = env
	}
	first = !env.drained()
	list := append(append([]*drain(nil), *env.drains.Load()...), d)
	env.drains.Store(&list)
	return first
}

func (c *Core) removeLogDrain(id int64) {
	m := c.logDrains
	m.mu.Lock()
	defer m.mu.Unlock()
	d := m.byID[id]
	if d == nil {
		return
	}
	delete(m.byID, id)
	d.cancel()
	env := m.envs[d.envID]
	if env == nil {
		return
	}
	var list []*drain
	for _, o := range *env.drains.Load() {
		if o != d {
			list = append(list, o)
		}
	}
	env.drains.Store(&list)
	if len(list) == 0 && env.followers == 0 {
		delete(m.envs, env.id)
	}
}

func (c *Core) drainContainerEvent(serverID int64, ev node.ContainerEvent) {
	if ev.Labels.Service == "" || ev.Labels.Release == "" {
		return
	}
	switch ev.Action {
	case "destroy":
		m := c.logDrains
		m.mu.Lock()
		delete(m.last, ev.ContainerID)
		m.mu.Unlock()
	case "start", "restart":
		envID, err1 := strconv.ParseInt(ev.Labels.Environment, 10, 64)
		relID, err2 := strconv.ParseInt(ev.Labels.Release, 10, 64)
		if err1 != nil || err2 != nil {
			return
		}

		c.followContainer(serverID, envID, ev.ContainerID, relID, ev.Time.Add(-time.Second), nil, &ev.Labels)
	}
}

func (c *Core) followEnv(ctx context.Context, envID, serverID int64) {
	rows, err := c.store.ListDrainContainers(ctx, envID)
	if err != nil {
		c.log.Warn("log drains: list containers", "environment", envID, "err", err)
		return
	}
	if len(rows) == 0 || (serverID != 0 && rows[0].ServerID != serverID) {
		return
	}
	if _, err := c.runtimeFor(rows[0].ServerID); err != nil {
		return
	}
	since := time.Now()
	for _, r := range rows {
		c.followContainer(r.ServerID, envID, r.Release.ContainerID, r.Release.ID, since, &r, nil)
	}
}

func (c *Core) followServer(ctx context.Context, serverID int64) {
	if _, err := c.runtimeFor(serverID); err != nil {
		return
	}
	rows, err := c.store.ListFollowContainers(ctx, serverID)
	if err != nil {
		c.log.Warn("log followers: list containers", "server", serverID, "err", err)
		return
	}
	since := time.Now()
	for _, r := range rows {
		row := store.ListDrainContainersRow{
			Release: r.Release, Service: r.Service, Environment: r.Environment, ServerID: r.ServerID, Project: r.Project,
		}
		c.followContainer(r.ServerID, r.EnvironmentID, r.Release.ContainerID, r.Release.ID, since, &row, nil)
	}
}

func (c *Core) followContainer(serverID, envID int64, id string, releaseID int64, since time.Time, row *store.ListDrainContainersRow, labels *node.Labels) {
	m := c.logDrains
	m.mu.Lock()
	if c.ctx.Err() != nil {
		m.mu.Unlock()
		return
	}
	if f := m.follows[id]; f != nil {
		if f.env.id == envID {
			m.restart[id] = drainRestart{serverID: serverID, releaseID: releaseID, row: row, labels: labels}
		}
		m.mu.Unlock()
		return
	}
	env := m.envs[envID]
	if m.perServer[serverID] >= maxServerFollows && (env == nil || !env.drained()) {
		m.mu.Unlock()
		c.log.Debug("log followers: the server has enough followers; this container's errors aren't read", "server", serverID, "container", id)
		return
	}
	if env == nil {
		env = newDrainEnv(envID)
		m.envs[envID] = env
	}
	if at, ok := m.last[id]; ok {
		since = at.Add(time.Nanosecond)
	}
	f := &follower{env: env, server: serverID}
	m.follows[id] = f
	env.followers++
	m.perServer[serverID]++
	c.wg.Add(1)
	m.mu.Unlock()
	c.goCaught("following a container's logs", func() { c.follow(f, id, releaseID, since, row, labels) })
}

func (c *Core) follow(f *follower, id string, releaseID int64, since time.Time, row *store.ListDrainContainersRow, labels *node.Labels) {
	defer c.wg.Done()
	env, serverID := f.env, f.server
	var last time.Time
	defer func() {
		m := c.logDrains
		m.mu.Lock()
		if m.follows[id] == f {
			delete(m.follows, id)
		}
		env.followers--
		if env.followers == 0 && !env.drained() && m.envs[env.id] == env {
			delete(m.envs, env.id)
		}
		if m.perServer[serverID]--; m.perServer[serverID] <= 0 {
			delete(m.perServer, serverID)
		}
		if _, ok := m.last[id]; !last.IsZero() && (ok || len(m.last) < maxDrainResume) {
			m.last[id] = last
		}
		next, again := m.restart[id]
		delete(m.restart, id)
		m.mu.Unlock()
		if again {
			c.followContainer(next.serverID, env.id, id, next.releaseID, since, next.row, next.labels)
		}
	}()
	var src *logSource
	var err error
	if row != nil {
		src, err = c.releaseLogSource(row.Release, row.Project, row.Environment, row.Service)
	} else {
		src, err = c.logSource(env, serverID, releaseID, labels)
	}
	if err != nil {
		if c.ctx.Err() == nil {
			c.log.Warn("log followers: label container", "container", id, "err", err)
		}
		return
	}
	lines, err := c.runtime(serverID).Logs(c.ctx, id, node.LogOptions{Follow: true, Since: since})
	if err != nil {
		if c.ctx.Err() == nil && !errors.Is(err, node.ErrNotFound) {
			c.log.Warn("log followers: follow container", "container", id, "err", err)
		}
		return
	}
	f.errs.mu.Lock()
	f.errs.src = src
	f.errs.mu.Unlock()
	defer f.errs.end(c)
	for l := range lines {
		f.errs.line(c, l)
		if drains := *env.drains.Load(); len(drains) > 0 {
			r := drainLine(l, src)
			for _, d := range drains {
				c.enqueue(d, r)
			}
		}
		last = l.Time
	}
}

func (c *Core) logSource(env *drainEnv, serverID, releaseID int64, labels *node.Labels) (*logSource, error) {
	r, err := c.store.GetLogSource(c.ctx, releaseID)
	if err != nil {
		return nil, err
	}
	if r.EnvironmentID != env.id || r.ServerID != serverID {
		return nil, errors.New("the release runs elsewhere")
	}
	if labels != nil && (labels.Service != strconv.FormatInt(r.Release.ServiceID, 10) || labels.Project != strconv.FormatInt(r.ProjectID, 10)) {
		return nil, errors.New("the container's labels don't match its release")
	}
	return c.releaseLogSource(r.Release, r.Project, r.Environment, r.Service)
}

func (c *Core) enqueue(d *drain, r drainRecord) {
	d.mu.Lock()
	if len(d.queue) >= drainQueueLines || d.queued+len(r.Text) > drainQueueBytes || d.ctx.Err() != nil {
		d.mu.Unlock()
		d.dropped.Add(1)
		return
	}
	d.queue = append(d.queue, r)
	d.queued += len(r.Text)
	start, full := !d.running, len(d.queue) == drainBatchLines || d.queued >= drainBatchBytes
	d.running = true
	d.mu.Unlock()
	switch {
	case start:

		c.wg.Add(1)
		c.goCaught("delivering to a log drain", func() { c.sendDrain(d) })
	case full:
		select {
		case d.kick <- struct{}{}:
		default:
		}
	}
}

func (c *Core) sendDrain(d *drain) {
	defer c.wg.Done()
	batch := make([]drainRecord, 0, drainBatchLines)
	var buf bytes.Buffer
	for {
		if !d.waitBatch() {
			return
		}
		d.mu.Lock()
		n, size := 0, 0
		for n < len(d.queue) && n < drainBatchLines && size < drainBatchBytes {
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
		if !c.deliverCaught(d, batch, &buf) {
			return
		}
		clear(batch)
	}
}

func (c *Core) deliverCaught(d *drain, batch []drainRecord, buf *bytes.Buffer) (more bool) {
	more = true
	defer recovered(c.log, "delivering to a log drain")
	return c.deliverBatch(d, batch, buf)
}

func (d *drain) waitBatch() bool {
	select {
	case <-d.kick:
	default:
	}
	d.mu.Lock()
	full := len(d.queue) >= drainBatchLines || d.queued >= drainBatchBytes
	d.mu.Unlock()
	if full {
		return d.ctx.Err() == nil
	}
	t := time.NewTimer(drainBatchWait)
	defer t.Stop()
	select {
	case <-t.C:
	case <-d.kick:
	case <-d.ctx.Done():
		return false
	}
	return true
}

func (c *Core) deliverBatch(d *drain, batch []drainRecord, buf *bytes.Buffer) bool {
	wait := drainRetryMin
	for {
		err := c.logDrains.deliver(d.ctx, d, batch, buf)
		if err == nil {
			d.delivered(len(batch))
			return true
		}
		if d.ctx.Err() != nil {
			return false
		}
		if d.failed(err) {
			c.log.Warn("log drain failing", "drain", d.name, "environment", d.envID, "err", err)
		}
		t := time.NewTimer(wait)
		select {
		case <-t.C:
		case <-d.ctx.Done():
			t.Stop()
			return false
		}
		wait = min(wait*2, drainRetryMax)
	}
}

func (d *drain) delivered(n int) {
	d.sent.Add(int64(n))
	t := now()
	d.mu.Lock()
	d.sentAt, d.lastErr, d.errAt = &t, "", nil
	d.mu.Unlock()
}

func (d *drain) failed(err error) (wasOK bool) {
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

func (d *drain) status() apitypes.LogDrainStatus {
	d.mu.Lock()
	defer d.mu.Unlock()
	return apitypes.LogDrainStatus{
		Sent: d.sent.Load(), Dropped: d.dropped.Load(), LastError: d.lastErr, LastErrorAt: d.errAt, LastSentAt: d.sentAt,
	}
}
