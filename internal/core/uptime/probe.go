package uptime

import (
	"context"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/alerts"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

// overridden is a probe that failed on server with err, but whose repeat
// from a second server passed: a probe problem (ADR 0055).
type overridden struct{ server, err string }

// RecordProbe records a probe of chk from server the way the scheduler
// records each result: for tests that skip the scheduler. regular says
// it was on the interval, not a retry; retry says the check failed and
// isn't down yet.
func (s *Service) RecordProbe(ctx context.Context, chk store.ListUptimeScheduleRow, server string, res node.ProbeResult, at time.Time, regular bool) (retry bool) {
	return s.record(ctx, chk, server, res, at, regular, nil)
}

func (s *Service) record(ctx context.Context, chk store.ListUptimeScheduleRow, server string, res node.ProbeResult, at time.Time, regular bool, over *overridden) (retry bool) {
	// During a maintenance window over the check (ADR 0073), a probe is
	// shown but neither counted nor a failure.
	muted := s.d.Host.Muted(chk.ID, chk.ServiceID)
	res.Error = sanitizeProbeError(res.Error)
	probe := &apitypes.UptimeProbe{At: at.UTC(), Up: res.Up, Status: res.Status, LatencyMS: res.Latency.Milliseconds(), Error: res.Error, Server: server}
	s.mu.Lock()
	st := s.checks[chk.ID]
	if st == nil {

		s.mu.Unlock()
		return false
	}
	if st.running && st.probeGen != st.gen {
		s.mu.Unlock()
		return false
	}
	before := st.state
	st.last = probe
	if muted && !res.Up {
		s.mu.Unlock()
		return false
	}
	if !res.Up {
		st.failedOn, st.lastErr = server, res.Error
	}
	step, held, heldLatency, run := st.step(res.Up, regular, at, res.Latency.Milliseconds(), chk.Failures)
	since, failedOn, lastErr, gen := st.since, st.failedOn, st.lastErr, st.gen
	switch {
	case step == stepDown:
		st.downs = append(st.downs, downWrite{open: true, at: since, err: res.Error, server: server})
	case res.Up && before != apitypes.UptimeUp:

		st.downs = append(st.downs, downWrite{at: at})
	}
	s.mu.Unlock()
	s.flushDowns(ctx, chk.ID)

	if step != stepFailing {
		var up, total, latency int64
		if regular && !muted {
			total, latency = 1, res.Latency.Milliseconds()
			if res.Up {
				up = 1
			}
		}
		total, latency = total+held, latency+heldLatency
		if step == stepBlip {
			up += held
		}
		s.addProbes(ctx, chk.ID, up, total, latency)
	}
	key := Key(chk.ID)
	history := false
	switch step {
	case stepUp, stepBlip, stepRecovered:

		s.d.Alerts.Resolve(ctx, key, time.Now())
		switch {
		case over != nil:
			if run == 0 {
				since = at
			}
			s.noteEvent(ctx, chk.ID, apitypes.UptimeProbeProblem, since, at, sanitizeProbeError(over.err), over.server, server)
			history = true
		case step == stepBlip:
			s.noteEvent(ctx, chk.ID, apitypes.UptimeBlip, since, at, lastErr, failedOn, "")
			history = true
		}
	case stepFailing:
		return true
	case stepDown, stepStillDown:

		if !s.runEnded(chk.ID, gen) {
			s.d.Alerts.Signal(ctx, down(chk, s.d.Host.ServerLabel(server, false), res.Error, since))
		}
		if s.runEnded(chk.ID, gen) {
			s.endDowns(ctx, []int64{chk.ID}, at)
			s.d.Alerts.ResolveNow(ctx, key, at)
		}
	}
	if state := s.State(chk.ID); state != before || history {
		s.publish(chk, state, probe, history)
	}
	return false
}

func (s *Service) runEnded(checkID int64, gen int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.checks[checkID]
	return st == nil || st.gen != gen
}

func (s *Service) flushDowns(ctx context.Context, checkID int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.checks[checkID]
	if st == nil || st.flushing {
		return
	}
	st.flushing = true
	defer func() { st.flushing = false }()
	for len(st.downs) > 0 {
		w := st.downs[0]
		s.mu.Unlock()
		at := w.at.UTC()
		var err error
		if w.open {
			err = s.d.Store.OpenUptimeDown(ctx, store.OpenUptimeDownParams{CheckID: checkID, StartedAt: at, Error: w.err, Server: w.server})
		} else {
			err = s.d.Store.EndUptimeDowns(ctx, store.EndUptimeDownsParams{CheckID: checkID, EndedAt: &at})
		}
		s.mu.Lock()
		if err != nil {
			s.d.Log.Warn("uptime: record a down's start or end; the next probe tries again", "check", checkID, "err", err)
			return
		}
		if len(st.downs) > 0 && st.downs[0] == w {
			st.downs = st.downs[1:]
		}
	}
}

func (s *Service) endDowns(ctx context.Context, ids []int64, t time.Time) bool {
	end, ok := t.UTC(), true
	for _, id := range ids {
		if err := s.d.Store.EndUptimeDowns(ctx, store.EndUptimeDownsParams{CheckID: id, EndedAt: &end}); err != nil {
			s.d.Log.Warn("uptime: end a down", "check", id, "err", err)
			ok = false
		}
	}
	return ok
}

func (s *Service) addProbes(ctx context.Context, checkID, up, total, latency int64) {
	if total == 0 {
		return
	}
	t := time.Now().Unix()
	err := s.d.Store.AddUptimeProbe(ctx, store.AddUptimeProbeParams{CheckID: checkID, At: t - t%Minute, Up: up, Total: total, LatencyMsSum: latency})
	if err != nil {
		s.d.Log.Warn("uptime: record probe", "check", checkID, "err", err)
	}
}

func (s *Service) noteEvent(ctx context.Context, checkID int64, kind apitypes.UptimeEventKind, since, end time.Time, errText, server, other string) {
	pick := func(st *checkState) *lastEvent {
		if kind == apitypes.UptimeBlip {
			return &st.blip
		}
		return &st.problem
	}
	s.mu.Lock()
	st := s.checks[checkID]
	if st == nil {
		s.mu.Unlock()
		return
	}
	last := *pick(st)
	s.mu.Unlock()
	endUTC := end.UTC()
	var err error
	if last.id != 0 && since.Sub(last.end) < eventMerge {
		err = s.d.Store.ExtendUptimeEvent(ctx, store.ExtendUptimeEventParams{ID: last.id, EndedAt: &endUTC, Error: errText, Server: server, Other: other})
	} else {
		last.id, err = s.d.Store.AddUptimeEvent(ctx, store.AddUptimeEventParams{CheckID: checkID, Kind: string(kind), StartedAt: since.UTC(),
			EndedAt: &endUTC, Count: 1, Error: errText, Server: server, Other: other})
	}
	if err != nil {
		s.d.Log.Warn("uptime: record "+string(kind), "check", checkID, "err", err)
		return
	}
	last.end = end
	s.mu.Lock()
	if st := s.checks[checkID]; st != nil {
		*pick(st) = last
	}
	s.mu.Unlock()
}

func (s *Service) publish(chk store.ListUptimeScheduleRow, state apitypes.UptimeState, probe *apitypes.UptimeProbe, history bool) {
	shown := *probe
	shown.Server = s.d.Host.ServerLabel(shown.Server, false)
	s.d.Host.Publish(chk, apitypes.Event{Type: apitypes.EventUptime, Uptime: &apitypes.UptimeUpdate{ID: chk.ID, State: state, LastProbe: &shown, History: history}})
}

// down is a check's uptime_down alert.
func down(chk store.ListUptimeScheduleRow, server, reason string, since time.Time) alerts.Signal {
	where := chk.Url
	if u, err := url.Parse(chk.Url); err == nil {
		where = u.Host
		if p := u.EscapedPath(); p != "/" {
			where += p
		}
		if u.RawQuery != "" {
			where += "?" + u.RawQuery
		}
	}
	msg := "Probes from " + server + " keep failing"
	if reason != "" {
		msg += " (" + reason + ")"
	}
	msg += " since " + since.UTC().Format("15:04 MST") + "."
	if chk.ServiceID == 0 {
		msg += " The site is outside Dock; `dock uptime list --outside` shows its check."
	} else {
		msg += " Check the service's logs and status, and its domain's DNS."
	}
	s := alerts.Signal{Key: Key(chk.ID), Kind: apitypes.AlertUptimeDown, Severity: apitypes.SeverityCritical, Title: where + " is down", Message: msg}
	if chk.ServiceID == 0 {
		s.OrgID = chk.OrgID
	} else {
		s.Project, s.Environment, s.Service = chk.Project, chk.Environment, chk.Service
		s.ProjectID, s.ServiceID = chk.ProjectID, chk.ServiceID
	}
	return s
}

func sanitizeProbeError(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	if len(s) > maxProbeError {
		s = s[:maxProbeError]
		for len(s) > 0 && !utf8.ValidString(s) {
			s = s[:len(s)-1]
		}
	}
	return s
}

// Slept settles a service's checks as its environment goes to sleep:
// failures held so far count as up, open downs end, and its alerts
// resolve at once. Their probes pause until it wakes.
func (s *Service) Slept(ctx context.Context, serviceID int64) {

	ctx = context.WithoutCancel(ctx)
	checks, err := s.d.Store.ListServiceUptimeChecks(ctx, serviceID)
	if err != nil {
		return
	}
	t := time.Now()
	ids := make([]int64, len(checks))
	type held struct{ n, latency int64 }
	helds := make([]held, len(checks))
	var stateless []int64
	s.mu.Lock()
	for i, chk := range checks {
		ids[i] = chk.ID
		if st := s.checks[chk.ID]; st != nil {

			helds[i] = held{st.held, st.heldLatency}

			st.downs = append(st.downs, downWrite{at: t})
			st.failures, st.held, st.heldLatency = 0, 0, 0
			st.state = apitypes.UptimeUnknown

			st.gen++
		} else {
			stateless = append(stateless, chk.ID)
		}
	}
	s.mu.Unlock()
	for i, id := range ids {
		s.addProbes(ctx, id, helds[i].n, helds[i].n, helds[i].latency)
		s.d.Alerts.ResolveNow(ctx, Key(id), t)
		s.flushDowns(ctx, id)
	}
	s.endDowns(ctx, stateless, t)
}
