package core

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"strconv"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/node/remote"
	"github.com/NordTempo/tempoDock/internal/store"
)

// A release's token sends for as long as the release is its service's,
// and for traceTokenGrace after: a token is in every container of its
// release, so one taken from an old release would otherwise send as the
// service for good (ADR 0075).

const traceTokenGrace = time.Hour

type spoolClock struct {
	asOf time.Time

	flowing bool
}

func (k *spoolClock) at(now time.Time) time.Time {
	if k.flowing {
		return now
	}
	return k.asOf
}

func (k *spoolClock) forwarded(t time.Time, full bool) {
	if k.flowing || !full {
		k.asOf = t
	}
	k.flowing = !full
}

func (k *spoolClock) stopped(t time.Time) {
	if k.flowing {
		k.asOf = t
	}
	k.flowing = false
}

var errTracingOff = errors.New("tracing is off")

var traceSpools = []node.Spool{node.SpoolSpans, node.SpoolMetrics}

func traceSource(sp spoolOf) string {
	return string(sp.spool) + ":server:" + strconv.FormatInt(sp.server, 10)
}

func (c *Core) tracesRun() (*analytics.Client, int64, context.Context) {
	c.traces.mu.Lock()
	defer c.traces.mu.Unlock()
	return c.traces.client, c.traces.serverID, c.traces.runCtx
}

func (c *Core) forwardTracesFrom(serverID int64) {
	c.traces.mu.Lock()
	defer c.traces.mu.Unlock()
	if c.ctx.Err() != nil || c.traces.client == nil {
		return
	}
	if c.traces.forwarding == nil {
		c.traces.forwarding = map[spoolOf]bool{}
	}
	for _, which := range traceSpools {
		sp := spoolOf{serverID, which}
		if !c.traces.forwarding[sp] {
			c.traces.forwarding[sp] = true
			c.goCounted("forwarding a trace spool", func() { c.forwardTraceSpool(sp) })
		}
	}
}

func (c *Core) forwardTraceSpool(sp spoolOf) {
	defer func() {
		c.traces.mu.Lock()
		delete(c.traces.forwarding, sp)
		c.traces.mu.Unlock()
	}()
	retry := forwardRetryMin
	var clock spoolClock
	for c.ctx.Err() == nil {
		wake := c.waitWake()
		err := c.forwardTraceSpoolOnce(sp, &clock)
		var timer <-chan time.Time
		switch {
		case err == nil, errors.Is(err, errNotReady):
			retry = forwardRetryMin
		case errors.Is(err, errTracingOff), store.IsNotFound(err):
			return
		default:
			c.log.Warn("traces: forward a trace spool", "server", sp.server, "spool", sp.spool, "err", err, "retry", retry)
			timer = time.After(retry)
			retry = min(2*retry, forwardRetryMax)
		}
		select {
		case <-c.ctx.Done():
			return
		case <-wake:
		case <-timer:
		}
	}
}

func (c *Core) forwardTraceSpoolOnce(sp spoolOf, clock *spoolClock) error {
	defer func() { clock.stopped(now()) }()
	serverID := sp.server
	need := remote.TraceIngestProtocol
	if sp.spool == node.SpoolMetrics {
		need = remote.MetricsProtocol
	}
	if serverID != c.localID {
		if _, err := c.store.GetServer(c.ctx, serverID); err != nil {
			return err
		}
	}
	cl, traceServer, run := c.tracesRun()
	switch {
	case cl == nil:
		return errTracingOff
	case !c.online(serverID) || !c.online(traceServer):
		return errNotReady
	case serverID != c.localID && c.nodes.State(serverID).Hello.Protocol < need:
		return errNotReady
	}
	source := traceSource(sp)
	ctx, cancel := context.WithCancel(run)
	defer cancel()
	cur, err := cl.SpansCursor(ctx, source)
	if err != nil {
		return err
	}
	rt := c.runtime(serverID)
	tail, err := rt.TailSpool(ctx, sp.spool, cur)
	if err != nil {
		return err
	}
	maxBytes := int64(c.cfg.Traces.MaxGB) << 30
	write := func(lines []byte, pos uint64) error {
		_, err := cl.WriteSpanLines(ctx, source, pos, lines, analytics.TraceLimits{
			ServiceDay: c.cfg.Traces.ServiceDaySpans, OrgDay: c.cfg.Traces.OrgDaySpans,
			ErrorDay: c.cfg.Traces.ErrorDaySpans, MaxBytes: maxBytes,
		})
		return err
	}
	if sp.spool == node.SpoolMetrics {
		write = func(lines []byte, pos uint64) error {
			_, err := cl.WriteMetricLines(ctx, source, pos, lines, analytics.MetricLimits{
				Series: c.cfg.Traces.MetricSeries, Names: c.cfg.Traces.MetricNames, MaxBytes: maxBytes,
			})
			return err
		}
	}
	for b := range tail {
		if b.Skipped {
			c.log.Warn("traces: a server's spool was full and dropped lines before they reached the trace store", "server", serverID, "spool", sp.spool)
		}
		arrived := now()
		lines, dropped, ended, err := c.boundLines(ctx, serverID, b.Events, clock.at(arrived))
		if err != nil {
			return err
		}
		if dropped > 0 {
			c.log.Warn("traces: dropped lines that don't name a service of the server that sent them", "server", serverID, "spool", sp.spool, "lines", dropped)
		}
		if ended > 0 {
			c.log.Warn("traces: dropped lines sent with the token of a release that was replaced or failed over an hour before", "server", serverID, "spool", sp.spool, "lines", ended)
		}
		if err := write(lines, b.Position); err != nil {
			return err
		}
		clock.forwarded(arrived, b.Count >= node.SpoolBatchEvents)
		if err := rt.AckSpool(ctx, sp.spool, b.Position, b.Count); err != nil {
			return err
		}
	}
	if ctx.Err() != nil || !c.online(serverID) {
		return errNotReady
	}
	return errTailEnded
}

