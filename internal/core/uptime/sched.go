package uptime

import (
	"cmp"
	"container/heap"
	"context"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/access"
	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/datapanel"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/node/remote"
	"github.com/NordTempo/tempoDock/internal/sorted"
	"github.com/NordTempo/tempoDock/internal/store"
)

type entry struct {
	chk store.ListUptimeScheduleRow

	access        apitypes.AccessMode
	accessKey     []byte
	accessService int64
	interval      time.Duration
	due           time.Time

	retry time.Time
}

func (e *entry) next() time.Time {
	if !e.retry.IsZero() && e.retry.Before(e.due) {
		return e.retry
	}
	return e.due
}

type entries []*entry

func (h entries) Len() int           { return len(h) }
func (h entries) Less(i, j int) bool { return h[i].next().Before(h[j].next()) }
func (h entries) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *entries) Push(x any)        { *h = append(*h, x.(*entry)) }
func (h *entries) Pop() any {
	old := *h
	e := old[len(old)-1]
	*h = old[:len(old)-1]
	return e
}

// Run is the scheduler until ctx ends: one goroutine and one timer, armed
// for the next due check only while checks exist. With none it waits on
// its kick channel, without a timer or a server watch, so an install
// without checks has no wake-ups unless a load failed (see below). A
// kick (a check added or removed, a service archived) or a server event
// (one joined, connected, left) reloads the checks and servers. A due
// check is probed in its own
// goroutine (at most 8 at once and 2 per organization; past that it waits
// for a probe to end, first come, first served) and is next due an interval after it was due,
// so a slow probe doesn't drift its schedule; a check whose probe still runs
// when it is due again is skipped that once. A check whose probe failed
// and isn't down yet is retried retry_s later (the wake channel hands the
// time over), on the same timer: retries exist only after a failure, so
// a healthy install has no more wake-ups than before. A load that failed
// is tried again a minute later on that timer too.
func (s *Service) Run(ctx context.Context) {
	var changed <-chan struct{}
	var stop func()
	defer func() {
		if stop != nil {
			stop()
		}
	}()
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	var h entries
	var waiting []*entry
	var servers []store.Server
	var reloadAt time.Time
	reload := true
	for {
		if reload || !reloadAt.IsZero() && !time.Now().Before(reloadAt) {
			reload, reloadAt = false, time.Time{}
			if nh, ns, err := s.load(ctx, slices.Concat(h, waiting), time.Now()); err != nil {
				s.d.Log.Error("uptime: load checks", "err", err)
				reloadAt = time.Now().Add(loadRetry)
			} else {
				h, waiting, servers = nh, nil, ns
			}
		}
		now := time.Now()
		waiting = s.probeDue(ctx, &h, waiting, servers, now)
		checks := len(h) + len(waiting)
		switch {
		case checks > 0 && stop == nil:
			changed, stop = s.d.Host.WatchServers()
		case checks == 0 && stop != nil:
			stop()
			changed, stop = nil, nil
		}
		var next time.Time
		var serverEvents <-chan struct{}
		if checks > 0 {
			serverEvents = changed
		}
		if len(h) > 0 {
			next = h[0].next()
		}
		if !reloadAt.IsZero() && (next.IsZero() || reloadAt.Before(next)) {
			next = reloadAt
		}
		var wake <-chan time.Time
		if !next.IsZero() {
			timer.Reset(time.Until(next))
			wake = timer.C
		}
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-s.kick:
			timer.Stop()
			reload = true
		case <-s.wake:
			timer.Stop()
			s.takeRetries(h)
		case <-serverEvents:
			timer.Stop()
			reload = true
		case <-wake:
		}
	}
}

// probeDue starts the probes that are due, first those left waiting for
// a slot, and returns the ones still waiting, in the order they came due.
func (s *Service) probeDue(ctx context.Context, h *entries, waiting []*entry, servers []store.Server, now time.Time) []*entry {
	due := waiting
	for len(*h) > 0 && !(*h)[0].next().After(now) {
		due = append(due, heap.Pop(h).(*entry))
	}
	waiting = nil
	for _, e := range due {
		regular := !e.due.After(now)
		if !s.startProbe(ctx, e, servers, regular) {
			waiting = append(waiting, e)
			continue
		}
		e.retry = time.Time{}
		if regular {
			e.due = e.due.Add(e.interval)
			if !e.due.After(now) {
				e.due = e.due.Add((now.Sub(e.due)/e.interval + 1) * e.interval)
			}
		}
		heap.Push(h, e)
	}
	return waiting
}

