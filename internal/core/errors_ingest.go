package core

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/alerts"
	"github.com/NordTempo/tempoDock/internal/core/sitewatch"
	"github.com/NordTempo/tempoDock/internal/errparse"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Error issues (ADR 0062, "One place for errors"): errors from three
// sources, grouped by fingerprint per service.
//
//   - logs: log followers find errors in containers' output as it is
//     written (errors_logs.go);
//   - frontend: browser errors Dock Analytics collected, read from each
//     batch the forwarder sends the store (frontendErrors), grouped by the
//     store's own error group ("fe:<group>"), so counts are exact;
//   - traffic: a minute in which a service answered at least
//     trafficErrorMin requests with 5xx, and at least 1 in
//     trafficErrorShare of its requests (trafficErrors).
//
// A release that fails before it goes live is a source too, but for the
// noise of the failed deploy itself: what the app logged about Dock's
// health probe getting a 404, and what it wrote while Dock stopped it.
// Its log errors wait in the sink while it deploys (logFate).
//
// Each source adds to the error sink in memory without blocking. On the
// statistics tick (once a minute, nothing of its own) the sink's issues
// are written in one transaction: a new fingerprint opens an issue, a
// known one counts again and a resolved one regresses. New and regressed
// issues raise alerts, and so does an ongoing one that begins to spike;
// its alert resolves when the spike ends. The sink is bounded per service and in all, and a
// batch opens at most maxNewIssues issues per service, so a flood of
// unique errors can't blow up memory or the table.

const (
	maxPendingPerService = 50
	maxPending           = 2000

	maxNewIssues     = 10
	maxServiceIssues = 1000

	trafficErrorMin   = 5
	trafficErrorShare = 0.05

	errorNewFor = 24 * time.Hour

	errorAlertsPerService = 3
)

const (
	trafficFingerprint = "traffic:5xx"
	frontendPrefix     = "fe:"

	errorAlertKey = "errors:"
)

type errorSink struct {
	mu      sync.Mutex
	pending map[errorKey]*pendingError

	perService map[int64]int

	dropped int
}

type errorKey struct {
	service     int64
	fingerprint string
}

type pendingError struct {
	source                 apitypes.ErrorSource
	title, culprit, sample string
	count                  int64
	first, last            time.Time

	release, releaseID, server int64
}

func (s *errorSink) add(service int64, fingerprint string, e pendingError) {
	k := errorKey{service, fingerprint}
	s.mu.Lock()
	defer s.mu.Unlock()
	if p := s.pending[k]; p != nil {
		p.count += e.count
		if e.first.Before(p.first) {
			p.first = e.first
		}
		if !e.last.Before(p.last) {
			p.last, p.title, p.culprit, p.sample = e.last, e.title, e.culprit, e.sample
			p.release, p.releaseID, p.server = e.release, e.releaseID, e.server
		}
		return
	}
	if s.perService[service] >= maxPendingPerService || len(s.pending) >= maxPending {
		s.dropped++
		return
	}
	if s.pending == nil {
		s.pending, s.perService = map[errorKey]*pendingError{}, map[int64]int{}
	}
	s.pending[k] = &e
	s.perService[service]++
}

func (s *errorSink) take() (map[errorKey]*pendingError, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out, dropped := s.pending, s.dropped
	s.pending, s.perService, s.dropped = nil, nil, 0
	return out, dropped
}

func (c *Core) errorsTick(ctx context.Context, now time.Time) {
	c.flushQuietErrors(now)
	batch, dropped := c.issues.take()
	if dropped > 0 {
		c.log.Warn("errors: dropped errors past the sink's bounds", "errors", dropped)
	}
	if len(batch) > 0 {
		events, err := c.writeErrors(ctx, batch, now)
		if err != nil {
			c.log.Warn("errors: store issues", "err", err)
		}
		for _, ev := range events {
			if ev.kind == issueBusy {
				c.spikeAlert(ctx, ev, now)
			} else {
				c.issueAlert(ctx, ev, now)
			}
		}
	}
	c.stops.prune(now)
	c.endSpikeAlerts(ctx, now)
	c.expireErrorAlerts(ctx, now)
}

