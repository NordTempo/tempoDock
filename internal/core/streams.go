package core

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/perms"
	"github.com/NordTempo/tempoDock/internal/core/redact"
	"github.com/NordTempo/tempoDock/internal/datapanel"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Stream delivers live items until it ends, ctx is done or send fails.
// Operations returning a Stream check permissions and load what they need
// first, so errors surface before a client starts reading. A stream calls
// ready once it is live (subscribed to the event bus, or attached to the
// runtime) and before its first send, so nothing published after a client
// sees "ready" is missed. An error before ready means nothing was sent.
// Each send delivers one or more items, written to the client together.
// It is datapanel.Stream, so the data panel's streams are core's too.
type Stream[T any] = datapanel.Stream[T]

// EventFilter narrows the event stream. Environment needs Project, and
// Service needs Environment. NoBuildLog leaves out build log lines, by far
// the most events there are: set it unless you print them.
type EventFilter struct {
	Project, Environment, Service string
	NoBuildLog                    bool
}

var eventPerms = map[apitypes.EventType]perms.Perm{
	apitypes.EventBuildLog: perms.LogsRead,
	apitypes.EventAudit:    perms.ActivityRead,
}

// Events streams live events the actor may see. When the client is too
// slow and events were dropped, it receives an EventLagged event and
// should refetch what it shows. Events queued while the client was being
// written to are sent together.
func (c *Core) Events(ctx context.Context, a Actor, f EventFilter) (Stream[LiveEvent], error) {
	if err := a.require(apitypes.ScopeRead, "following events"); err != nil {
		return nil, err
	}
	var pid, eid, sid int64
	switch {
	case f.Service != "":
		ss, err := c.serviceFor(ctx, a, ServiceRef{f.Project, f.Environment, f.Service}, apitypes.ScopeRead, "following events")
		if err != nil {
			return nil, err
		}
		pid, eid, sid = ss.project.ID, ss.env.ID, ss.svc.ID
	case f.Environment != "":
		es, err := c.envFor(ctx, a, EnvRef{f.Project, f.Environment}, apitypes.ScopeRead, "following events")
		if err != nil {
			return nil, err
		}
		pid, eid = es.project.ID, es.env.ID
	case f.Project != "":
		p, err := c.projectFor(ctx, a, f.Project, apitypes.ScopeRead, "following events")
		if err != nil {
			return nil, err
		}
		pid = p.ID
	}
	serverStats := a.readsServerStats()
	match := func(e busEvent) bool {
		if f.NoBuildLog && e.ev.Type == apitypes.EventBuildLog {
			return false
		}
		envID := e.envID
		if e.ev.Type == apitypes.EventProjectRenamed {
			envID = a.EnvironmentID
		}
		if !a.canSee(e.orgID, e.projectID, envID) || (e.serverStats && !serverStats) || (e.noServers && serverStats) || !e.seenBy(a) {
			return false
		}

		if p, ok := eventPerms[e.ev.Type]; ok && !a.holdsAt(p, e.projectID, e.envID, e.envKind) {
			return false
		}
		return (pid == 0 || e.projectID == pid) &&
			(eid == 0 || e.envID == eid || e.ev.Type == apitypes.EventProjectRenamed) &&
			(sid == 0 || e.serviceID == sid || e.ev.Type == apitypes.EventProjectRenamed)
	}

	reveal := func(e busEvent) bool { return a.revealsAt(e.projectID, e.envID, e.envKind) }
	closed, err := c.streams.open(a)
	if err != nil {
		return nil, err
	}
	return held(c, a, func(ctx context.Context, ready func(), send func(...LiveEvent) error) error {
		defer closed()
		sub := c.bus.subscribeAs(reveal, match)
		defer sub.close()
		ready()
		for {
			select {
			case <-ctx.Done():
				return nil
			case <-c.ctx.Done():
				return nil
			case ev := <-sub.ch:
				if err := send(sub.drain(ev)...); err != nil {
					return err
				}
			}
		}
	}), nil
}

// BuildLog opens a release's build log (empty if there is none yet), with
// secret values masked unless the actor may reveal them.
func (c *Core) BuildLog(ctx context.Context, a Actor, ref ServiceRef, number int64) (io.ReadCloser, error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeRead, "reading build logs")
	if err != nil {
		return nil, err
	}
	rel, err := c.releaseByNumber(ctx, ss, number)
	if err != nil {
		return nil, err
	}
	red, err := c.logRedactor(ctx, a, ss.envScope, rel)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(c.buildLogPath(rel.ID))
	if errors.Is(err, os.ErrNotExist) {
		return io.NopCloser(strings.NewReader("")), nil
	}
	if err != nil {
		return nil, err
	}
	return red.Reader(f), nil
}

