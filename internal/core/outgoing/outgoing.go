// Package outgoing keeps the requests services make to other sites (ADR
// 2026-12-23-outgoing-requests): five-minute and hour points per host, and
// each hour's answers and paths. Core drains the servers' counts on the
// minute tick and hands them to Add; Alert raises an alert
// when a site refuses them or they jump; Read answers the API.
package outgoing

import (
	"cmp"
	"context"
	"maps"
	"math"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/alerts"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

const (
	hourSeconds = 60 * 60
	keepFine    = 24 * hourSeconds
	keepHours   = 30 * 24 * hourSeconds

	fine        = 300
	hourPaths   = 1000
	hourAnswers = 1000
	topPaths    = 50
	lineCells   = 48

	maxHost = 270
	maxPath = node.MaxOutgoingPathLen + 10
)

// Keep is how long a request stays stored: 30 days and the hour it is in.
const Keep = (keepHours + hourSeconds) * time.Second

const buckets = len(node.LatencyBounds) + 1

// Deps are what New needs.
type Deps struct {
	Store  *store.Store
	Alerts *alerts.Service
	Host   Host
}

// Service stores and reads outgoing requests. Tick, Add and Alert are
// called from one goroutine, the minute tick's.
type Service struct {
	d Deps

	hour  int64
	known map[int64]*known

	watched int64
	from    int64
	usuals  map[int64]usual
	raised  map[alertKey]*raised
	drained map[int64]int64
	late    map[int64]int64
}

// New returns a Service.
func New(d Deps) *Service {
	return &Service{d: d, usuals: map[int64]usual{}, drained: map[int64]int64{}, late: map[int64]int64{}}
}

type known struct {
	hosts   map[string]bool
	paths   map[pathKey]bool
	answers map[answerKey]bool
}

type pathKey struct{ host, method, path string }

type answerKey struct {
	host   string
	status int64
}

func (s *Service) of(service int64) *known {
	k := s.known[service]
	if k == nil {
		k = &known{hosts: map[string]bool{}, paths: map[pathKey]bool{}, answers: map[answerKey]bool{}}
		s.known[service] = k
	}
	return k
}

// Tick starts the hour the minute at is in, once: what is past its
// retention goes, and the caps an hour start over.
func (s *Service) Tick(ctx context.Context, now time.Time, at int64) error {
	hour := at - at%hourSeconds
	if hour == s.hour {
		return nil
	}
	old := now.Unix() - keepHours
	err := s.d.Store.Tx(ctx, func(q *store.Queries) error {
		for _, p := range []store.PruneOutgoingStatsParams{{Res: fine, At: now.Unix() - keepFine}, {Res: hourSeconds, At: old}} {
			if err := q.PruneOutgoingStats(ctx, p); err != nil {
				return err
			}
		}
		if err := q.PruneOutgoingAnswers(ctx, old); err != nil {
			return err
		}
		return q.PruneOutgoingPaths(ctx, old)
	})
	if err != nil {
		return err
	}
	if err := s.load(ctx, hour); err != nil {
		return err
	}
	maps.DeleteFunc(s.usuals, func(_ int64, u usual) bool { return u.hour < hour })
	maps.DeleteFunc(s.late, func(_, until int64) bool { return until <= at })
	return nil
}

func (s *Service) load(ctx context.Context, hour int64) error {
	hosts, err := s.d.Store.ListOutgoingHosts(ctx, hour)
	if err != nil {
		return err
	}
	paths, err := s.d.Store.ListOutgoingPaths(ctx, hour)
	if err != nil {
		return err
	}
	answers, err := s.d.Store.ListOutgoingAnswers(ctx, hour)
	if err != nil {
		return err
	}
	s.hour, s.known = hour, map[int64]*known{}
	for _, h := range hosts {
		s.of(h.ServiceID).hosts[h.Host] = true
	}
	for _, p := range paths {
		s.of(p.ServiceID).paths[pathKey{p.Host, p.Method, p.Path}] = true
	}
	for _, a := range answers {
		s.of(a.ServiceID).answers[answerKey{a.Host, a.Status}] = true
	}
	return nil
}

// Add stores what releases called in the minute at, after its Tick. The
// caller has checked that each release may count for its service; own
// says whether a host is a domain of the service's own environment, which
// isn't another site. late is what Drained said of their server.
func (s *Service) Add(ctx context.Context, at int64, late bool, releases []node.ReleaseOutgoing, own func(service int64, host string) bool) error {
	if hour := at - at%hourSeconds; hour != s.hour {
		if err := s.load(ctx, hour); err != nil {
			return err
		}
	}
	err := s.d.Store.Tx(ctx, func(q *store.Queries) error {
		for _, r := range releases {
			if err := q.SetOutgoingTraced(ctx, store.SetOutgoingTracedParams{ServiceID: r.Service, At: s.hour}); err != nil {
				return err
			}
			if late {
				s.late[r.Service] = at + hourSeconds + fine
			}
			k := s.of(r.Service)
			for _, h := range r.Hosts {
				if len(h.Host) > maxHost || own(r.Service, h.Host) {
					continue
				}
				if h.Host != "" && !take(k.hosts, h.Host, node.MaxOutgoingHosts) {
					h.Host = ""
				}
				if err := add(ctx, q, k, r.Service, h, at, s.hour); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		// What it took of the caps wasn't stored: the next Add loads them.
		s.hour = 0
	}
	return err
}

func take[K comparable](known map[K]bool, key K, most int) bool {
	if known[key] {
		return true
	}
	if len(known) >= most {
		return false
	}
	known[key] = true
	return true
}

func add(ctx context.Context, q *store.Queries, k *known, service int64, h node.OutgoingHost, at, hour int64) error {
	l := h.Latency
	p := store.AddOutgoingParams{
		ServiceID: service, Res: fine, At: at - at%fine, Host: h.Host,
		Requests: toInt64(h.Requests), Refused: toInt64(h.Refused), Failed: toInt64(h.Failed), DurationMs: h.Duration.Milliseconds(),
		Lat0: toInt64(l[0]), Lat1: toInt64(l[1]), Lat2: toInt64(l[2]), Lat3: toInt64(l[3]), Lat4: toInt64(l[4]),
		Lat5: toInt64(l[5]), Lat6: toInt64(l[6]), Lat7: toInt64(l[7]), Lat8: toInt64(l[8]), Lat9: toInt64(l[9]),
	}
	if err := q.AddOutgoing(ctx, p); err != nil {
		return err
	}
	p.Res, p.At = hourSeconds, hour
	if err := q.AddOutgoing(ctx, p); err != nil {
		return err
	}
	if h.Host == "" {
		return nil
	}
	for _, a := range h.Answers {
		if !take(k.answers, answerKey{h.Host, int64(a.Status)}, hourAnswers) {
			continue
		}
		err := q.AddOutgoingAnswer(ctx, store.AddOutgoingAnswerParams{ServiceID: service, At: hour, Host: h.Host, Status: int64(a.Status), Requests: toInt64(a.Requests)})
		if err != nil {
			return err
		}
	}
	for _, p := range h.Paths {
		if len(p.Method)+len(p.Path) > maxPath || !take(k.paths, pathKey{h.Host, p.Method, p.Path}, hourPaths) {
			continue
		}
		err := q.AddOutgoingPath(ctx, store.AddOutgoingPathParams{
			ServiceID: service, At: hour, Host: h.Host, Method: p.Method, Path: p.Path, Requests: toInt64(p.Requests), Refused: toInt64(p.Refused),
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// Query is what Read reads: a range ending now, optionally a part of it
// (Since to Until) for everything but the points, and optionally one host,
// to read alone, with its answers and paths. Mask and MaskHost hide what
// the reader may not see in a path and in a host, nil from who sees it
// all; Host is as MaskHost shows it.
type Query struct {
	Range        apitypes.TrafficRange
	Since, Until time.Time
	Host         string

	Mask, MaskHost func(string) string
}

var spans = map[apitypes.TrafficRange]struct{ res, seconds int64 }{
	apitypes.TrafficRange24h: {fine, keepFine},
	apitypes.TrafficRange7d:  {hourSeconds, 7 * 24 * hourSeconds},
	apitypes.TrafficRange30d: {hourSeconds, keepHours},
}

// Read returns the requests a service made over a range, by host. Tracing
// is OutgoingTraced when it sent traces in the range, and otherwise empty:
// why it didn't is the caller's to say.
func (s *Service) Read(ctx context.Context, service int64, q Query) (out apitypes.ServiceOutgoing, err error) {
	err = s.d.Store.ReadTx(ctx, func(db *store.Queries) error {
		out, err = read(ctx, db, service, q)
		return err
	})
	return out, err
}

func read(ctx context.Context, db *store.Queries, service int64, q Query) (apitypes.ServiceOutgoing, error) {
	var none apitypes.ServiceOutgoing
	q.Range = cmp.Or(q.Range, apitypes.TrafficRange24h)
	span := spans[q.Range]
	res, now := span.res, time.Now().Unix()
	since := now - span.seconds
	since -= since % res
	from, until := since, now
	if !q.Since.IsZero() {
		from = max(since, q.Since.Unix())
	}
	if !q.Until.IsZero() {
		until = min(until, q.Until.Unix())
	}
	outside := until <= from
	from -= from % res
	until = max(until, from+1)

	out := apitypes.ServiceOutgoing{
		Host: q.Host, Range: q.Range, ResolutionSeconds: int(res), Since: time.Unix(from, 0).UTC(),
		Points: []apitypes.OutgoingPoint{}, Hosts: []apitypes.OutgoingHost{},
	}
	for _, b := range node.LatencyBounds {
		out.LatencyBoundsMS = append(out.LatencyBoundsMS, b.Milliseconds())
	}
	traced, err := db.GetOutgoingTraced(ctx, service)
	if err != nil && !store.IsNotFound(err) {
		return none, err
	}
	if err == nil {
		out.CountedSince = new(time.Unix(traced.Since, 0).UTC())
		if traced.At >= since-hourSeconds {
			out.Tracing = apitypes.OutgoingTraced
		}
	}

	host := q.Host
	if host != "" && q.MaskHost != nil {
		if host, err = unmasked(ctx, db, service, res, since, host, q.MaskHost); err != nil {
			return none, err
		}
	}
	points, err := db.OutgoingPoints(ctx, store.OutgoingPointsParams{ServiceID: service, Res: res, Since: since, Host: host})
	if err != nil {
		return none, err
	}
	var total sum
	for _, r := range points {
		p := sum{r.Requests, r.Refused, r.Failed, r.DurationMs, [buckets]int64{r.Lat0, r.Lat1, r.Lat2, r.Lat3, r.Lat4, r.Lat5, r.Lat6, r.Lat7, r.Lat8, r.Lat9}}
		out.Points = append(out.Points, apitypes.OutgoingPoint{Time: time.Unix(r.At, 0).UTC(), OutgoingCounts: p.counts(), Latency: p.latency[:]})
		if !outside && r.At >= from && r.At < until {
			total.add(p, 1)
		}
	}
	out.Totals = total.counts()
	if outside {
		out.LineSeconds = int(res)
		return out, nil
	}
	if err := readHosts(ctx, db, service, host, res, from, until, total, &out); err != nil {
		return none, err
	}
	if q.MaskHost != nil {
		for i := range out.Hosts {
			out.Hosts[i].Host = q.MaskHost(out.Hosts[i].Host)
		}
	}
	if q.Host == "" {
		return out, nil
	}

	hourFrom := from - from%hourSeconds
	answers, err := db.OutgoingAnswers(ctx, store.OutgoingAnswersParams{ServiceID: service, Host: host, Since: hourFrom, Until: until})
	if err != nil {
		return none, err
	}
	for _, r := range answers {
		out.Answers = append(out.Answers, apitypes.OutgoingAnswer{Status: int(r.Status), Requests: r.Requests})
	}
	paths, err := db.TopOutgoingPaths(ctx, store.TopOutgoingPathsParams{ServiceID: service, Host: host, Since: hourFrom, Until: until, Lim: topPaths})
	if err != nil {
		return none, err
	}
	for _, p := range paths {
		if q.Mask != nil {
			p.Path = q.Mask(p.Path)
		}
		out.Paths = append(out.Paths, apitypes.OutgoingPath{Method: p.Method, Path: p.Path, Requests: p.Requests, Refused: p.Refused})
	}
	return out, nil
}

const noHost = " "

// Unmasked is the busiest host of the 30 days kept that a reader sees as
// host, which is what they can ask for. With what mask hides in it, it is
// no host at all: naming the host behind a mask doesn't confirm it.
func (s *Service) Unmasked(ctx context.Context, service int64, host string, mask func(string) string) (string, error) {
	return unmasked(ctx, s.d.Store.Queries, service, hourSeconds, 0, host, mask)
}

func unmasked(ctx context.Context, db *store.Queries, service, res, since int64, host string, mask func(string) string) (string, error) {
	if mask(host) != host {
		return noHost, nil
	}
	rows, err := db.TopOutgoingHosts(ctx, store.TopOutgoingHostsParams{ServiceID: service, Res: res, Since: since, Until: math.MaxInt64, Lim: math.MaxInt32})
	if err != nil {
		return "", err
	}
	for _, r := range rows {
		if mask(r.Host) == host {
			return r.Host, nil
		}
	}
	return host, nil
}

func readHosts(ctx context.Context, db *store.Queries, service int64, host string, res, from, until int64, rest sum, out *apitypes.ServiceOutgoing) error {
	rows, err := db.TopOutgoingHosts(ctx, store.TopOutgoingHostsParams{
		ServiceID: service, Res: res, Since: from, Until: until, Host: host, Lim: node.MaxOutgoingHosts,
	})
	if err != nil {
		return err
	}
	intervals := (until - from + res - 1) / res
	cell := (intervals + lineCells - 1) / lineCells * res
	cells := (until - from + cell - 1) / cell
	out.LineSeconds = int(cell)
	names := make([]string, len(rows))
	index := make(map[string]int, len(rows))
	for i, r := range rows {
		h := sum{r.Requests, r.Refused, r.Failed, r.DurationMs, [buckets]int64{r.Lat0, r.Lat1, r.Lat2, r.Lat3, r.Lat4, r.Lat5, r.Lat6, r.Lat7, r.Lat8, r.Lat9}}
		rest.add(h, -1)
		names[i], index[r.Host] = r.Host, i
		out.Hosts = append(out.Hosts, apitypes.OutgoingHost{
			Host: r.Host, OutgoingCounts: h.counts(), PeakPerMinute: float64(r.Peak) * 60 / float64(res),
			Line: make([]int64, cells), RefusedLine: make([]int64, cells),
		})
	}
	if rest.requests > 0 {
		out.OtherHosts = new(rest.counts())
	}
	lines, err := db.OutgoingLines(ctx, store.OutgoingLinesParams{ServiceID: service, Res: res, Since: from, Until: until, Cell: cell, Hosts: names})
	if err != nil {
		return err
	}
	for _, l := range lines {
		h := &out.Hosts[index[l.Host]]
		h.Line[l.Cell], h.RefusedLine[l.Cell] = l.Requests, l.Refused
	}
	seen, err := db.OutgoingFirstSeen(ctx, store.OutgoingFirstSeenParams{ServiceID: service, Hosts: names})
	if err != nil {
		return err
	}
	for _, h := range seen {
		out.Hosts[index[h.Host]].FirstSeen = time.Unix(h.FirstSeen, 0).UTC()
	}
	return nil
}

type sum struct {
	requests, refused, failed, durationMS int64
	latency                               [buckets]int64
}

func (s *sum) add(o sum, times int64) {
	s.requests += times * o.requests
	s.refused += times * o.refused
	s.failed += times * o.failed
	s.durationMS += times * o.durationMS
	for i, n := range o.latency {
		s.latency[i] += times * n
	}
}

func (s *sum) counts() apitypes.OutgoingCounts {
	out := apitypes.OutgoingCounts{Requests: s.requests, Refused: s.refused, Failed: s.failed, P95MS: node.LatencyQuantile(s.latency, 0.95)}
	if s.requests > 0 {
		out.AvgDurationMS = math.Round(float64(s.durationMS)/float64(s.requests)*10) / 10
	}
	return out
}

func toInt64(v uint64) int64 { return int64(min(v, math.MaxInt64)) }
