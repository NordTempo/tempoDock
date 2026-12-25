package core

import (
	"cmp"
	"context"
	"math"
	"net"
	"slices"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/outgoing"
	"github.com/NordTempo/tempoDock/internal/core/redact"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/node/remote"
	"github.com/NordTempo/tempoDock/internal/node/traffic"
	"github.com/NordTempo/tempoDock/internal/sorted"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Traffic statistics (ADR 0033). Each server's Caddy sends the access log
// of service routes to the server's counter (internal/node/traffic). The
// minute tick drains every server's counts along with its resource
// samples, maps hostnames to services and, in one transaction, adds a
// minute point and the hour so far per service, and the hour's paths.
// When an hour is over its paths are trimmed to the top 100 and points
// past retention are pruned. Open pages patch from one traffic
// event per environment. Nothing runs that the stats tick doesn't already
// run, and a minute without requests writes nothing.

const (
	trafficHour      = 3600
	trafficKeep1m    = 24 * 60 * 60
	trafficKeepHours = 30 * 24 * 60 * 60

	trafficTopPaths = 20

	projectTrafficHours = 24

	maxTrafficBots = 512
)

type trafficState struct {
	hosts map[trafficHost]store.ListTrafficHostsRow

	changed uint64

	hour int64

	services map[int64]*serviceTraffic
}

// trafficHost is a hostname and, for a path of it that goes to another
// service, that service's route key (node.HostTraffic.Key).
type trafficHost struct{ name, key string }

type serviceTraffic struct {
	host   store.ListTrafficHostsRow
	counts node.HostTraffic
	paths  map[trafficPathKey]*node.PathCount
	// latency is the paths' latency buckets added up.
	latency [latencyBuckets]int64
	// bots are each bot's requests (ADR 0116), by ID; nil without any.
	bots map[string]*node.BotCount
}

const latencyBuckets = len(node.LatencyBounds) + 1

type trafficPathKey struct{ method, path string }

func (tr *trafficState) loadHosts(ctx context.Context, q *store.Queries) error {
	rows, err := q.ListTrafficHosts(ctx)
	if err != nil {
		return err
	}
	tr.hosts = make(map[trafficHost]store.ListTrafficHostsRow, len(rows))
	for _, r := range rows {
		h := trafficHost{name: r.Hostname}
		if r.ByPath {
			h.key = routeKey(r.ServiceID)
		}
		tr.hosts[h] = r
	}
	return nil
}

func (tr *trafficState) lookup(host, key string) (store.ListTrafficHostsRow, bool) {
	if row, ok := tr.hosts[trafficHost{host, key}]; ok {
		return row, true
	}
	row, ok := tr.hosts[trafficHost{wildcardOf(host), key}]
	return row, ok
}

func (tr *trafficState) addUp(ctx context.Context, q *store.Queries, serverID int64, hosts []node.HostTraffic, reloaded *bool) error {
	for _, h := range hosts {
		row, ok := tr.lookup(h.Host, h.Key)
		if !ok && !*reloaded {
			*reloaded = true
			if err := tr.loadHosts(ctx, q); err != nil {
				return err
			}
			row, ok = tr.lookup(h.Host, h.Key)
		}
		if !ok || row.ServerID != serverID {
			continue
		}
		st := tr.services[row.ServiceID]
		if st == nil {
			st = &serviceTraffic{host: row, paths: map[trafficPathKey]*node.PathCount{}}
			tr.services[row.ServiceID] = st
		}
		st.counts.Requests += h.Requests
		for i, n := range h.Status {
			st.counts.Status[i] += n
		}
		st.counts.Bytes += h.Bytes
		st.counts.Documents += h.Documents
		st.counts.Duration += h.Duration
		for _, p := range h.Paths[:min(len(h.Paths), traffic.DrainPaths)] {
			k := trafficPathKey{p.Method, p.Path}
			sum := st.paths[k]
			if sum == nil {
				sum = &node.PathCount{Method: p.Method, Path: p.Path}
				st.paths[k] = sum
			}
			sum.Requests += p.Requests
			sum.Errors += p.Errors
			for i, n := range p.Latency {
				sum.Latency[i] += n
				st.latency[i] += toInt64(n)
			}
		}

		for _, b := range h.Bots[:min(len(h.Bots), maxTrafficBots)] {
			sum := st.bots[b.ID]
			if sum == nil {
				if len(st.bots) >= maxTrafficBots {
					continue
				}
				if st.bots == nil {
					st.bots = map[string]*node.BotCount{}
				}
				sum = &node.BotCount{ID: b.ID}
				st.bots[b.ID] = sum
			}
			sum.Requests += b.Requests
			sum.Bytes += b.Bytes
			sum.Refused += b.Refused
			sum.Slowed += b.Slowed
		}
	}
	return nil
}

func (c *Core) trafficTick(ctx context.Context, col *collector, now time.Time, at int64) {
	tr := &col.traffic
	if hour := at - at%trafficHour; hour != tr.hour {
		if err := c.trafficNewHour(ctx, hour, now.Unix()); err != nil {
			c.log.Warn("traffic: new hour", "err", err)
			return
		}
		tr.hour = hour
	}
	clear(tr.services)
	if n := c.routesChanged.Load(); n != tr.changed {
		tr.hosts, tr.changed = nil, n
	}
	reloaded := false
	for i := range col.samples {
		s := &col.samples[i]
		if s.trafficErr != nil {
			c.log.Warn("traffic: drain", "server", s.srv.Name, "err", s.trafficErr)
			continue
		}
		if err := tr.addUp(ctx, c.store.Queries, s.srv.ID, s.traffic, &reloaded); err != nil {
			c.log.Warn("traffic: map hostnames", "err", err)
			return
		}
	}
	if len(tr.services) == 0 {
		return
	}

	points := make(map[int64]apitypes.TrafficPoint, len(tr.services))
	err := c.store.Tx(ctx, func(q *store.Queries) error {
		for id, st := range tr.services {
			l := st.latency
			p := store.AddTrafficParams{
				ServiceID: id, Res: statsMinute, At: at, Requests: toInt64(st.counts.Requests),
				Status2xx: toInt64(st.counts.Status[0]), Status3xx: toInt64(st.counts.Status[1]),
				Status4xx: toInt64(st.counts.Status[2]), Status5xx: toInt64(st.counts.Status[3]),
				Bytes: toInt64(st.counts.Bytes), DurationMs: st.counts.Duration.Milliseconds(),
				Documents: toInt64(st.counts.Documents),
				Lat0:      l[0], Lat1: l[1], Lat2: l[2], Lat3: l[3], Lat4: l[4], Lat5: l[5], Lat6: l[6], Lat7: l[7], Lat8: l[8], Lat9: l[9],
			}
			if err := q.AddTraffic(ctx, p); err != nil {
				return err
			}
			points[id] = trafficPoint(at, trafficCounts(p.Requests, p.Status2xx, p.Status3xx, p.Status4xx, p.Status5xx, p.Bytes, p.DurationMs), l)
			p.Res, p.At = trafficHour, tr.hour
			if err := q.AddTraffic(ctx, p); err != nil {
				return err
			}
			for _, p := range st.paths {
				l := p.Latency
				err := q.AddTrafficPath(ctx, store.AddTrafficPathParams{
					ServiceID: id, At: tr.hour, Method: p.Method, Path: p.Path, Requests: toInt64(p.Requests), Errors: toInt64(p.Errors),
					Lat0: toInt64(l[0]), Lat1: toInt64(l[1]), Lat2: toInt64(l[2]), Lat3: toInt64(l[3]), Lat4: toInt64(l[4]),
					Lat5: toInt64(l[5]), Lat6: toInt64(l[6]), Lat7: toInt64(l[7]), Lat8: toInt64(l[8]), Lat9: toInt64(l[9]),
				})
				if err != nil {
					return err
				}
			}
			for _, b := range st.bots {
				err := q.AddTrafficBot(ctx, store.AddTrafficBotParams{
					ServiceID: id, At: tr.hour, Bot: b.ID, Requests: toInt64(b.Requests), Bytes: toInt64(b.Bytes),
					Refused: toInt64(b.Refused), Slowed: toInt64(b.Slowed),
				})
				if err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		c.log.Warn("traffic: store", "err", err)
		return
	}
	c.trafficErrors(tr.services, at)
	c.publishTraffic(tr, points, at, now)
}

func (c *Core) trafficNewHour(ctx context.Context, hour, now int64) error {
	return c.store.Tx(ctx, func(q *store.Queries) error {
		if err := q.TrimTrafficPaths(ctx, hour-trafficHour); err != nil {
			return err
		}
		for _, p := range []store.PruneTrafficStatsParams{{Res: statsMinute, At: now - trafficKeep1m}, {Res: trafficHour, At: now - trafficKeepHours}} {
			if err := q.PruneTrafficStats(ctx, p); err != nil {
				return err
			}
		}
		if err := q.PruneTrafficBots(ctx, now-trafficKeepHours); err != nil {
			return err
		}
		return q.PruneTrafficPaths(ctx, now-trafficKeepHours)
	})
}

func (c *Core) publishTraffic(tr *trafficState, points map[int64]apitypes.TrafficPoint, at int64, now time.Time) {
	byEnv := map[int64][]int64{}
	for id, st := range tr.services {
		byEnv[st.host.EnvironmentID] = append(byEnv[st.host.EnvironmentID], id)
	}
	point := time.Unix(at, 0).UTC()
	for _, ids := range byEnv {
		h := tr.services[ids[0]].host
		up := &apitypes.TrafficUpdate{Point: point, Services: make([]apitypes.ServiceTrafficPoint, len(ids))}
		for i, id := range ids {
			up.Services[i] = apitypes.ServiceTrafficPoint{Service: tr.services[id].host.ServiceName, Point: points[id]}
		}
		sorted.By(up.Services, func(a, b apitypes.ServiceTrafficPoint) int { return strings.Compare(a.Service, b.Service) })
		c.bus.publish(busEvent{orgID: h.OrgID, projectID: h.ProjectID, envID: h.EnvironmentID, ev: apitypes.Event{
			Type: apitypes.EventTraffic, Time: now.UTC(), Project: h.ProjectName, Environment: h.EnvironmentName, Traffic: up,
		}})
	}
}

func trafficPoint(at int64, counts apitypes.TrafficCounts, latency [latencyBuckets]int64) apitypes.TrafficPoint {
	p := apitypes.TrafficPoint{Time: time.Unix(at, 0).UTC(), TrafficCounts: counts}
	if latency != [latencyBuckets]int64{} {
		p.Latency = latency[:]
	}
	return p
}

func trafficCounts(requests, s2, s3, s4, s5, bytes, durationMS int64) apitypes.TrafficCounts {
	t := apitypes.TrafficCounts{
		Requests: requests, Status2xx: s2, Status3xx: s3, Status4xx: s4, Status5xx: s5, Bytes: bytes,
	}
	if requests > 0 {
		t.AvgDurationMS = float64(durationMS) / float64(requests)
	}
	return t
}

func trafficSpan(r apitypes.TrafficRange, now time.Time) (res, since int64, err error) {
	switch r {
	case apitypes.TrafficRange24h, "":
		return statsMinute, now.Unix() - trafficKeep1m, nil
	case apitypes.TrafficRange7d:
		return trafficHour, now.Unix() - 7*24*60*60, nil
	case apitypes.TrafficRange30d:
		return trafficHour, now.Unix() - trafficKeepHours, nil
	}
	return 0, 0, invalid("range must be 24h, 7d or 30d")
}

// TrafficQuery is what ServiceTraffic reads: a range ending now, and
// optionally a part of it (Since to Until) for the totals and paths, which
// are kept by the hour, so every hour the part touches counts.
type TrafficQuery struct {
	Range        apitypes.TrafficRange
	Since, Until time.Time
}

func (q TrafficQuery) check() error {
	if _, _, err := trafficSpan(q.Range, time.Now()); err != nil {
		return err
	}
	if !q.Since.IsZero() && !q.Until.IsZero() && !q.Since.Before(q.Until) {
		return invalid("since %s is not before until %s", q.Since.Format(time.RFC3339), q.Until.Format(time.RFC3339))
	}
	return nil
}

// ServiceTraffic returns what a service's domains served over a range:
// points, totals and the most requested paths.
func (c *Core) ServiceTraffic(ctx context.Context, a Actor, ref ServiceRef, q TrafficQuery) (apitypes.ServiceTraffic, error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeRead, "reading service traffic")
	if err != nil {
		return apitypes.ServiceTraffic{}, err
	}
	res, since, err := trafficSpan(q.Range, time.Now())
	if err != nil {
		return apitypes.ServiceTraffic{}, err
	}
	if err := q.check(); err != nil {
		return apitypes.ServiceTraffic{}, err
	}
	from, until := since, int64(math.MaxInt64)
	if !q.Since.IsZero() {
		from = max(since, q.Since.Unix())
	}
	from -= from % trafficHour
	if !q.Until.IsZero() {
		until = q.Until.Unix()
	}
	id := ss.svc.ID
	rows, err := c.store.ListTrafficStats(ctx, store.ListTrafficStatsParams{ServiceID: id, Res: res, At: since})
	if err != nil {
		return apitypes.ServiceTraffic{}, err
	}
	tot, err := c.store.TrafficTotals(ctx, store.TrafficTotalsParams{ServiceID: id, Since: from, Until: until})
	if err != nil {
		return apitypes.ServiceTraffic{}, err
	}
	paths, err := c.store.TopTrafficPaths(ctx, store.TopTrafficPathsParams{ServiceID: id, Since: from, Until: until, Lim: trafficTopPaths})
	if err != nil {
		return apitypes.ServiceTraffic{}, err
	}

	out := apitypes.ServiceTraffic{
		Project: ss.project.Name, Environment: ss.env.Name, Service: ss.svc.Name,
		Range: cmp.Or(q.Range, apitypes.TrafficRange24h), ResolutionSeconds: int(res), Since: time.Unix(from, 0).UTC(),
		Totals: trafficCounts(tot.Requests, tot.Status2xx, tot.Status3xx, tot.Status4xx, tot.Status5xx, tot.Bytes, tot.DurationMs),
		Points: make([]apitypes.TrafficPoint, len(rows)),
		Paths:  make([]apitypes.TrafficPath, len(paths)),
	}
	for _, b := range node.LatencyBounds {
		out.LatencyBoundsMS = append(out.LatencyBoundsMS, b.Milliseconds())
	}
	for i, p := range rows {
		out.Points[i] = trafficPoint(p.At, trafficCounts(p.Requests, p.Status2xx, p.Status3xx, p.Status4xx, p.Status5xx, p.Bytes, p.DurationMs),
			[latencyBuckets]int64{p.Lat0, p.Lat1, p.Lat2, p.Lat3, p.Lat4, p.Lat5, p.Lat6, p.Lat7, p.Lat8, p.Lat9})
	}
	for i, p := range paths {
		lat := [latencyBuckets]int64{p.Lat0, p.Lat1, p.Lat2, p.Lat3, p.Lat4, p.Lat5, p.Lat6, p.Lat7, p.Lat8, p.Lat9}
		out.Paths[i] = apitypes.TrafficPath{Method: p.Method, Path: p.Path, Requests: p.Requests, Errors: p.Errors,
			P50MS: node.LatencyQuantile(lat, 0.5), P95MS: node.LatencyQuantile(lat, 0.95), P99MS: node.LatencyQuantile(lat, 0.99)}
	}
	return out, nil
}

func (c *Core) outgoingTick(ctx context.Context, col *collector, now time.Time, at int64) {
	if err := c.outgoing.Tick(ctx, now, at); err != nil {
		c.log.Warn("outgoing requests: new hour", "err", err)
		return
	}
	for i := range col.samples {
		s := &col.samples[i]
		if s.outgoingErr != nil {
			c.log.Warn("outgoing requests: drain", "server", s.srv.Name, "err", s.outgoingErr)
			continue
		}
		late := c.outgoing.Drained(s.srv.ID, at)
		if len(s.outgoing) == 0 {
			continue
		}
		if err := c.addOutgoing(ctx, &col.traffic, s, now, at, late); err != nil {
			c.log.Warn("outgoing requests: store", "server", s.srv.Name, "err", err)
		}
	}
	if err := c.outgoing.Alert(ctx, now, at); err != nil {
		c.log.Warn("outgoing requests: alert", "err", err)
	}
}

func (c *Core) addOutgoing(ctx context.Context, tr *trafficState, s *serverSample, now time.Time, at int64, late bool) error {
	scopes, err := c.store.ListServerServiceScopes(ctx, s.srv.ID)
	if err != nil {
		return err
	}
	envOf := make(map[int64]int64, len(scopes))
	for _, sc := range scopes {
		envOf[sc.ID] = sc.EnvironmentID
	}
	rels := make([]int64, 0, len(s.outgoing))
	for _, r := range s.outgoing {
		rels = append(rels, r.Release)
	}
	senders, err := c.releaseSenders(ctx, rels, now)
	if err != nil {
		return err
	}
	if tr.hosts == nil {
		if err := tr.loadHosts(ctx, c.store.Queries); err != nil {
			return err
		}
	}
	theirs := slices.DeleteFunc(s.outgoing, func(r node.ReleaseOutgoing) bool {
		from := senders[r.Release]
		return envOf[r.Service] == 0 || from.service != r.Service || from.over
	})
	return c.outgoing.Add(ctx, at, late, theirs, func(service int64, host string) bool {
		if name, _, err := net.SplitHostPort(host); err == nil {
			host = name
		}
		d, ok := tr.lookup(host, "")
		return ok && d.EnvironmentID == envOf[service]
	})
}

func (c *Core) outgoingMasks(ctx context.Context, a Actor, ss svcScope) (path, host func(string) string, err error) {
	reveals := a.revealsIn(ss.envScope)
	values, err := c.keptValues(ctx, ss.svc.ID, now(), reveals)
	if err != nil || reveals && len(values) == 0 {
		return nil, nil, err
	}
	red := redact.New(values)
	return func(path string) string { path, _ = red.Line(path); return path }, hostMask(values), nil
}

type outgoingHost struct{ c *Core }

func (h outgoingHost) Sender(ctx context.Context, service int64) (outgoing.Sender, bool, error) {
	if _, err := h.c.store.GetActiveRelease(ctx, service); store.IsNotFound(err) {
		return outgoing.Sender{}, false, nil
	} else if err != nil {
		return outgoing.Sender{}, false, err
	}
	values, err := h.c.keptValues(ctx, service, now(), false)
	if err != nil {
		return outgoing.Sender{}, false, err
	}
	ss, err := h.c.scopeOf(ctx, service)
	if err != nil {
		return outgoing.Sender{}, false, err
	}
	return outgoing.Sender{
		ProjectID: ss.project.ID, Project: ss.project.Name, Environment: ss.env.Name, Service: ss.svc.Name, Mask: hostMask(values),
	}, true, nil
}

// OutgoingQuery is what ServiceOutgoing reads: TrafficQuery's range and
// part of it, and optionally one host.
type OutgoingQuery struct {
	TrafficQuery
	Host string
}

// ServiceOutgoing returns the requests a service made to other sites over
// a range, by host.
func (c *Core) ServiceOutgoing(ctx context.Context, a Actor, ref ServiceRef, q OutgoingQuery) (apitypes.ServiceOutgoing, error) {
	var none apitypes.ServiceOutgoing
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeRead, "reading outgoing requests")
	if err != nil {
		return none, err
	}
	if err := q.check(); err != nil {
		return none, err
	}
	live, err := c.liveMask(ctx, a, ss)
	if err != nil {
		return none, err
	}
	read := outgoing.Query{Range: q.Range, Since: q.Since, Until: q.Until, Host: q.Host}
	if read.Mask, read.MaskHost, err = c.outgoingMasks(ctx, a, ss); err != nil {
		return none, err
	}
	out, err := c.outgoing.Read(ctx, ss.svc.ID, read)
	if err != nil {
		return none, err
	}
	out.Project, out.Environment, out.Service = ss.project.Name, ss.env.Name, ss.svc.Name
	cl, _ := c.tracesClient()
	_, reachable := c.otlpPort(ss.env.ServerID)
	old := false
	if ss.env.ServerID != c.localID {
		st := c.nodes.State(ss.env.ServerID)
		old = st.Status == remote.StatusOnline && st.Hello.Protocol < remote.OutgoingProtocol
	}
	switch {
	case out.Tracing != "" && (!old || out.Totals.Requests > 0):
	case cl == nil:
		out.Tracing = apitypes.OutgoingTracingOff
	case live.tracesElsewhere != "":
		out.Tracing, out.ExportsElsewhere = apitypes.OutgoingElsewhere, live.tracesElsewhere
	case old:
		out.Tracing = apitypes.OutgoingOldServer
	case !reachable:
		out.Tracing = apitypes.OutgoingUnreachable
	default:
		out.Tracing = apitypes.OutgoingSilent
	}
	return out, nil
}

// ProjectsTraffic returns every project's requests per hour over the
// last 24 hours, the hour so far last, counting only the environments the
// actor sees. Projects without requests are left out.
func (c *Core) ProjectsTraffic(ctx context.Context, a Actor) (apitypes.ProjectsTraffic, error) {
	if err := a.require(apitypes.ScopeRead, "reading projects traffic"); err != nil {
		return apitypes.ProjectsTraffic{}, err
	}
	now := time.Now().Unix()
	first := now - now%trafficHour - (projectTrafficHours-1)*trafficHour
	rows, err := c.store.OrgTrafficHours(ctx, store.OrgTrafficHoursParams{OrgID: a.OrgID, SinceAt: first})
	if err != nil {
		return apitypes.ProjectsTraffic{}, err
	}
	hours := map[int64][]int64{}
	for _, r := range rows {
		i := (r.At - first) / trafficHour
		if i < 0 || i >= projectTrafficHours || !a.seesEnv(r.ProjectID, r.EnvironmentID) {
			continue
		}
		if hours[r.ProjectID] == nil {
			hours[r.ProjectID] = make([]int64, projectTrafficHours)
		}
		hours[r.ProjectID][i] += r.Requests
	}
	out := apitypes.ProjectsTraffic{Since: time.Unix(first, 0).UTC(), Projects: []apitypes.ProjectTraffic{}}
	if len(hours) == 0 {
		return out, nil
	}
	projects, err := c.store.ListProjects(ctx, a.OrgID)
	if err != nil {
		return apitypes.ProjectsTraffic{}, err
	}
	for _, p := range projects {
		if h := hours[p.ID]; h != nil && p.ArchivedAt == nil {
			out.Projects = append(out.Projects, apitypes.ProjectTraffic{Project: p.Name, Requests: h})
		}
	}
	sorted.By(out.Projects, func(x, y apitypes.ProjectTraffic) int { return strings.Compare(x.Project, y.Project) })
	return out, nil
}