type issueEvent struct {
	issue  store.ErrorIssue
	target store.GetErrorTargetRow
	kind   issueEventKind
	// wasIgnored: a regressed issue came back from being ignored for a
	// while.
	wasIgnored bool
}

type issueEventKind int

const (
	issueOpened issueEventKind = iota
	issueRegressed
	// issueBusy: an ongoing issue had errorSpikeMin errors in an hour,
	// enough that it may spike.
	issueBusy
)

func (c *Core) writeErrors(ctx context.Context, batch map[errorKey]*pendingError, now time.Time) ([]issueEvent, error) {
	var events []issueEvent
	var held []errorKey
	dropped := 0
	err := c.store.Tx(ctx, func(q *store.Queries) error {
		events, held, dropped = events[:0], held[:0], 0
		targets := map[int64]*store.GetErrorTargetRow{}
		fates := map[releaseKey]logFate{}
		opened := map[int64]int{}
		ongoing := map[int64]issueEvent{}
		for k, p := range batch {
			t, ok := targets[k.service]
			if !ok {
				row, err := q.GetErrorTarget(ctx, k.service)
				if err != nil && !store.IsNotFound(err) {
					return err
				}
				if err == nil && row.Archived == 0 {
					t = &row
				}
				targets[k.service] = t
			}
			if t == nil || p.server != 0 && p.server != t.ServerID {
				continue
			}
			release, err := errorRelease(ctx, q, k.service, p, t)
			if err != nil {
				return err
			}
			if p.source == apitypes.ErrorFromLogs && release != 0 && release != t.ActiveRelease {
				rk := releaseKey{k.service, release}
				fate, ok := fates[rk]
				if !ok {
					if fate, err = c.logErrorFate(ctx, q, rk); err != nil {
						return err
					}
					fates[rk] = fate
				}
				if fate.held {
					held = append(held, k)
					continue
				}
				if fate.noise(p) {
					continue
				}
			}
			cur, err := q.GetErrorIssueByFingerprint(ctx, store.GetErrorIssueByFingerprintParams{ServiceID: k.service, Fingerprint: k.fingerprint})
			switch {
			case store.IsNotFound(err):
				if opened[k.service] >= maxNewIssues {
					dropped++
					continue
				}
				if opened[k.service] == 0 {
					n, err := q.CountServiceErrorIssues(ctx, k.service)
					if err != nil {
						return err
					}
					if n >= maxServiceIssues {
						opened[k.service] = maxNewIssues
						dropped++
						continue
					}
				}
				opened[k.service]++
				cur, err = q.CreateErrorIssue(ctx, store.CreateErrorIssueParams{
					OrgID: t.OrgID, ProjectID: t.ProjectID, EnvironmentID: t.EnvironmentID, ServiceID: k.service,
					Fingerprint: k.fingerprint, Source: string(p.source), Title: p.title, Culprit: p.culprit, Sample: p.sample,
					Count: p.count, FirstSeen: p.first.UTC(), LastSeen: p.last.UTC(), FirstRelease: release, LastRelease: release,
				})
				if err != nil {
					return err
				}
				if p.source != apitypes.ErrorFromFrontend {
					events = append(events, issueEvent{issue: cur, target: *t})
				}
			case err != nil:
				return err
			default:
				upd := store.UpdateErrorIssueSeenParams{
					ID: cur.ID, Count: cur.Count + p.count, Title: cur.Title, Culprit: cur.Culprit, Sample: cur.Sample,
					LastSeen: cur.LastSeen, LastRelease: cur.LastRelease, RegressedAt: cur.RegressedAt,
				}
				if !p.last.Before(cur.LastSeen) {
					upd.Title, upd.Culprit, upd.Sample, upd.LastSeen = p.title, p.culprit, p.sample, p.last.UTC()
					if release != 0 {
						upd.LastRelease = release
					}
				}
				ignored := cur.IgnoredAt != nil && !ignoreEnds(cur.IgnoredUntil, cur.IgnoredUntilCount, upd.Count, now)
				regressed := cur.ResolvedAt != nil && !ignored
				if regressed {
					at := now.UTC()
					upd.RegressedAt = &at
				}
				if ignored {
					upd.ResolvedAt, upd.ResolvedBy = cur.ResolvedAt, cur.ResolvedBy
				}
				if cur.IgnoredAt != nil && !ignored {
					if err := q.ReopenErrorIssue(ctx, cur.ID); err != nil {
						return err
					}
				}
				if err := q.UpdateErrorIssueSeen(ctx, upd); err != nil {
					return err
				}
				cur.Count = upd.Count
				if regressed {
					ev := issueEvent{target: *t, kind: issueRegressed, wasIgnored: cur.IgnoredAt != nil}
					cur.ResolvedAt, cur.ResolvedBy, cur.RegressedAt, cur.LastRelease = nil, "", upd.RegressedAt, upd.LastRelease
					cur.Title, cur.Culprit, cur.Sample, cur.LastSeen = upd.Title, upd.Culprit, upd.Sample, upd.LastSeen
					cur.IgnoredAt, cur.IgnoredUntil, cur.IgnoredUntilCount, cur.IgnoredUntilSpike = nil, nil, 0, false
					ev.issue = cur
					events = append(events, ev)
				}
			}
			hour := p.last.Unix() - p.last.Unix()%3600
			if err := q.AddErrorCount(ctx, store.AddErrorCountParams{IssueID: cur.ID, Hour: hour, Count: p.count}); err != nil {
				return err
			}
			if state := issueState(cur, now); state == apitypes.ErrorOngoing || state == apitypes.ErrorIgnored && cur.IgnoredUntilSpike {
				ongoing[cur.ID] = issueEvent{issue: cur, target: *t, kind: issueBusy}
			}
		}
		return busyIssues(ctx, q, ongoing, now, &events)
	})
	if dropped > 0 {
		c.log.Warn("errors: services had more new issues than a minute opens; their errors were dropped", "issues", dropped)
	}
	if err == nil {
		for _, k := range held {
			c.issues.add(k.service, k.fingerprint, *batch[k])
		}
	}
	return events, err
}