// FollowBuildLog streams a release's build log: what's written so far, then
// new lines until the build phase ends. Secret values are masked unless the
// actor may reveal them.
func (c *Core) FollowBuildLog(ctx context.Context, a Actor, ref ServiceRef, number int64) (Stream[apitypes.BuildLogLine], error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeRead, "reading build logs")
	if err != nil {
		return nil, err
	}
	rel, err := c.releaseByNumber(ctx, ss, number)
	if err != nil {
		return nil, err
	}
	red, err := c.logRedactor(ctx, a, ss.envScope, rel)
	if err != nil {
		return nil, err
	}
	reveal := a.revealsIn(ss.envScope)
	building := func(status string) bool {
		return status == string(apitypes.ReleaseQueued) || status == string(apitypes.ReleaseBuilding)
	}
	return held(c, a, counted(c, a, func(ctx context.Context, ready func(), send func(...apitypes.BuildLogLine) error) error {

		sub := c.bus.subscribeAs(func(busEvent) bool { return reveal }, func(e busEvent) bool {
			return e.serviceID == ss.svc.ID &&
				((e.ev.BuildLog != nil && e.ev.BuildLog.ReleaseNumber == number) ||
					(e.ev.Release != nil && e.ev.Release.Number == number))
		})
		defer sub.close()
		ready()

		sent := 0
		var pos logCursor
		catchUp := func() error {
			return pos.read(c.buildLogPath(rel.ID), func(first int, lines []string) error {

				if skip := sent - first; skip > 0 {
					if skip >= len(lines) {
						return nil
					}
					first, lines = sent, lines[skip:]
				}
				batch := make([]apitypes.BuildLogLine, len(lines))
				for i, l := range lines {
					l, _ = red.Line(l)
					batch[i] = apitypes.BuildLogLine{ReleaseNumber: number, Seq: first + i, Text: l}
				}
				if err := send(batch...); err != nil {
					return err
				}
				sent = first + len(lines)
				return nil
			})
		}
		if err := catchUp(); err != nil {
			return err
		}
		cur, err := c.store.GetRelease(ctx, rel.ID)
		if err != nil || !building(cur.Status) {
			return err
		}
		for {
			select {
			case <-ctx.Done():
				return nil
			case <-c.ctx.Done():
				return nil
			case ev := <-sub.ch:
				if sub.takeLagged() {
					if err := catchUp(); err != nil {
						return err
					}
				}
				switch {
				case ev.BuildLog != nil && ev.BuildLog.Seq >= sent:
					if err := send(*ev.BuildLog); err != nil {
						return err
					}
					sent = ev.BuildLog.Seq + 1
				case ev.Release != nil && !building(string(ev.Release.Status)):
					return catchUp()
				}
			}
		}
	})), nil
}

const (
	logBatchLines = 1000
	logBatchBytes = 64 << 10
)

type logCursor struct {
	offset int64
	line   int
}

func (cur *logCursor) read(path string, fn func(first int, lines []string) error) error {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if _, err := f.Seek(cur.offset, io.SeekStart); err != nil {
		return err
	}
	r := bufio.NewReaderSize(f, logBatchBytes)
	lines := make([]string, 0, logBatchLines)
	var size int64
	flush := func() error {
		if len(lines) == 0 {
			return nil
		}
		if err := fn(cur.line, lines); err != nil {
			return err
		}
		cur.offset += size
		cur.line += len(lines)
		lines, size = lines[:0], 0
		return nil
	}
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return flush()
		}
		lines = append(lines, line[:len(line)-1])
		size += int64(len(line))
		if len(lines) == logBatchLines || size >= logBatchBytes {
			if err := flush(); err != nil {
				return err
			}
		}
	}
}

// LogQuery selects service log lines. Release 0 means the active release.
type LogQuery struct {
	Release int64
	Follow  bool
	// Tail is applied before Grep and Stderr, as Docker applies it: Tail 100
	// with a Grep keeps the matches among the last 100 lines, so nothing is
	// buffered to find 100 matches.
	Tail  int
	Since time.Time
	// Until ends the stream at the first line from then on. Like Grep it
	// is applied after Tail, so ask for every line (Tail 0) with it. Not
	// with Follow, which has no end.
	Until time.Time
	// Grep keeps only lines whose text contains it: plain text, smart
	// case like ripgrep's -S (all lower case matches any case, so "error"
	// finds "TypeError" and "ERROR"; an upper case letter makes it exact).
	Grep string
	// Stderr keeps only lines the container wrote to stderr.
	Stderr bool
}

func (q LogQuery) match(l apitypes.LogLine) bool {
	return (!q.Stderr || l.Stream == "stderr") && grepMatch(l.Text, q.Grep)
}

