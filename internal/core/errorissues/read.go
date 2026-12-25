package errorissues

import (
	"cmp"
	"context"
	"encoding/json"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/sorted"
	"github.com/NordTempo/tempoDock/internal/store"
)

const (
	// TrendHours is how many hours an issue's trend has.
	TrendHours = 24

	// NewFor is how long an issue is new and its new or regressed
	// alert stays open.
	NewFor = 24 * time.Hour

	// QuietFor is how long an issue goes without errors before it
	// resolves itself, and how long hourly counts are kept.
	QuietFor = 7 * 24 * time.Hour
	// KeepFor is how long a resolved issue is kept.
	KeepFor = 30 * 24 * time.Hour

	spikeMin   = 20
	spikeTimes = 10

	maxReleases = 100
)

// Row is an issue as the list queries read it.
type Row = store.ListOrgOpenErrorIssuesRow

// ListQuery is what List lists: rows core picked for a reader and what
// the reader may see.
type ListQuery struct {
	Org int64
	// Rows are the issues of the reader's filter, most recently seen
	// first. More than Limit of them sets Truncated.
	Rows  []Row
	Limit int
	// Environment is the environment the facets and releases cover, ""
	// for all.
	Environment string
	// NoFacets leaves the facets out: they count every open issue of the
	// org, whatever Rows holds.
	NoFacets bool
	// Project and Service narrow the releases too, "" for all.
	Project, Service string
	// Since, when set, marks the issues that changed since then and adds
	// the releases that went live since then; Seen is the reader's seen
	// time it may be.
	Since time.Time
	Seen  Seen
	// Reads says whether the reader may read errors in an environment:
	// issues and facets elsewhere are left out.
	Reads func(project, env int64) bool
	// Sees says whether the reader sees an environment, for releases.
	Sees func(project, env int64) bool
}

// List returns q's issues with their trends: new first, then regressed,
// then ongoing (and resolved), each by last seen; and, unless NoFacets,
// the facets of every live service with open issues in q's environment.
func (s *Service) List(ctx context.Context, q ListQuery) (apitypes.ErrorList, error) {
	t := now()
	rows, truncated := q.shown()
	var recent []int64
	for _, r := range rows {
		if r.LastSeen.Unix() >= trendStart(t) {
			recent = append(recent, r.ID)
		}
	}
	issues, err := s.issues(ctx, q, rows, recent, t)
	if err != nil {
		return apitypes.ErrorList{}, err
	}
	out := apitypes.ErrorList{Issues: issues, Truncated: truncated}
	sorted.StableBy(out.Issues, func(x, y apitypes.ErrorIssue) int {
		return cmp.Or(cmp.Compare(stateRank(x.State), stateRank(y.State)), y.LastSeen.Compare(x.LastSeen))
	})

	if !q.NoFacets {
		if out.Facets, err = s.facets(ctx, q, t); err != nil {
			return apitypes.ErrorList{}, err
		}
	}
	if !q.Since.IsZero() {
		out.Since, out.SeenAt = new(q.Since.UTC()), q.Seen.At
		if out.Releases, err = s.releasesLive(ctx, q, q.Since); err != nil {
			return apitypes.ErrorList{}, err
		}
	}
	return out, nil
}

// Marks returns the issues List holds, in no order, for what only needs
// their State, Changed and Spike: Trend is empty but for the issues busy
// enough to spike, so an org without one reads no trends.
func (s *Service) Marks(ctx context.Context, q ListQuery) ([]apitypes.ErrorIssue, error) {
	t := now()
	rows, _ := q.shown()
	var ongoing []int64
	for _, r := range rows {
		if state(r, t) == apitypes.ErrorOngoing && r.LastSeen.Unix() >= trendStart(t) {
			ongoing = append(ongoing, r.ID)
		}
	}
	_, lastHour := UsualWindow(t)
	busy, err := s.d.Store.ListBusyErrorIssues(ctx, store.ListBusyErrorIssuesParams{Ids: jsonIDs(ongoing), FromHour: lastHour, MinCount: spikeMin})
	if err != nil {
		return nil, err
	}
	ids := make([]int64, len(busy))
	for x, b := range busy {
		ids[x] = b.IssueID
	}
	return s.issues(ctx, q, rows, ids, t)
}

