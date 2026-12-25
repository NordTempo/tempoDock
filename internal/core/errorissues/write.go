package errorissues

import (
	"context"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/store"
)

const (
	maxNewIssues     = 10
	maxServiceIssues = 1000

	// byDock is who ignored an issue Dock hid itself.
	byDock = "Dock"
)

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
	// issueBusy: an ongoing issue had spikeMin errors in an hour, enough
	// that it may spike.
	issueBusy
)

func (s *Service) write(ctx context.Context, batch map[key]*Error, now time.Time) ([]issueEvent, error) {
	var events []issueEvent
	var held []key
	dropped := 0
	err := s.d.Store.Tx(ctx, func(q *store.Queries) error {
		events, held, dropped = events[:0], held[:0], 0
		targets := map[int64]*store.GetErrorTargetRow{}
		fates := map[releaseKey]logFate{}
		room := map[int64]int64{}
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
			if t == nil || p.Server != 0 && p.Server != t.ServerID {
				continue
			}
			release, err := errorRelease(ctx, q, k.service, p, t)
			if err != nil {
				return err
			}
			if p.Source == apitypes.ErrorFromLogs && release != 0 && release != t.ActiveRelease {
				rk := releaseKey{k.service, release}
				fate, ok := fates[rk]
				if !ok {
					if fate, err = s.logErrorFate(ctx, q, rk); err != nil {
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
				left, ok := room[k.service]
				if !ok {
					n, err := q.CountServiceErrorIssues(ctx, k.service)
					if err != nil {
						return err
					}
					left = max(0, min(maxNewIssues, maxServiceIssues-n))
				}
				if left == 0 {
					room[k.service] = 0
					dropped++
					continue
				}
				room[k.service] = left - 1
				cur, err = q.CreateErrorIssue(ctx, store.CreateErrorIssueParams{
					OrgID: t.OrgID, ProjectID: t.ProjectID, EnvironmentID: t.EnvironmentID, ServiceID: k.service,
					Fingerprint: k.fingerprint, Source: string(p.Source), Title: p.Title, Culprit: p.Culprit, Sample: p.Sample,
					Count: p.Count, FirstSeen: p.First.UTC(), LastSeen: p.Last.UTC(), FirstRelease: release, LastRelease: release,
				})
				if err != nil {
					return err
				}
				if p.Expected {
					if err := hideExpected(ctx, q, &cur, now); err != nil {
						return err
					}
				} else if p.Source != apitypes.ErrorFromFrontend {
					events = append(events, issueEvent{issue: cur, target: *t})
				}
			case err != nil:
				return err
			default:
				upd := store.UpdateErrorIssueSeenParams{
					ID: cur.ID, Count: cur.Count + p.Count, Title: cur.Title, Culprit: cur.Culprit, Sample: cur.Sample,
					LastSeen: cur.LastSeen, LastRelease: cur.LastRelease, RegressedAt: cur.RegressedAt,
				}
				if !p.Last.Before(cur.LastSeen) {
					upd.Title, upd.Culprit, upd.Sample, upd.LastSeen = p.Title, p.Culprit, p.Sample, p.Last.UTC()
					if release != 0 {
						upd.LastRelease = release
					}
				}
				ignored := cur.IgnoredAt != nil && !ignoreEnds(cur.IgnoredUntil, cur.IgnoredUntilCount, upd.Count, now)
				hide := p.Expected && cur.IgnoredAt == nil && cur.ResolvedAt != nil && cur.ResolvedBy == ""
				regressed := cur.ResolvedAt != nil && !ignored && !hide
				if regressed {
					at := now.UTC()
					upd.RegressedAt = &at
				}
				if ignored || hide {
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
				if hide {
					if err := hideExpected(ctx, q, &cur, now); err != nil {
						return err
					}
				}
				if regressed {
					ev := issueEvent{target: *t, kind: issueRegressed, wasIgnored: cur.IgnoredAt != nil}
					cur.ResolvedAt, cur.ResolvedBy, cur.RegressedAt, cur.LastRelease = nil, "", upd.RegressedAt, upd.LastRelease
					cur.Title, cur.Culprit, cur.Sample, cur.LastSeen = upd.Title, upd.Culprit, upd.Sample, upd.LastSeen
					cur.IgnoredAt, cur.IgnoredUntil, cur.IgnoredUntilCount, cur.IgnoredUntilSpike = nil, nil, 0, false
					ev.issue = cur
					events = append(events, ev)
				}
			}
			hour := p.Last.Unix() - p.Last.Unix()%3600
			if err := q.AddErrorCount(ctx, store.AddErrorCountParams{IssueID: cur.ID, Hour: hour, Count: p.Count}); err != nil {
				return err
			}
			if state := issueState(cur, now); state == apitypes.ErrorOngoing || state == apitypes.ErrorIgnored && cur.IgnoredUntilSpike {
				ongoing[cur.ID] = issueEvent{issue: cur, target: *t, kind: issueBusy}
			}
		}
		return busyIssues(ctx, q, ongoing, now, &events)
	})
	if dropped > 0 {
		s.d.Log.Warn("errors: services had more new issues than a minute opens; their errors were dropped", "issues", dropped)
	}
	if err == nil {
		for _, k := range held {
			s.sink.add(k.service, k.fingerprint, *batch[k])
		}
	}
	return events, err
}

// hideExpected ignores issue i until it spikes, as Dock: an expected
// error's issue from its first error on, and again when it is seen after
// it resolved by itself. One a person resolved or stopped ignoring opens
// as any other, until it resolves by itself.
func hideExpected(ctx context.Context, q *store.Queries, i *store.ErrorIssue, now time.Time) error {
	at := now.UTC()
	if _, err := q.IgnoreErrorIssue(ctx, store.IgnoreErrorIssueParams{At: &at, By: byDock, UntilSpike: true, ID: i.ID}); err != nil {
		return err
	}
	if i.ResolvedAt == nil {
		i.ResolvedAt = &at
	}
	i.ResolvedBy = byDock
	i.IgnoredAt, i.IgnoredBy, i.IgnoredUntilSpike = &at, byDock, true
	return nil
}

// busyIssues adds to events the ongoing issues that had spikeMin errors
// in the last full hour or the one running.
func busyIssues(ctx context.Context, q *store.Queries, ongoing map[int64]issueEvent, now time.Time, events *[]issueEvent) error {
	if len(ongoing) == 0 {
		return nil
	}
	from, before := UsualWindow(now)
	busy, err := q.ListBusyErrorIssues(ctx, store.ListBusyErrorIssuesParams{Ids: jsonIDs(slices.Collect(maps.Keys(ongoing))), FromHour: before, MinCount: spikeMin})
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
		if float64(b.Count) >= spikeTimes*usualRate(week[b.IssueID], ev.issue.FirstSeen, now) {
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

func (f logFate) noise(p *Error) bool {
	if !f.failed {
		return false
	}
	if !f.stopAt.IsZero() && !p.First.Before(f.stopAt) {
		return true
	}
	return probe404(p.Title, f.healthPath) || probe404(p.Sample, f.healthPath)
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

func (s *Service) logErrorFate(ctx context.Context, q *store.Queries, k releaseKey) (logFate, error) {
	r, err := q.GetReleaseByNumber(ctx, store.GetReleaseByNumberParams{ServiceID: k.service, Number: k.number})
	if store.IsNotFound(err) {
		return logFate{}, nil
	}
	if err != nil {
		return logFate{}, err
	}
	switch status := apitypes.ReleaseStatus(r.Status); {
	case status == apitypes.ReleaseFailed || status == apitypes.ReleaseCanceled:
		return logFate{failed: true, stopAt: s.stops.at(k), healthPath: s.d.Host.HealthPath(r)}, nil
	case !status.Done():
		return logFate{held: true}, nil
	}
	return logFate{}, nil
}

// Stopped notes when Dock began stopping a release that failed or was
// canceled: what its app logs from then on is the noise of the stop.
func (s *Service) Stopped(service, release int64, at time.Time) {
	s.stops.mark(releaseKey{service, release}, at)
}

type stops struct {
	mu sync.Mutex
	m  map[releaseKey]time.Time
}

const stopsKept = 10 * time.Minute

func (s *stops) mark(k releaseKey, t time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		s.m = map[releaseKey]time.Time{}
	}
	s.m[k] = t
}

func (s *stops) at(k releaseKey) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.m[k]
}

func (s *stops) prune(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, t := range s.m {
		if now.Sub(t) > stopsKept {
			delete(s.m, k)
		}
	}
}

func errorRelease(ctx context.Context, q *store.Queries, service int64, p *Error, t *store.GetErrorTargetRow) (int64, error) {
	if p.Release != 0 {
		return p.Release, nil
	}
	if p.ReleaseID != 0 {
		r, err := q.GetRelease(ctx, p.ReleaseID)
		switch {
		case err == nil && r.ServiceID == service:
			return r.Number, nil
		case err != nil && !store.IsNotFound(err):
			return 0, err
		}
	}
	return t.ActiveRelease, nil
}