// busyIssues adds to events the ongoing issues that had errorSpikeMin
// errors in the last full hour or the one running.
func busyIssues(ctx context.Context, q *store.Queries, ongoing map[int64]issueEvent, now time.Time, events *[]issueEvent) error {
	if len(ongoing) == 0 {
		return nil
	}
	from, before := usualWindow(now)
	busy, err := q.ListBusyErrorIssues(ctx, store.ListBusyErrorIssuesParams{Ids: slices.Collect(maps.Keys(ongoing)), FromHour: before, MinCount: errorSpikeMin})
	if err != nil || len(busy) == 0 {
		return err
	}
	ids := make([]int64, len(busy))
	for x, b := range busy {
		ids[x] = b.IssueID
	}
	sums, err := q.SumErrorCounts(ctx, store.SumErrorCountsParams{Ids: ids, FromHour: from, BeforeHour: before})
	if err != nil {
		return err
	}
	week := make(map[int64]int64, len(sums))
	for _, n := range sums {
		week[n.IssueID] = n.Count
	}
	for _, b := range busy {
		ev := ongoing[b.IssueID]
		if float64(b.Count) >= errorSpikeTimes*usualRate(week[b.IssueID], ev.issue.FirstSeen, now) {
			*events = append(*events, ev)
		}
	}
	return nil
}

type releaseKey struct{ service, number int64 }

type logFate struct {
	held bool

	failed bool

	healthPath string

	stopAt time.Time
}

func (f logFate) noise(p *pendingError) bool {
	if !f.failed {
		return false
	}
	if !f.stopAt.IsZero() && !p.first.Before(f.stopAt) {
		return true
	}
	return probe404(p.title, f.healthPath) || probe404(p.sample, f.healthPath)
}

func probe404(text, path string) bool {
	if path == "" || !hasWord(text, "404", isDigit) {
		return false
	}
	return hasWord(text, path, func(b byte) bool {
		return b == '/' || b == '-' || b == '_' || b == '.' || isDigit(b) || b|0x20 >= 'a' && b|0x20 <= 'z'
	})
}

func isDigit(b byte) bool { return b >= '0' && b <= '9' }

func hasWord(text, word string, part func(byte) bool) bool {
	for from := 0; ; {
		i := strings.Index(text[from:], word)
		if i < 0 {
			return false
		}
		start := from + i
		end := start + len(word)
		before := start == 0 || word[0] == '/' || !part(text[start-1])
		if before && (end == len(text) || !part(text[end])) {
			return true
		}
		from = start + 1
	}
}