func (s *Service) takeRetries(h entries) {
	s.mu.Lock()
	retries := s.retries
	s.retries = nil
	s.mu.Unlock()
	if len(retries) == 0 {
		return
	}
	for _, e := range h {
		if t, ok := retries[e.chk.ID]; ok && t.Before(e.due) {
			e.retry = t
		}
	}
	heap.Init(&h)
}

func (s *Service) load(ctx context.Context, old entries, now time.Time) (entries, []store.Server, error) {
	rows, err := s.d.Store.ListUptimeSchedule(ctx)
	if err != nil {
		return nil, nil, err
	}
	servers, err := s.d.Store.ListServers(ctx)
	if err != nil {
		return nil, nil, err
	}
	sorted.By(servers, func(a, b store.Server) int { return cmp.Compare(a.ID, b.ID) })
	var protected map[string]store.ListProtectedDomainsRow
	var paths hostPaths
	if len(rows) > 0 {
		domains, err := s.d.Store.ListProtectedDomains(ctx)
		if err != nil {
			return nil, nil, err
		}
		protected = make(map[string]store.ListProtectedDomainsRow, len(domains))
		for _, d := range domains {
			protected[d.Hostname] = d
		}
		if paths, err = s.paths(ctx); err != nil {
			return nil, nil, err
		}
	}
	prev := make(map[int64]*entry, len(old))
	for _, e := range old {
		prev[e.chk.ID] = e
	}
	h := make(entries, 0, len(rows))
	live := make(map[int64]bool, len(rows))
	for _, r := range rows {
		e := &entry{chk: r, interval: time.Duration(r.IntervalS) * s.d.Second}

		if u, err := url.Parse(r.Url); err == nil {
			if p, ok := paths.answering(u); ok {
				if p.Down {
					continue
				}
				if p.DomainServiceID == r.ServiceID || paths.on(u.Hostname(), r.ServiceID) {
					e.access, e.accessKey, e.accessService = apitypes.AccessMode(p.Mode), p.AccessKey, p.AccessService
				}
			} else if d, ok := protected[u.Hostname()]; ok && d.ServiceID == r.ServiceID {
				e.access, e.accessKey, e.accessService = apitypes.AccessMode(d.Mode), d.Key, d.ServiceID
			}
		}
		if p, ok := prev[r.ID]; ok && p.interval == e.interval {
			e.due, e.retry = p.due, p.retry
		} else {
			e.due = now.Add(spread(r.ID, e.interval))
		}
		h = append(h, e)
		live[r.ID] = true
	}
	heap.Init(&h)

	var gone []int64
	s.mu.Lock()
	for id := range s.checks {
		if !live[id] {
			delete(s.checks, id)
			gone = append(gone, id)
		}
	}
	for _, e := range h {
		st := s.checks[e.chk.ID]
		if st == nil {
			st = &checkState{state: apitypes.UptimeUnknown}
			s.checks[e.chk.ID] = st
		}
		st.protected = e.access != ""
	}
	s.mu.Unlock()

	for _, a := range s.d.Alerts.Find(func(a store.Alert) bool { return a.Kind == string(apitypes.AlertUptimeDown) }) {
		id, err := strconv.ParseInt(strings.TrimPrefix(a.Key, "uptime:"), 10, 64)
		if err == nil && live[id] {
			continue
		}
		s.d.Alerts.ResolveNow(ctx, a.Key, time.Now())
		if err == nil {
			gone = append(gone, id)
		}
	}

	s.endDowns(ctx, gone, now)
	return h, servers, nil
}

func spread(id int64, interval time.Duration) time.Duration {
	if interval <= 0 {
		return 0
	}
	return time.Duration(uint64(id) * 0x9E3779B97F4A7C15 % uint64(interval))
}

// startProbe starts a due check's probe, or passes over a check that is
// asleep or whose last probe still runs. False means every slot is taken:
// the wake channel says when one is free.
func (s *Service) startProbe(ctx context.Context, e *entry, servers []store.Server, regular bool) bool {
	chk := e.chk
	s.mu.Lock()
	st := s.checks[chk.ID]
	if st == nil || st.running || s.d.Host.Asleep(chk.EnvironmentID) {
		s.mu.Unlock()
		return true
	}
	if s.inFlight >= maxProbes || s.orgInFlight[chk.OrgID] >= orgProbes {
		s.blocked = true
		s.mu.Unlock()
		return false
	}
	st.running, st.probeGen = true, st.gen
	s.inFlight++
	s.orgInFlight[chk.OrgID]++
	s.mu.Unlock()
	srv := s.prober(servers, chk.ID, chk.ServerID, e.access != "")
	s.d.Host.Go("probing an uptime check", func() { s.runProbe(ctx, e, srv, servers, regular) })
	return true
}