func (c *Core) boundLines(ctx context.Context, serverID int64, lines []byte, asOf time.Time) (out []byte, dropped, ended int, err error) {
	type claim struct {
		Org     int64 `json:"org"`
		Project int64 `json:"project"`
		Env     int64 `json:"env"`
		Service int64 `json:"service"`
		Release int64 `json:"release"`
	}
	var claims []claim
	var raw [][]byte
	var rels []int64
	for line := range bytes.SplitSeq(lines, []byte{'\n'}) {
		if len(line) == 0 {
			continue
		}
		var cl claim
		if json.Unmarshal(line, &cl) != nil || cl.Service == 0 {
			dropped++
			continue
		}
		claims, raw = append(claims, cl), append(raw, line)
		if cl.Release != 0 {
			rels = append(rels, cl.Release)
		}
	}
	if len(claims) == 0 {
		return nil, dropped, 0, nil
	}
	scopes, err := c.store.ListServerServiceScopes(ctx, serverID)
	if err != nil {
		return nil, 0, 0, err
	}
	of := make(map[int64]store.ListServerServiceScopesRow, len(scopes))
	for _, sc := range scopes {
		of[sc.ID] = sc
	}
	senders, err := c.releaseSenders(ctx, rels, asOf)
	if err != nil {
		return nil, 0, 0, err
	}
	out = make([]byte, 0, len(lines))
	for i, cl := range claims {
		sc, ok := of[cl.Service]
		switch {
		case !ok || sc.EnvironmentID != cl.Env || sc.ProjectID != cl.Project || sc.OrgID != cl.Org ||
			(cl.Release != 0 && senders[cl.Release].service != cl.Service):
			dropped++
		case senders[cl.Release].over:
			ended++
		default:
			out = append(append(out, raw[i]...), '\n')
		}
	}
	return out, dropped, ended, nil
}

type releaseSender struct {
	service int64

	over bool
}

// releaseSenders is the service of each release, and whether its token
// stopped counting (traceTokenGrace) before asOf; a zero asOf, when
// nothing says when the spans arrived, ends none.
func (c *Core) releaseSenders(ctx context.Context, rels []int64, asOf time.Time) (map[int64]releaseSender, error) {
	if len(rels) == 0 {
		return nil, nil
	}
	rows, err := c.store.ListReleaseServices(ctx, uniq(rels))
	if err != nil {
		return nil, err
	}
	out := make(map[int64]releaseSender, len(rows))
	for _, r := range rows {
		at := releaseEnded(r)
		out[r.ID] = releaseSender{service: r.ServiceID, over: at != nil && !asOf.IsZero() && at.Add(traceTokenGrace).Before(asOf)}
	}
	return out, nil
}

func releaseEnded(r store.ListReleaseServicesRow) *time.Time {
	switch apitypes.ReleaseStatus(r.Status) {
	case apitypes.ReleaseFailed:
		return r.FinishedAt
	case apitypes.ReleaseSuperseded:
		if r.ReplacedAt != nil {
			return r.ReplacedAt
		}
		return r.FinishedAt
	default:
		return nil
	}
}