// shown is q's rows its reader may read, at most Limit, and whether that
// left some out.
func (q ListQuery) shown() (rows []Row, truncated bool) {
	rows = slices.DeleteFunc(q.Rows, func(r Row) bool { return !q.Reads(r.ProjectID, r.EnvironmentID) })
	if len(rows) > q.Limit {
		return rows[:q.Limit], true
	}
	return rows, false
}

// issues returns rows as issues, with the trends of the ones in trended.
func (s *Service) issues(ctx context.Context, q ListQuery, rows []Row, trended []int64, t time.Time) ([]apitypes.ErrorIssue, error) {
	trends := make(map[int64][]int64, len(trended))
	if len(trended) > 0 {
		since := trendStart(t)
		counts, err := s.d.Store.ListErrorCounts(ctx, store.ListErrorCountsParams{SinceHour: since, Ids: jsonIDs(trended)})
		if err != nil {
			return nil, err
		}
		for _, n := range counts {
			tr := trends[n.IssueID]
			if tr == nil {
				tr = make([]int64, TrendHours)
				trends[n.IssueID] = tr
			}
			addTrend(tr, since, n.Hour, n.Count)
		}
	}
	week, err := s.weeks(ctx, rows, trends, t)
	if err != nil {
		return nil, err
	}
	out := make([]apitypes.ErrorIssue, len(rows))
	for x, r := range rows {
		out[x] = toAPI(r, trends[r.ID], week[r.ID], t)
		out[x].Changed = !q.Since.IsZero() && q.Seen.changed(r, out[x], q.Since)
	}
	return out, nil
}

// facets counts the open issues of every live service in q's environment
// that q's reader may read.
func (s *Service) facets(ctx context.Context, q ListQuery, t time.Time) ([]apitypes.ErrorFacet, error) {
	rows, err := s.d.Store.ListErrorFacets(ctx, store.ListErrorFacetsParams{
		NewSince: t.Add(-NewFor), SinceHour: trendStart(t), OrgID: q.Org, Environment: q.Environment,
	})
	if err != nil {
		return nil, err
	}
	out := []apitypes.ErrorFacet{}
	for _, r := range rows {
		if q.Reads(r.ProjectID, r.EnvironmentID) {
			out = append(out, apitypes.ErrorFacet{
				Project: r.Project, Environment: r.Environment, Service: r.Service,
				Issues: int(r.Issues), New: int(r.NewIssues), Events: r.Events,
			})
		}
	}
	sorted.By(out, func(x, y apitypes.ErrorFacet) int {
		return cmp.Or(cmp.Compare(x.Project, y.Project), cmp.Compare(x.Environment, y.Environment), cmp.Compare(x.Service, y.Service))
	})
	return out, nil
}

// jsonIDs is ids as the JSON array the queries over some issues take.
func jsonIDs(ids []int64) string {
	b := []byte{'['}
	for x, id := range ids {
		if x > 0 {
			b = append(b, ',')
		}
		b = strconv.AppendInt(b, id, 10)
	}
	return string(append(b, ']'))
}