// probeCookie is the session a probe of e's check carries through the
// protection of what answers its URL (ADR 0030, "Uptime probes"), made
// anew for each probe: bound to the URL's host, a domain of the check's
// service or one it gets a path of (load), and valid for a minute. Getting
// the key and signing take microseconds.
func (s *Service) probeCookie(e *entry) (string, error) {
	chk := e.chk
	u, err := url.Parse(chk.Url)
	if err != nil {
		return "", err
	}
	key, err := s.d.Host.ProbeKey(e.accessService, e.access, e.accessKey)
	if err != nil {
		return "", fmt.Errorf("open access key of service %d: %w", e.accessService, err)
	}
	return access.ProbeCookie(key, u.Hostname(), time.Now()), nil
}

func (s *Service) runProbe(ctx context.Context, e *entry, srv store.Server, servers []store.Server, regular bool) {
	chk := e.chk
	retry := false
	defer func() {
		s.mu.Lock()
		if st := s.checks[chk.ID]; st != nil {
			st.running = false
			if retry {
				if s.retries == nil {
					s.retries = map[int64]time.Time{}
				}
				s.retries[chk.ID] = time.Now().Add(time.Duration(chk.RetryS) * s.d.Second)
			}
		}
		s.inFlight--
		if s.orgInFlight[chk.OrgID]--; s.orgInFlight[chk.OrgID] <= 0 {
			delete(s.orgInFlight, chk.OrgID)
		}
		wake := retry || s.blocked
		s.blocked = false
		s.mu.Unlock()
		if wake {
			select {
			case s.wake <- struct{}{}:
			default:
			}
		}
	}()
	timeout := time.Duration(chk.TimeoutMs) * time.Millisecond
	req := node.ProbeRequest{URL: chk.Url, ExpectStatus: int(chk.ExpectStatus), Timeout: timeout}
	if e.access != "" {
		cookie, err := s.probeCookie(e)
		if err != nil {

			s.d.Log.Warn("uptime: sign a probe's session", "check", chk.ID, "err", err)
		}
		req.Cookie = cookie
	}
	pctx, cancel := context.WithTimeout(ctx, timeout+30*time.Second)
	defer cancel()
	at := time.Now()
	res, err := s.probeOn(pctx, srv, req)
	prober := srv.Name
	if err != nil && !srv.Local {
		s.d.Log.Warn("uptime: probe on another server failed; the control plane probes", "check", chk.ID, "server", srv.Name, "err", err)
		prober = s.d.Host.LocalName()
		res, err = s.d.Local.Probe(pctx, req)
	}
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		s.d.Log.Warn("uptime: probe", "check", chk.ID, "err", err)
		return
	}
	slowFails(&res, chk.SlowMs)
	if !res.Up && chk.Confirm && s.wouldGoDown(chk) {
		if other, ok := s.confirmer(servers, chk.ID, chk.ServerID, e.access != "", prober); ok {
			again, err := s.probeOn(pctx, other, req)
			if ctx.Err() != nil {
				return
			}
			if err == nil {
				slowFails(&again, chk.SlowMs)
			}
			if err == nil && again.Up {
				s.record(ctx, chk, other.Name, again, at, regular, &overridden{server: prober, err: res.Error})
				return
			}
		}
	}
	retry = s.record(ctx, chk, prober, res, at, regular, nil)
}

func (s *Service) probeOn(ctx context.Context, srv store.Server, req node.ProbeRequest) (node.ProbeResult, error) {
	rt := s.d.Host.Runtime(srv.ID)
	if rt == nil {
		return node.ProbeResult{}, datapanel.Errorf(apitypes.CodeServerOffline, "the server is offline")
	}
	return rt.Probe(ctx, req)
}

func slowFails(res *node.ProbeResult, slowMs int64) {
	if slowMs > 0 && res.Up && res.Latency.Milliseconds() > slowMs {
		res.Up = false
		res.Error = fmt.Sprintf("answered in %d ms, slower than %d ms", res.Latency.Milliseconds(), slowMs)
	}
}