func (c *Core) logErrorFate(ctx context.Context, q *store.Queries, k releaseKey) (logFate, error) {
	r, err := q.GetReleaseByNumber(ctx, store.GetReleaseByNumberParams{ServiceID: k.service, Number: k.number})
	if store.IsNotFound(err) {
		return logFate{}, nil
	}
	if err != nil {
		return logFate{}, err
	}
	switch status := apitypes.ReleaseStatus(r.Status); {
	case status == apitypes.ReleaseFailed || status == apitypes.ReleaseCanceled:
		f := logFate{failed: true, stopAt: c.stops.at(k)}

		if cfg, err := c.openConfig(r); err == nil {
			f.healthPath = cfg.HealthCheckPath
		}
		return f, nil
	case !status.Done():
		return logFate{held: true}, nil
	}
	return logFate{}, nil
}

type releaseStops struct {
	mu sync.Mutex
	m  map[releaseKey]time.Time
}

const stopsKept = 10 * time.Minute

func (s *releaseStops) mark(k releaseKey, t time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		s.m = map[releaseKey]time.Time{}
	}
	s.m[k] = t
}

func (s *releaseStops) at(k releaseKey) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.m[k]
}

func (s *releaseStops) prune(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, t := range s.m {
		if now.Sub(t) > stopsKept {
			delete(s.m, k)
		}
	}
}

func errorRelease(ctx context.Context, q *store.Queries, service int64, p *pendingError, t *store.GetErrorTargetRow) (int64, error) {
	if p.release != 0 {
		return p.release, nil
	}
	if p.releaseID != 0 {
		r, err := q.GetRelease(ctx, p.releaseID)
		switch {
		case err == nil && r.ServiceID == service:
			return r.Number, nil
		case err != nil && !store.IsNotFound(err):
			return 0, err
		}
	}
	return t.ActiveRelease, nil
}

func (c *Core) issueAlert(ctx context.Context, ev issueEvent, now time.Time) {
	i := ev.issue
	where := serviceKey(ev.target.Project, ev.target.Environment, ev.target.Service) + ": " + cutText(i.Title, 120)
	s := issueSignal(ev, "new")
	s.Kind, s.Title, s.Message, s.Target.Release = apitypes.AlertNewError, "New error in "+where, "First seen "+inRelease(i.FirstRelease)+".", i.FirstRelease
	if ev.kind == issueRegressed {
		s = issueSignal(ev, "regressed")
		s.Kind, s.Title, s.Target.Release = apitypes.AlertErrorRegressed, "Error back in "+where, i.LastRelease
		s.Message = "It was resolved, and was seen again " + inRelease(i.LastRelease) + "."
		if ev.wasIgnored {
			s.Message = "It was ignored for a while, and was seen again " + inRelease(i.LastRelease) + "."
		}
	}
	c.raiseIssueAlert(ctx, s, i, now)
}

// spikeAlert raises the spike alert of a busy issue that spikes, unless
// it is open already or its service has as many error alerts open as it
// may: endSpikeAlerts resolves it when the spike ends. An issue ignored
// until it spikes comes back first, if the spike began after it was
// ignored.
func (c *Core) spikeAlert(ctx context.Context, ev issueEvent, now time.Time) {
	s := issueSignal(ev, "spike")
	if _, open := c.alerting.Open(s.Key); open || c.serviceAlertsFull(ev.issue.ServiceID) {
		return
	}
	spike, err := c.issueSpike(ctx, ev.issue, now)
	if err != nil || spike == nil {
		if err != nil {
			c.log.Warn("errors: read an issue's counts", "issue", ev.issue.ID, "err", err)
		}
		return
	}
	if ev.issue.IgnoredAt != nil {
		if !spike.Since.After(*ev.issue.IgnoredAt) {
			return
		}
		if err := c.store.ReopenErrorIssue(ctx, ev.issue.ID); err != nil {
			c.log.Warn("errors: reopen an issue ignored until it spiked", "issue", ev.issue.ID, "err", err)
			return
		}
	}
	t := ev.target
	s.Kind = apitypes.AlertErrorSpike
	s.Title = "Error spiking in " + serviceKey(t.Project, t.Environment, t.Service) + ": " + cutText(ev.issue.Title, 120)
	s.Message = "Since " + spike.Since.Format("15:04") + " UTC, against " + perHour(spike.Usual) + " usually."
	c.raiseIssueAlert(ctx, s, ev.issue, now)
}