func grepMatch(text, pat string) bool {
	if pat == "" || strings.Contains(text, pat) {
		return true
	}
	if strings.ToLower(pat) != pat {
		return false
	}

	for i := 0; i+len(pat) <= len(text); i++ {
		if strings.EqualFold(text[i:i+len(pat)], pat) {
			return true
		}
	}
	return false
}

const savedLogLines = 200

func (c *Core) containerLogPath(releaseID int64) string {
	return filepath.Join(c.cfg.DataDir, "builds", strconv.FormatInt(releaseID, 10)+"-container.jsonl")
}

func (c *Core) saveContainerLogs(ctx context.Context, ss svcScope, releaseID int64) {
	rt := c.runtime(ss.env.ServerID)
	ids, err := rt.ReleaseContainers(ctx, c.labels(ss, releaseID))
	if err != nil || len(ids) == 0 {
		return
	}
	lines, err := rt.Logs(ctx, ids[0], node.LogOptions{Tail: savedLogLines})
	if err != nil {
		c.log.Warn("save container logs", "release", releaseID, "err", err)
		return
	}
	f, err := os.OpenFile(c.containerLogPath(releaseID), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		c.log.Warn("save container logs", "release", releaseID, "err", err)
		return
	}
	defer func() { _ = f.Close() }()
	enc := json.NewEncoder(f)
	for l := range lines {
		if l.Err != nil {
			c.log.Warn("save container logs", "release", releaseID, "err", l.Err)
			return
		}
		_ = enc.Encode(apitypes.LogLine{Time: l.Time, Stream: l.Stream, Text: l.Text})
	}
}

func readSavedLogs(path string) ([]apitypes.LogLine, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := []apitypes.LogLine{}
	for line := range strings.SplitSeq(strings.TrimSpace(string(b)), "\n") {
		var l apitypes.LogLine
		if json.Unmarshal([]byte(line), &l) == nil {
			out = append(out, l)
		}
	}
	return out, nil
}

// ServiceLogs streams a release container's output. A live release (active
// or deploying) is read from Docker. A release whose container is gone is
// read from its log archive on the server that ran it (ADR 0046; follow
// ends after the backlog), or, for a failed release on a server too old
// to keep logs, from the last lines saved on the control plane
// (saveContainerLogs). Every line goes out through sendLogs, which masks
// the release's secret values unless the actor may reveal them.
func (c *Core) ServiceLogs(ctx context.Context, a Actor, ref ServiceRef, q LogQuery) (Stream[apitypes.LogLine], error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeRead, "reading logs")
	if err != nil {
		return nil, err
	}
	if q.Follow && !q.Until.IsZero() {
		return nil, invalid("follow keeps going and until ends: ask for one of them")
	}
	var rel store.Release
	if q.Release != 0 {
		rel, err = c.releaseByNumber(ctx, ss, q.Release)
	} else {
		rel, err = c.store.GetActiveRelease(ctx, ss.svc.ID)
		if store.IsNotFound(err) {
			return nil, notFound("%s has no active release; pass a release number to see an earlier one", ss)
		}
	}
	if err != nil {
		return nil, err
	}
	red, err := c.logRedactor(ctx, a, ss.envScope, rel)
	if err != nil {
		return nil, err
	}
	live := rel.Status == string(apitypes.ReleaseActive) || !apitypes.ReleaseStatus(rel.Status).Done()
	// A stopped service's active release has no container (ADR 0050): its
	// output is read from the archive its stop made, if it was kept.
	if live && rel.ContainerID == "" && rel.LogsServerID == nil {
		if ss.svc.StoppedAt != nil && rel.Status == string(apitypes.ReleaseActive) {
			return nil, notFound("%s is stopped and the logs of release %d weren't kept; start it (`dock service start`) to see new output", ss, rel.Number)
		}
		return nil, notFound("release %d of %s never started a container; see its build log", rel.Number, ss)
	}
	return held(c, a, counted(c, a, func(ctx context.Context, ready func(), send func(...apitypes.LogLine) error) error {
		lines, serverID, err := c.openLogs(ctx, ss, rel, live, q)
		if err != nil {
			return err
		}
		ready()
		return c.nodeErr(serverID, sendLogs(lines, red, q, send))
	})), nil
}