func (s *Service) wouldGoDown(chk store.ListUptimeScheduleRow) bool {
	if s.d.Host.Muted(chk.ID, chk.ServiceID) {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.checks[chk.ID]
	return st != nil && st.state != apitypes.UptimeDown && st.failures+1 >= chk.Failures
}

func (s *Service) prober(servers []store.Server, checkID, envServer int64, protected bool) store.Server {
	local, cands := s.candidates(servers, envServer, protected)
	if len(cands) == 0 {
		return local
	}
	return cands[checkID%int64(len(cands))]
}

func (s *Service) candidates(servers []store.Server, envServer int64, protected bool) (store.Server, []store.Server) {
	var local store.Server
	cands := make([]store.Server, 0, len(servers))
	for _, srv := range servers {
		if srv.Local {
			local = srv
		}
		switch {
		case protected:
		case srv.ID == envServer || srv.RevokedAt != nil:
		case srv.Local:
			cands = append(cands, srv)
		case s.d.Host.Runtime(srv.ID) != nil && s.d.Host.Protocol(srv.ID) >= remote.ProbeProtocol:
			cands = append(cands, srv)
		}
	}
	return local, cands
}

func (s *Service) confirmer(servers []store.Server, checkID, envServer int64, protected bool, prober string) (store.Server, bool) {
	_, cands := s.candidates(servers, 0, protected)
	cands = slices.DeleteFunc(cands, func(srv store.Server) bool { return srv.Name == prober })
	if len(cands) == 0 {
		return store.Server{}, false
	}
	others := slices.DeleteFunc(slices.Clone(cands), func(srv store.Server) bool { return srv.ID == envServer })
	if len(others) > 0 {
		cands = others
	}
	if i := slices.IndexFunc(cands, func(srv store.Server) bool { return srv.Local }); i >= 0 {
		return cands[i], true
	}
	return cands[checkID%int64(len(cands))], true
}

// Tick rolls finished hours of minute rows into hour rows and finished
// days into day rows, and trims what is past keeping: the statistics
// tick calls it.
func (s *Service) Tick(ctx context.Context, now time.Time) {
	s.mu.Lock()
	active, from := len(s.checks) > 0, s.rolledTo
	s.mu.Unlock()
	if !active {
		return
	}
	end, err := s.rollUp(ctx, now, from)
	if err != nil {
		s.d.Log.Warn("uptime: roll up", "err", err)
		return
	}
	if end == 0 {
		return
	}
	s.mu.Lock()
	s.rolledTo = end
	dayFrom := s.dayRolledTo
	s.mu.Unlock()
	days, err := s.rollUpDays(ctx, now, end, dayFrom)
	if err != nil {
		s.d.Log.Warn("uptime: roll up days", "err", err)
		return
	}
	s.mu.Lock()
	s.dayRolledTo = days
	s.mu.Unlock()
}

func (s *Service) rollUpDays(ctx context.Context, now time.Time, hourEnd, rolledTo int64) (int64, error) {
	if rolledTo == 0 {
		last, err := s.d.Store.LastUptimeDay(ctx)
		if err != nil {
			return 0, err
		}
		if last > 0 {
			rolledTo = last + Day
		}
	}
	from := max(rolledTo, firstWholeDay(now))
	end := hourEnd - hourEnd%Day
	if end <= from {
		return from, nil
	}
	return end, s.d.Store.Tx(ctx, func(q *store.Queries) error {
		for d := from; d < end; d += Day {
			if err := q.RollupUptimeDay(ctx, store.RollupUptimeDayParams{FromAt: d, ToAt: d + Day}); err != nil {
				return err
			}
		}
		return q.PruneUptimeStats(ctx, store.PruneUptimeStatsParams{Res: Day, At: now.Unix() - keepDay})
	})
}

func (s *Service) rollUp(ctx context.Context, now time.Time, rolledTo int64) (int64, error) {
	cut := now.Unix() - Minute
	end := cut - cut%Hour
	oldest := now.Unix() - KeepMinute
	from := max(rolledTo, oldest-oldest%Hour+Hour)
	if end <= from {
		return 0, nil
	}
	return end, s.d.Store.Tx(ctx, func(q *store.Queries) error {
		for h := from; h < end; h += Hour {
			if err := q.RollupUptimeHour(ctx, store.RollupUptimeHourParams{FromAt: h, ToAt: h + Hour}); err != nil {
				return err
			}
		}
		if err := q.PruneUptimeStats(ctx, store.PruneUptimeStatsParams{Res: Minute, At: now.Unix() - KeepMinute}); err != nil {
			return err
		}
		others, downs := now.Add(-keepEvents).UTC(), now.Add(-keepDay*time.Second).UTC()
		if err := q.PruneUptimeEvents(ctx, store.PruneUptimeEventsParams{OthersBefore: &others, DownsBefore: &downs}); err != nil {
			return err
		}
		return q.PruneUptimeStats(ctx, store.PruneUptimeStatsParams{Res: Hour, At: now.Unix() - keepHour})
	})
}