// endSpikeAlerts resolves the spike alerts of issues no longer spiking,
// once an hour (again on the next tick if a read failed): within an hour
// counts only grow, so a spike can't end.
func (c *Core) endSpikeAlerts(ctx context.Context, now time.Time) {
	hour := now.Truncate(time.Hour).Unix()
	if c.spikesChecked.Load() == hour {
		return
	}
	checked := true
	open := c.alerting.Find(func(a store.Alert) bool {
		return a.Kind == string(apitypes.AlertErrorSpike) && strings.HasPrefix(a.Key, errorAlertKey)
	})
	for _, a := range open {
		_, id, _ := strings.Cut(strings.TrimPrefix(a.Key, errorAlertKey), ":spike:")
		issue, err := strconv.ParseInt(id, 10, 64)
		if err != nil {
			continue
		}
		r, err := c.store.GetErrorIssue(ctx, issue)
		var spike *apitypes.ErrorSpike
		switch {
		case err == nil && issueState(r.ErrorIssue, now) == apitypes.ErrorOngoing:
			if spike, err = c.issueSpike(ctx, r.ErrorIssue, now); err != nil {
				c.log.Warn("errors: read an issue's counts", "issue", issue, "err", err)
				checked = false
				continue
			}
		case err != nil && !store.IsNotFound(err):
			c.log.Warn("errors: read a spiking issue", "issue", issue, "err", err)
			checked = false
			continue
		}
		if spike == nil {
			c.alerting.Resolve(ctx, a.Key, now)
		}
	}
	if checked {
		c.spikesChecked.Store(hour)
	}
}

// issueSpike is issue i's spike at t from its kept hourly counts, nil when
// it doesn't spike.
func (c *Core) issueSpike(ctx context.Context, i store.ErrorIssue, t time.Time) (*apitypes.ErrorSpike, error) {
	from, before := usualWindow(t)
	counts, err := c.store.ListErrorIssueCounts(ctx, store.ListErrorIssueCountsParams{IssueID: i.ID, Hour: from})
	if err != nil {
		return nil, err
	}
	since := trendStart(t)
	trend := make([]int64, errorTrendHours)
	var week int64
	for _, n := range counts {
		if n.Hour < before {
			week += n.Count
		}
		addTrend(trend, since, n.Hour, n.Count)
	}
	return errorSpike(trend, week, i.FirstSeen, t), nil
}

func perHour(usual float64) string {
	if usual < 1 {
		return "less than 1 an hour"
	}
	return "about " + strconv.FormatFloat(math.Round(usual), 'f', 0, 64) + " an hour"
}

// issueSignal is the alert about ev's issue under errors:<service>:<what>:<issue>.
func issueSignal(ev issueEvent, what string) alerts.Signal {
	t, i := ev.target, ev.issue
	return alerts.Signal{
		Severity: apitypes.SeverityWarning,
		Key:      errorAlertKey + strconv.FormatInt(i.ServiceID, 10) + ":" + what + ":" + strconv.FormatInt(i.ID, 10),
		Command:  "dock errors show " + strconv.FormatInt(i.ID, 10),
		Target:   &apitypes.AlertTarget{ErrorIssue: i.ID},
		Project:  t.Project, Environment: t.Environment, Service: t.Service, ProjectID: t.ProjectID, ServiceID: i.ServiceID,
	}
}

// raiseIssueAlert raises s unless its service has errorAlertsPerService
// alerts about issues open already.
func (c *Core) raiseIssueAlert(ctx context.Context, s alerts.Signal, i store.ErrorIssue, now time.Time) {
	if c.serviceAlertsFull(i.ServiceID) {
		c.log.Info("errors: an issue without an alert; its service has enough open", "issue", i.ID, "service", i.ServiceID)
		return
	}
	c.alerting.Raise(ctx, s, now)
}