func (c *Core) openLogs(ctx context.Context, ss svcScope, rel store.Release, live bool, q LogQuery) (<-chan node.LogLine, int64, error) {
	docker := func() (<-chan node.LogLine, int64, error) {
		if rel.ContainerID == "" {
			return nil, 0, node.ErrNotFound
		}
		lines, err := c.runtime(ss.env.ServerID).Logs(ctx, rel.ContainerID, node.LogOptions{Follow: q.Follow, Tail: q.Tail, Since: q.Since})
		return lines, ss.env.ServerID, c.nodeErr(ss.env.ServerID, err)
	}
	if live {
		lines, serverID, err := docker()
		switch {
		case !errors.Is(err, node.ErrNotFound):
			return lines, serverID, err
		case rel.LogsServerID == nil:
			return nil, 0, notFound("the container of release %d of %s is gone", rel.Number, ss)
		}

	}
	if rel.LogsServerID != nil {
		serverID := *rel.LogsServerID
		lines, err := c.runtime(serverID).ArchivedLogs(ctx, node.LogArchiveQuery{
			Service: strconv.FormatInt(ss.svc.ID, 10), Release: strconv.FormatInt(rel.ID, 10), Tail: q.Tail, Since: q.Since,
		})
		if !errors.Is(err, node.ErrNotFound) {
			return lines, serverID, c.nodeErr(serverID, err)
		}
	}
	if !live {
		if lines, serverID, err := docker(); !errors.Is(err, node.ErrNotFound) {
			return lines, serverID, err
		}
	}
	saved, err := readSavedLogs(c.containerLogPath(rel.ID))
	if err != nil {
		return nil, 0, err
	}
	if saved != nil && rel.Status == string(apitypes.ReleaseFailed) {
		saved = slices.DeleteFunc(saved, func(l apitypes.LogLine) bool { return l.Time.Before(q.Since) })
		if q.Tail > 0 && len(saved) > q.Tail {
			saved = saved[len(saved)-q.Tail:]
		}
		ch := make(chan node.LogLine, len(saved))
		for _, l := range saved {
			ch <- node.LogLine{Time: l.Time, Stream: l.Stream, Text: l.Text}
		}
		close(ch)
		return ch, 0, nil
	}
	switch {
	case rel.ContainerID == "":
		return nil, 0, notFound("release %d of %s never started a container; see its build log", rel.Number, ss)
	case rel.LogsServerID != nil:
		return nil, 0, notFound("the logs of release %d of %s are no longer kept; [logs] keep_days and keep_mb_per_service bound them", rel.Number, ss)
	}
	return nil, 0, notFound("the container of release %d of %s is gone and its logs weren't kept", rel.Number, ss)
}

func sendLogs(lines <-chan node.LogLine, red *redact.Redactor, q LogQuery, send func(...apitypes.LogLine) error) error {
	batch := make([]apitypes.LogLine, 0, logSendBatch)
	ended := false
	var failed error
	add := func(l node.LogLine) {
		if l.Err != nil {
			failed = l.Err
			return
		}
		if ended = ended || !q.Until.IsZero() && !l.Time.Before(q.Until); ended {
			return
		}
		text, _ := red.Line(l.Text)
		if ll := (apitypes.LogLine{Time: l.Time, Stream: l.Stream, Text: text}); q.match(ll) {
			batch = append(batch, ll)
		}
	}
	for l := range lines {
		batch = batch[:0]
		add(l)
		open := true
	drain:
		for open && len(batch) < logSendBatch {
			select {
			case l, ok := <-lines:
				if open = ok; ok {
					add(l)
				}
			default:
				break drain
			}
		}
		if len(batch) > 0 {
			if err := send(batch...); err != nil {
				return err
			}
		}
		if failed != nil && !ended {
			return failed
		}
		if !open || ended {
			return nil
		}
	}
	return nil
}

const logSendBatch = 256

// Live streams are held open (an event stream with a subscription and
// its buffer, which every published event walks; a log follow with a
// connection to its server): a person or a token has maxActorStreams at
// once (a tab or a `dock logs -f` each), and the server maxStreams. On the
// public demo (ADR 0100) every visitor is the same person, so the bound
// is per session there: one visitor's tabs can't take everyone's.
const (
	maxActorStreams = 32
	maxStreams      = 4096
)

type streamCounts struct {
	mu sync.Mutex

	by    map[[3]int64]int
	total int

	perSession bool
}

func (s *streamCounts) open(a Actor) (closed func(), err error) {
	key := [3]int64{a.UserID, a.TokenID, 0}
	if a.TokenID != 0 {
		key[0] = 0
	} else if s.perSession {
		key[2] = a.SessionID
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case key != [3]int64{} && s.by[key] >= maxActorStreams:
		return nil, errf(apitypes.CodeRateLimited, "%s already follows %d live streams, the most at once; close a tab or a command that follows one", a, maxActorStreams)
	case s.total >= maxStreams:
		return nil, errf(apitypes.CodeRateLimited, "the server already serves %d live streams, the most at once; try again in a moment", maxStreams)
	}
	if s.by == nil {
		s.by = map[[3]int64]int{}
	}
	s.by[key]++
	s.total++
	return sync.OnceFunc(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.total--
		if s.by[key]--; s.by[key] <= 0 {
			delete(s.by, key)
		}
	}), nil
}
