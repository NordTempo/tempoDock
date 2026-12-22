package core

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/logdrains"
	"github.com/NordTempo/tempoDock/internal/core/redact"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Log followers (ADR 0046, ADR 0062). Each running service container has
// a follower: one runtime Logs stream (through the node link for a
// remote server) that ends with the container's output. Followers start
// from container start events, when the daemon starts, when a remote
// server reconnects or resyncs and when an environment gets its first
// drain. Every line is read for errors (errors_logs.go: a byte scan, no
// allocation for a plain line); in an environment with drains it also
// goes to each of them (logdrains.Drain.Enqueue).
//
// A remote server's followers share its node link's HTTP/2 connection,
// one stream each, so at most maxServerFollows containers of a server
// are followed for errors alone; containers of environments with drains
// are always followed.

const (
	maxDrainResume = 10_000

	maxServerFollows = 150
)

// drainBatchWait is logdrains.Deps.BatchWait, zero for its default;
// tests shorten it.
var drainBatchWait time.Duration

type drainManager struct {
	svc *logdrains.Service

	mu sync.Mutex

	envs map[int64]*drainEnv

	byID map[int64]*logdrains.Drain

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

	drains atomic.Pointer[[]*logdrains.Drain]

	followers int
}

func newDrainEnv(id int64) *drainEnv {
	env := &drainEnv{id: id}
	env.drains.Store(&[]*logdrains.Drain{})
	return env
}

func (env *drainEnv) drained() bool { return len(*env.drains.Load()) > 0 }

// logSource is a drain source with what core reads lines for: the
// release's redactor and its service, for errors.
type logSource struct {
	*logdrains.Source
	red       *redact.Redactor
	serviceID int64
}

func drainLine(l node.LogLine, src *logSource) logdrains.Record {
	text, _ := src.red.Line(l.Text)
	return logdrains.Record{Time: l.Time, Stream: l.Stream, Text: text, Src: src.Source}
}

func (c *Core) releaseLogSource(rel store.Release, project, env, service string) (*logSource, error) {
	red, err := c.releaseRedactor(rel)
	if err != nil {
		return nil, err
	}
	return &logSource{Source: logdrains.NewSource(project, env, service, rel.Number), red: red, serviceID: rel.ServiceID}, nil
}

func newDrainManager() *drainManager {
	return &drainManager{
		envs: map[int64]*drainEnv{}, byID: map[int64]*logdrains.Drain{},
		follows: map[string]*follower{}, perServer: map[int64]int{}, last: map[string]time.Time{},
		restart: map[string]drainRestart{},
	}
}

// AllowLoopbackLogDrains lets log drains deliver to this server's own
// addresses, which they never may in production (egress.Guard.AddrErr).
// For tests whose receivers listen on 127.0.0.1.
func (c *Core) AllowLoopbackLogDrains(allow bool) { c.logDrains.svc.AllowLoopback(allow) }

func (m *drainManager) get(id int64) *logdrains.Drain {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.byID[id]
}

func (c *Core) addLogDrain(r store.LogDrain, cfg logdrains.Config) (first bool) {
	m := c.logDrains
	m.mu.Lock()
	defer m.mu.Unlock()
	if c.ctx.Err() != nil {
		return false
	}
	d := m.svc.Open(r.ID, r.EnvironmentID, apitypes.LogDrainKind(r.Kind), r.Name, cfg)
	m.byID[r.ID] = d
	env := m.envs[r.EnvironmentID]
	if env == nil {
		env = newDrainEnv(r.EnvironmentID)
		m.envs[r.EnvironmentID] = env
	}
	first = !env.drained()
	list := append(append([]*logdrains.Drain(nil), *env.drains.Load()...), d)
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
	d.Close()
	env := m.envs[d.EnvID()]
	if env == nil {
		return
	}
	var list []*logdrains.Drain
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
		if l.Err != nil {
			return
		}
		f.errs.line(c, l)
		if ds := *env.drains.Load(); len(ds) > 0 {
			r := drainLine(l, src)
			for _, d := range ds {
				d.Enqueue(r)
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