// serviceAlertsFull says whether service has errorAlertsPerService error
// alerts open, so no more are raised.
func (c *Core) serviceAlertsFull(service int64) bool {
	prefix := errorAlertKey + strconv.FormatInt(service, 10) + ":"
	return len(c.alerting.Find(func(a store.Alert) bool { return strings.HasPrefix(a.Key, prefix) })) >= errorAlertsPerService
}

func inRelease(n int64) string {
	if n == 0 {
		return "with no release running"
	}
	return "in release " + strconv.FormatInt(n, 10)
}

func (c *Core) expireErrorAlerts(ctx context.Context, now time.Time) {
	old := c.alerting.Find(func(a store.Alert) bool {
		return strings.HasPrefix(a.Key, errorAlertKey) && a.Kind != string(apitypes.AlertErrorSpike) && now.Sub(a.OpenedAt) >= errorNewFor
	})
	for _, a := range old {
		c.alerting.Resolve(ctx, a.Key, now)
	}
}

func (c *Core) resolveIssueAlerts(ctx context.Context, i store.ErrorIssue, env string, now time.Time) {
	prefix := errorAlertKey + strconv.FormatInt(i.ServiceID, 10) + ":"
	id := ":" + strconv.FormatInt(i.ID, 10)
	for _, kind := range []string{"new", "regressed", "spike"} {
		c.alerting.Resolve(ctx, prefix+kind+id, now)
	}
	group, ok := strings.CutPrefix(i.Fingerprint, frontendPrefix)
	if !ok {
		return
	}
	site := c.alerting.Find(func(a store.Alert) bool {
		return strings.HasPrefix(a.Key, sitewatch.NewErrorKey) && strings.HasSuffix(a.Key, ":"+group) && a.ProjectID != nil && *a.ProjectID == i.ProjectID && a.Environment == env
	})
	for _, a := range site {
		c.alerting.Resolve(ctx, a.Key, now)
	}
}

func (c *Core) trafficErrors(services map[int64]*serviceTraffic, at int64) {
	minute := time.Unix(at, 0).UTC()
	for id, st := range services {
		n, req := st.counts.Status[3], st.counts.Requests
		if n < trafficErrorMin || float64(n) < trafficErrorShare*float64(req) {
			continue
		}
		sample := fmt.Sprintf("%d of %d requests answered with a 5xx status in the minute from %s UTC.",
			n, req, minute.Format("2006-01-02 15:04"))
		c.issues.add(id, trafficFingerprint, pendingError{
			source: apitypes.ErrorFromTraffic, title: "5xx answers", sample: sample,
			count: toInt64(n), first: minute, last: minute,
		})
	}
}

type spooledBrowserError struct {
	Time    int64                `json:"t"`
	Service int64                `json:"sv"`
	Release int64                `json:"rl"`
	Kind    analytics.Kind       `json:"k"`
	Message string               `json:"n"`
	Path    string               `json:"p"`
	Error   *analytics.ErrorInfo `json:"er"`
}

var errorKind = []byte(`"k":4`)

func (c *Core) frontendErrors(serverID int64, lines []byte) {
	if !bytes.Contains(lines, errorKind) {
		return
	}
	for line := range bytes.SplitSeq(lines, []byte{'\n'}) {
		if !bytes.Contains(line, errorKind) {
			continue
		}
		var e spooledBrowserError
		if json.Unmarshal(line, &e) != nil || e.Kind != analytics.KindError || e.Error == nil || e.Service == 0 {
			continue
		}
		title := e.Message
		if e.Error.Type != "" {
			title = e.Error.Type + ": " + e.Message
		}
		sample := e.Error.Stack
		if e.Path != "" {
			sample = "Page: " + e.Path + "\n\n" + sample
		}
		at := time.UnixMilli(e.Time).UTC()
		c.issues.add(e.Service, frontendPrefix+fmt.Sprintf("%016x", e.Error.Group), pendingError{
			source: apitypes.ErrorFromFrontend, title: cutText(title, 200), culprit: e.Error.Frame,
			sample: cutBytes(sample, errparse.MaxSample), count: 1, first: at, last: at,
			releaseID: e.Release, server: serverID,
		})
	}
}

func cutBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n]
}

func cutText(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}