// weeks sums the errors in UsualWindow of the issues whose last hours
// could make a spike, the only ones whose usual rate matters.
func (s *Service) weeks(ctx context.Context, rows []Row, trends map[int64][]int64, t time.Time) (map[int64]int64, error) {
	var ids []int64
	for _, r := range rows {
		if tr := trends[r.ID]; len(tr) > 0 && max(tr[len(tr)-1], tr[len(tr)-2]) >= spikeMin && state(r, t) == apitypes.ErrorOngoing {
			ids = append(ids, r.ID)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	from, before := UsualWindow(t)
	sums, err := s.d.Store.SumErrorCounts(ctx, store.SumErrorCountsParams{Ids: ids, FromHour: from, BeforeHour: before})
	week := make(map[int64]int64, len(sums))
	for _, n := range sums {
		week[n.IssueID] = n.Count
	}
	return week, err
}

// releasesLive returns the releases where q looks that its reader sees
// and that went live since a time, newest first.
func (s *Service) releasesLive(ctx context.Context, q ListQuery, since time.Time) ([]apitypes.ErrorRelease, error) {
	since = since.UTC()
	rows, err := s.d.Store.ListOrgReleasesLive(ctx, store.ListOrgReleasesLiveParams{
		OrgID: q.Org, Since: &since, Project: q.Project, Environment: q.Environment, Service: q.Service, MaxRows: maxReleases * 10,
	})
	if err != nil {
		return nil, err
	}
	out := []apitypes.ErrorRelease{}
	for _, r := range rows {
		if r.FinishedAt == nil || !q.Sees(r.ProjectID, r.EnvironmentID) {
			continue
		}
		out = append(out, apitypes.ErrorRelease{
			Project: r.Project, Environment: r.Environment, Service: r.Service,
			Number: r.Number, Source: r.Source, LiveAt: r.FinishedAt.UTC(),
		})
		if len(out) == maxReleases {
			break
		}
	}
	return out, nil
}

// Detail returns issue r with its latest sample, its week of hourly
// counts, the releases of its service that went live in that week and,
// for a browser error, its site and error group.
func (s *Service) Detail(ctx context.Context, r store.GetErrorIssueRow) (apitypes.ErrorIssueDetail, error) {
	t := now()
	d, err := s.detail(ctx, r, t)
	if err != nil {
		return d, err
	}
	i := r.ErrorIssue
	from, _ := UsualWindow(t)
	since := time.Unix(from, 0).UTC()
	rels, err := s.d.Store.ListServiceReleasesLive(ctx, store.ListServiceReleasesLiveParams{ServiceID: i.ServiceID, Since: &since, MaxRows: maxReleases})
	if err != nil {
		return d, err
	}
	d.Releases = make([]apitypes.ErrorRelease, 0, len(rels))
	for _, rel := range rels {
		if rel.FinishedAt != nil {
			d.Releases = append(d.Releases, apitypes.ErrorRelease{Project: r.Project, Environment: r.Environment, Service: r.Service,
				Number: rel.Number, Source: rel.Source, LiveAt: rel.FinishedAt.UTC()})
		}
	}
	if group, ok := strings.CutPrefix(i.Fingerprint, frontendPrefix); ok {
		if site, err := s.d.Store.LiveSiteOfService(ctx, &i.ServiceID); err == nil {
			d.Site, d.Group = site.Name, group
		}
	}
	return d, nil
}

// Issue returns issue r as lists show it.
func (s *Service) Issue(ctx context.Context, r store.GetErrorIssueRow) (apitypes.ErrorIssue, error) {
	d, err := s.detail(ctx, r, now())
	return d.ErrorIssue, err
}

func (s *Service) detail(ctx context.Context, r store.GetErrorIssueRow, t time.Time) (apitypes.ErrorIssueDetail, error) {
	since := trendStart(t)
	from, before := UsualWindow(t)
	counts, err := s.d.Store.ListErrorIssueCounts(ctx, store.ListErrorIssueCountsParams{IssueID: r.ErrorIssue.ID, Hour: from})
	if err != nil {
		return apitypes.ErrorIssueDetail{}, err
	}
	var trend []int64
	var week int64
	hours := make([]int64, (since-from)/3600+TrendHours)
	for _, n := range counts {
		addTrend(hours, from, n.Hour, n.Count)
		if n.Hour < before {
			week += n.Count
		}
		if n.Hour >= since {
			if trend == nil {
				trend = make([]int64, TrendHours)
			}
			addTrend(trend, since, n.Hour, n.Count)
		}
	}
	i := r.ErrorIssue
	row := Row{
		ID: i.ID, Fingerprint: i.Fingerprint, Source: i.Source, Title: i.Title, Culprit: i.Culprit, Count: i.Count,
		FirstSeen: i.FirstSeen, LastSeen: i.LastSeen, FirstRelease: i.FirstRelease, LastRelease: i.LastRelease,
		ResolvedAt: i.ResolvedAt, ResolvedBy: i.ResolvedBy, RegressedAt: i.RegressedAt,
		IgnoredAt: i.IgnoredAt, IgnoredBy: i.IgnoredBy,
		IgnoredUntil: i.IgnoredUntil, IgnoredUntilCount: i.IgnoredUntilCount, IgnoredUntilSpike: i.IgnoredUntilSpike,
		ProjectID: i.ProjectID, EnvironmentID: i.EnvironmentID, ServiceID: i.ServiceID,
		Project: r.Project, Environment: r.Environment, Service: r.Service,
	}
	return apitypes.ErrorIssueDetail{ErrorIssue: toAPI(row, trend, week, t), Sample: i.Sample, Week: hours, WeekFrom: time.Unix(from, 0).UTC(), Releases: []apitypes.ErrorRelease{}}, nil
}

// Retain resolves the issues quiet for QuietFor, prunes the resolved
// ones older than KeepFor and the hourly counts older than QuietFor.
func (s *Service) Retain(ctx context.Context, t time.Time) (resolved, pruned int64, err error) {
	if resolved, err = s.d.Store.AutoResolveErrorIssues(ctx, store.AutoResolveErrorIssuesParams{Now: new(t.UTC()), Cutoff: t.Add(-QuietFor).UTC()}); err != nil {
		return 0, 0, err
	}
	if pruned, err = s.d.Store.PruneErrorIssues(ctx, store.PruneErrorIssuesParams{Cutoff: t.Add(-KeepFor).UTC(), Now: new(t.UTC())}); err != nil {
		return resolved, 0, err
	}
	_, err = s.d.Store.PruneErrorCounts(ctx, t.Add(-QuietFor).Unix())
	return resolved, pruned, err
}

// NewInRelease counts the issues a service's release opened.
func (s *Service) NewInRelease(ctx context.Context, serviceID, number int64) (int, error) {
	n, err := s.d.Store.CountReleaseNewErrors(ctx, store.CountReleaseNewErrorsParams{ServiceID: serviceID, FirstRelease: number})
	return int(n), err
}

func trendStart(t time.Time) int64 {
	return t.Truncate(time.Hour).Unix() - (TrendHours-1)*3600
}

func addTrend(trend []int64, since, hour, n int64) {
	if i := (hour - since) / 3600; i >= 0 && i < int64(len(trend)) {
		trend[i] += n
	}
}

// UsualWindow is the hours an issue's usual rate counts, from up to
// before: the week of kept counts before the last two hours.
func UsualWindow(t time.Time) (from, before int64) {
	hour := t.Truncate(time.Hour).Unix()
	return hour - (7*24-1)*3600, hour - 3600
}

// usualRate is an issue's errors per hour in UsualWindow, counting only
// the hours since it was first seen.
func usualRate(week int64, firstSeen, t time.Time) float64 {
	from, before := UsualWindow(t)
	hours := (before - max(from, firstSeen.Truncate(time.Hour).Unix())) / 3600
	return math.Round(float64(week)/float64(max(1, hours))*100) / 100
}

// errorSpike is an issue's spike, or nil when it doesn't spike: it is a
// day old or more, and the last full hour or the one running has at
// least spikeMin errors and spikeTimes its usual rate. The spike began
// at the first hour of that run.
func errorSpike(trend []int64, week int64, firstSeen, t time.Time) *apitypes.ErrorSpike {
	if t.Sub(firstSeen) < NewFor {
		return nil
	}
	return spikeIn(trend, week, firstSeen, t)
}

// spikeIn is errorSpike whatever the issue's age.
func spikeIn(trend []int64, week int64, firstSeen, t time.Time) *apitypes.ErrorSpike {
	if len(trend) < 2 {
		return nil
	}
	usual := usualRate(week, firstSeen, t)
	hits := func(n int64) bool { return n >= spikeMin && float64(n) >= spikeTimes*usual }
	i := len(trend) - 1
	if !hits(trend[i]) {
		i--
	}
	if i < 0 || !hits(trend[i]) {
		return nil
	}
	for i > 0 && hits(trend[i-1]) {
		i--
	}
	return &apitypes.ErrorSpike{Since: time.Unix(trendStart(t)+int64(i)*3600, 0).UTC(), Usual: usual}
}

// ignoreEnds says an ignored issue with count errors is no longer
// ignored at t: its time passed or its count was reached.
func ignoreEnds(until *time.Time, untilCount, count int64, t time.Time) bool {
	return until != nil && !t.Before(*until) || untilCount > 0 && count >= untilCount
}

func state(r Row, t time.Time) apitypes.ErrorState {
	switch {
	case r.IgnoredAt != nil && !ignoreEnds(r.IgnoredUntil, r.IgnoredUntilCount, r.Count, t):
		return apitypes.ErrorIgnored
	case r.ResolvedAt != nil:
		return apitypes.ErrorResolved
	case r.RegressedAt != nil:
		return apitypes.ErrorRegressed
	case t.Sub(r.FirstSeen) < NewFor:
		return apitypes.ErrorNew
	}
	return apitypes.ErrorOngoing
}

// issueState is a stored issue's state at t.
func issueState(i store.ErrorIssue, t time.Time) apitypes.ErrorState {
	return state(Row{FirstSeen: i.FirstSeen, ResolvedAt: i.ResolvedAt, RegressedAt: i.RegressedAt, IgnoredAt: i.IgnoredAt,
		IgnoredUntil: i.IgnoredUntil, IgnoredUntilCount: i.IgnoredUntilCount, Count: i.Count}, t)
}

func stateRank(s apitypes.ErrorState) int {
	return slices.Index([]apitypes.ErrorState{apitypes.ErrorNew, apitypes.ErrorRegressed, apitypes.ErrorOngoing, apitypes.ErrorResolved, apitypes.ErrorIgnored}, s)
}

// toAPI is an issue with its last 24 hours' trend and its errors in
// UsualWindow (week).
func toAPI(r Row, trend []int64, week int64, t time.Time) apitypes.ErrorIssue {
	if trend == nil {
		trend = make([]int64, TrendHours)
	}
	st := state(r, t)
	var spike *apitypes.ErrorSpike
	if st == apitypes.ErrorOngoing {
		spike = errorSpike(trend, week, r.FirstSeen, t)
	}
	out := apitypes.ErrorIssue{
		ID: r.ID, Fingerprint: r.Fingerprint, Source: apitypes.ErrorSource(r.Source), State: st,
		Title: r.Title, Culprit: r.Culprit, Project: r.Project, Environment: r.Environment, Service: r.Service,
		Count: r.Count, Trend: trend, FirstSeen: r.FirstSeen, LastSeen: r.LastSeen,
		FirstRelease: r.FirstRelease, LastRelease: r.LastRelease, ResolvedAt: r.ResolvedAt, ResolvedBy: r.ResolvedBy,
		IgnoredAt: r.IgnoredAt, IgnoredBy: r.IgnoredBy,
		Spike: spike,
	}
	if st == apitypes.ErrorRegressed {
		out.RegressedAt = r.RegressedAt
	}
	if st == apitypes.ErrorIgnored {
		out.IgnoredUntil, out.IgnoredUntilCount, out.IgnoredUntilSpike = r.IgnoredUntil, r.IgnoredUntilCount, r.IgnoredUntilSpike
	}
	return out
}

// Seen is when a person last looked at their org's errors (ADR
// 2026-12-18-errors-page-shows-what-changed). Service.Seen reads it.
type Seen struct {
	// At is when they looked, nil if they never did.
	At *time.Time
	// Since is what changes count from: At, or a day ago.
	Since time.Time

	spiking   map[int64]bool
	lastIssue int64
}

// Seen returns a person's seen time in an org; a person who never looked
// and no person (user 0) count changes from a day ago.
func (s *Service) Seen(ctx context.Context, userID, orgID int64) (Seen, error) {
	out := Seen{Since: now().Add(-NewFor)}
	if userID == 0 || orgID == 0 {
		return out, nil
	}
	row, err := s.d.Store.GetErrorSeen(ctx, store.GetErrorSeenParams{UserID: userID, OrgID: orgID})
	if store.IsNotFound(err) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	var ids []int64
	if err := json.Unmarshal([]byte(row.Spiking), &ids); err != nil {
		return out, err
	}
	out.At, out.Since, out.spiking, out.lastIssue = new(row.SeenAt.UTC()), row.SeenAt.UTC(), make(map[int64]bool, len(ids)), row.LastIssue
	for _, id := range ids {
		out.spiking[id] = true
	}
	return out, nil
}

// MarkSeen sets a person's seen time in an org to t, with the issues
// spiking then.
func (s *Service) MarkSeen(ctx context.Context, userID, orgID int64, t time.Time, spiking []int64) error {
	ids, err := json.Marshal(spiking)
	if err != nil {
		return err
	}
	return s.d.Store.SetErrorSeen(ctx, store.SetErrorSeenParams{UserID: userID, OrgID: orgID, SeenAt: t, Spiking: string(ids)})
}

// changed says an open issue is new, came back or began to spike since
// t: its first error came after t (or, when t is the person's seen time,
// Dock wrote it after then), it regressed after t, or it spikes and
// either its spike's first hour began after t or, when t is the seen
// time, it wasn't spiking then.
func (s Seen) changed(r Row, i apitypes.ErrorIssue, t time.Time) bool {
	looked := s.At != nil && t.Equal(*s.At)
	switch {
	case i.State == apitypes.ErrorResolved || i.State == apitypes.ErrorIgnored:
		return false
	case r.FirstSeen.After(t) || looked && r.ID > s.lastIssue:
		return true
	case i.RegressedAt != nil && i.RegressedAt.After(t):
		return true
	case i.Spike == nil:
		return false
	}
	return i.Spike.Since.After(t) || looked && !s.spiking[i.ID]
}
