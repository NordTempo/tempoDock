package core

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/httpkit"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Uptime checks (ADR 0055). A project admin adds a URL on one of a
// service's domains; the scheduler (uptime_sched.go) has another server
// probe it every interval. Only confirmed downtime counts ("Confirmed
// downtime"): after a failed probe the check is probed again every
// retry_s seconds, and its failures-th failure in a row (repeated once
// from a second server, when there is one and confirm is on) makes it
// down: an uptime_down alert and a down event from its first failure;
// the next success resolves both. Failures that stop sooner are a blip,
// and a failure the second server doesn't share a probe problem: events
// in the check's history only. Each probe on the interval adds to its
// minute's row in uptime_stats, a failed one only once its run ended,
// as down when it was confirmed and as up otherwise; the statistics
// tick rolls finished hours into hour rows and trims both. A check's
// state and last probe live in memory only: after a restart they are
// unknown until it is probed again.

const (
	uptimeMaxChecks = 10

	uptimeOrgMaxChecks    = 50
	uptimeOrgProbes       = 2
	uptimeMaxProbes       = 8
	uptimeMinInterval     = 30 * time.Second
	uptimeMaxInterval     = time.Hour
	uptimeDefaultInterval = time.Minute
	uptimeDefaultTimeout  = 10 * time.Second
	uptimeMaxTimeout      = 30 * time.Second

	uptimeDefaultFailures = 3
	uptimeMaxFailures     = 10
	uptimeDefaultRetry    = 20 * time.Second
	uptimeMinRetry        = 10 * time.Second
	uptimeMaxRetry        = time.Minute

	uptimeIncidents = 5
	uptimeHistory   = 10

	uptimeEventMerge = 10 * time.Minute

	uptimeKeepEvents = 7 * 24 * time.Hour

	uptimeMinute     = 60
	uptimeHour       = 3600
	uptimeBucket     = 1800
	uptimeKeepMinute = 24 * 3600
	uptimeKeepHour   = 30 * 24 * 3600
	// Day rows (UTC days) are status pages' history (ADR 0073), kept as
	// long as a page shows.
	uptimeDay     = 86400
	uptimeKeepDay = apitypes.StatusDays * uptimeDay
)

type uptimeState struct {
	kick chan struct{}

	inFlight    int
	orgInFlight map[int64]int

	second time.Duration

	wake chan struct{}

	mu sync.Mutex

	checks map[int64]*checkState

	retries map[int64]time.Time

	rolledTo int64

	dayRolledTo int64
}

type checkState struct {
	running bool

	protected bool

	failures    int64
	held        int64
	heldLatency int64

	since             time.Time
	failedOn, lastErr string
	state             apitypes.UptimeState
	last              *apitypes.UptimeProbe

	blip, problem lastEvent

	downs []downWrite

	flushing bool

	gen, probeGen int
}

type downWrite struct {
	open        bool
	at          time.Time
	err, server string
}

type lastEvent struct {
	id  int64
	end time.Time
}

type uptimeStep int

const (
	stepUp uptimeStep = iota

	stepBlip

	stepRecovered

	stepFailing

	stepDown

	stepStillDown
)

func (st *checkState) step(up, regular bool, at time.Time, latency, failures int64) (s uptimeStep, held, heldLatency, run int64) {
	if up {
		held, heldLatency, run = st.held, st.heldLatency, st.failures
		st.held, st.heldLatency, st.failures = 0, 0, 0
		switch {
		case st.state == apitypes.UptimeDown:
			s = stepRecovered
		case run > 0:
			s = stepBlip
		default:
			s = stepUp
		}
		st.state = apitypes.UptimeUp
		return s, held, heldLatency, run
	}
	if st.failures == 0 {
		st.since = at
	}
	st.failures++
	switch {
	case st.state == apitypes.UptimeDown:
		return stepStillDown, 0, 0, 0
	case st.failures >= failures:
		held, heldLatency = st.held, st.heldLatency
		st.held, st.heldLatency = 0, 0
		st.state = apitypes.UptimeDown
		return stepDown, held, heldLatency, 0
	}
	if regular {
		st.held++
		st.heldLatency += latency
	}
	return stepFailing, 0, 0, 0
}

func newUptimeState() uptimeState {
	return uptimeState{kick: make(chan struct{}, 1), wake: make(chan struct{}, 1), orgInFlight: map[int64]int{}, second: time.Second, checks: map[int64]*checkState{}}
}

func (c *Core) kickUptime() {
	select {
	case c.uptime.kick <- struct{}{}:
	default:
	}
}

func uptimeKey(checkID int64) string { return "uptime:" + strconv.FormatInt(checkID, 10) }

// AddUptimeCheck adds an uptime check to a service. Project admins only.
func (c *Core) AddUptimeCheck(ctx context.Context, a Actor, ref ServiceRef, req apitypes.AddUptimeCheckRequest) (apitypes.UptimeCheck, error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeAdmin, "adding an uptime check")
	if err != nil {
		return apitypes.UptimeCheck{}, err
	}
	if ss.svc.ArchivedAt != nil {
		return apitypes.UptimeCheck{}, invalid("service %s is archived; uptime checks are for live services", ss)
	}
	set, err := newUptimeSettings(req, uptimeMinInterval)
	if err != nil {
		return apitypes.UptimeCheck{}, err
	}
	params := createParams(set)
	params.ServiceID, params.CreatedAt, params.CreatedBy = &ss.svc.ID, now(), a.Name
	domains, err := c.store.ListDomainsByService(ctx, ss.svc.ID)
	if err != nil {
		return apitypes.UptimeCheck{}, err
	}
	if params.Url, err = checkURL(req.URL, ss, domains); err != nil {
		return apitypes.UptimeCheck{}, err
	}
	rows, err := c.insertUptimeChecks(ctx, a, ss, []store.CreateUptimeCheckParams{params}, false)
	if err != nil {
		return apitypes.UptimeCheck{}, err
	}
	row := rows[0]
	servers, err := c.store.ListServers(ctx)
	if err != nil {
		return apitypes.UptimeCheck{}, err
	}
	out := c.toUptimeCheck(row, ss.env.ServerID, servers, a.Operator)
	out.Series = uptimeSeries(nil, time.Now())
	return out, nil
}

func (c *Core) insertUptimeChecks(ctx context.Context, a Actor, ss svcScope, params []store.CreateUptimeCheckParams, skip bool) ([]store.UptimeCheck, error) {
	var rows []store.UptimeCheck
	err := c.store.Tx(ctx, func(q *store.Queries) error {
		existing, err := q.ListServiceUptimeChecks(ctx, ss.svc.ID)
		if err != nil {
			return err
		}
		n, err := q.CountOrgUptimeChecks(ctx, ss.project.OrgID)
		if err != nil {
			return err
		}
		have := len(existing)
		for _, p := range params {
			switch {
			case n >= uptimeOrgMaxChecks && skip, have >= uptimeMaxChecks && skip:
				return nil
			case n >= uptimeOrgMaxChecks:
				return conflict("this organization has %d uptime checks already, the most it may have; remove one with `dock uptime remove`", uptimeOrgMaxChecks)
			case have >= uptimeMaxChecks:
				return conflict("service %s has %d uptime checks already, the most it may have; remove one with `dock uptime remove`", ss, uptimeMaxChecks)
			}
			row, err := q.CreateUptimeCheck(ctx, p)
			if err != nil {
				return err
			}
			rows = append(rows, row)
			n, have = n+1, have+1
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		c.audit(ctx, a, "uptime.add", &ss.project, &ss.env, ss.String(), "added uptime check "+strconv.FormatInt(r.ID, 10)+" of "+r.Url)
	}
	if len(rows) > 0 {
		c.kickUptime()
	}
	return rows, nil
}

// domainChecks are the auto checks (ADR 0059) of the service's verified
// domains, those that don't redirect, on hosts it has no check of yet:
// GET https://<host>/ with the default settings. A wildcard names no
// page to check and gets none.
func domainChecks(ss svcScope, domains []store.Domain, existing []store.UptimeCheck, by string) []store.CreateUptimeCheckParams {
	checked := map[string]bool{}
	for _, r := range existing {
		if u, err := url.Parse(r.Url); err == nil {
			checked[u.Hostname()] = true
		}
	}
	var out []store.CreateUptimeCheckParams
	for _, d := range domains {
		_, wild := wildcardParent(d.Hostname)
		if d.VerifiedAt == nil || d.RedirectTo != "" || wild || checked[d.Hostname] {
			continue
		}
		checked[d.Hostname] = true
		p := createParams(defaultUptimeSettings())
		p.ServiceID, p.Url, p.CreatedAt, p.CreatedBy, p.Auto = &ss.svc.ID, "https://"+d.Hostname+"/", now(), by, true
		out = append(out, p)
	}
	return out
}

// CheckDomains adds an auto check (ADR 0059) for each of a service's
// verified domains without a check, the Uptime tab's "Check all
// domains", and returns the service's checks. Project admins only.
func (c *Core) CheckDomains(ctx context.Context, a Actor, ref ServiceRef) ([]apitypes.UptimeCheck, error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeAdmin, "adding uptime checks")
	if err != nil {
		return nil, err
	}
	if ss.svc.ArchivedAt != nil {
		return nil, invalid("service %s is archived; uptime checks are for live services", ss)
	}
	domains, err := c.store.ListDomainsByService(ctx, ss.svc.ID)
	if err != nil {
		return nil, err
	}
	existing, err := c.store.ListServiceUptimeChecks(ctx, ss.svc.ID)
	if err != nil {
		return nil, err
	}
	if _, err := c.insertUptimeChecks(ctx, a, ss, domainChecks(ss, domains, existing, a.Name), false); err != nil {
		return nil, err
	}
	return c.ListUptimeChecks(ctx, a, ref)
}

// autoUptimeChecks adds Dock's own checks (ADR 0059) of a live service's
// verified domains (only host, unless empty) that have none: when a
// domain is verified and when the service's first release goes live.
// A domain whose DNS names no public address is left out, since a probe
// couldn't reach it (a LAN or tailnet install). Best effort: caps skip,
// failures are logged.
func (c *Core) autoUptimeChecks(ctx context.Context, ss svcScope, host string) {
	if ss.svc.ArchivedAt != nil || ss.svc.StoppedAt != nil {
		return
	}
	if _, err := c.store.GetActiveRelease(ctx, ss.svc.ID); err != nil {
		return
	}
	domains, err := c.store.ListDomainsByService(ctx, ss.svc.ID)
	if err == nil && host != "" {
		domains = slices.DeleteFunc(domains, func(d store.Domain) bool { return d.Hostname != host })
	}
	var existing []store.UptimeCheck
	if err == nil {
		existing, err = c.store.ListServiceUptimeChecks(ctx, ss.svc.ID)
	}
	if err != nil {
		c.log.Warn("uptime: add checks of domains", "service", ss.String(), "err", err)
		return
	}
	params := slices.DeleteFunc(domainChecks(ss, domains, existing, System.Name), func(p store.CreateUptimeCheckParams) bool {
		u, _ := url.Parse(p.Url)
		lctx, cancel := context.WithTimeout(ctx, verifyLookupTimeout)
		defer cancel()
		addrs, err := c.lookupIP(lctx, u.Hostname())
		return err != nil || !slices.ContainsFunc(addrs, httpkit.IsPublicAddr)
	})
	if len(params) == 0 {
		return
	}
	if _, err := c.insertUptimeChecks(ctx, System.InOrg(ss.project.OrgID), ss, params, true); err != nil {
		c.log.Warn("uptime: add checks of domains", "service", ss.String(), "err", err)
	}
}

func parseExpectStatus(s string) (int64, error) {
	switch s {
	case "":
		return 200, nil
	case "2xx":
		return node.ExpectClass2xx, nil
	case "3xx":
		return node.ExpectClass3xx, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 100 || n > 599 {
		return 0, invalid("expected status %q must be a status code (100 to 599), 2xx or 3xx", s)
	}
	return int64(n), nil
}

func expectStatusString(v int64) string {
	if v == node.ExpectClass2xx || v == node.ExpectClass3xx {
		return strconv.FormatInt(v, 10) + "xx"
	}
	return strconv.FormatInt(v, 10)
}

type uptimeSettings = store.UpdateUptimeCheckParams

func defaultUptimeSettings() uptimeSettings {
	return uptimeSettings{
		ExpectStatus: 200, IntervalS: int64(uptimeDefaultInterval / time.Second), TimeoutMs: uptimeDefaultTimeout.Milliseconds(),
		Failures: uptimeDefaultFailures, RetryS: int64(uptimeDefaultRetry / time.Second), Confirm: true,
	}
}

func createParams(s uptimeSettings) store.CreateUptimeCheckParams {
	return store.CreateUptimeCheckParams{ExpectStatus: s.ExpectStatus, IntervalS: s.IntervalS, TimeoutMs: s.TimeoutMs,
		Failures: s.Failures, RetryS: s.RetryS, SlowMs: s.SlowMs, Confirm: s.Confirm}
}

func newUptimeSettings(req apitypes.AddUptimeCheckRequest, floor time.Duration) (uptimeSettings, error) {
	s := defaultUptimeSettings()
	var err error
	if s.ExpectStatus, err = parseExpectStatus(req.ExpectStatus); err != nil {
		return s, err
	}
	if req.IntervalSeconds != 0 {
		s.IntervalS = int64(req.IntervalSeconds)
	}
	if req.TimeoutSeconds != 0 {
		s.TimeoutMs = int64(req.TimeoutSeconds) * 1000
	}
	applyUptimeSettings(&s, req.CheckSettings)
	return s, validCheck(s, floor)
}

func applyUptimeSettings(s *uptimeSettings, req apitypes.CheckSettings) {
	if req.FailuresBeforeDown != 0 {
		s.Failures = int64(req.FailuresBeforeDown)
	}
	if req.RetrySeconds != 0 {
		s.RetryS = int64(req.RetrySeconds)
	}
	if req.SlowMs != nil {
		s.SlowMs = int64(*req.SlowMs)
	}
	if req.ConfirmElsewhere != nil {
		s.Confirm = *req.ConfirmElsewhere
	}
}

func validCheck(s uptimeSettings, floor time.Duration) error {
	interval, timeout := time.Duration(s.IntervalS)*time.Second, time.Duration(s.TimeoutMs)*time.Millisecond
	retry := time.Duration(s.RetryS) * time.Second
	switch {
	case interval < floor || interval > uptimeMaxInterval:
		return invalid("the interval must be %s to 1 hour, not %s", seconds(floor), interval)
	case timeout < time.Second || timeout > uptimeMaxTimeout:
		return invalid("the timeout must be 1 to 30 seconds, not %s", timeout)
	case timeout >= interval:
		return invalid("the timeout (%s) must be shorter than the interval (%s)", timeout, interval)
	case s.Failures < 1 || s.Failures > uptimeMaxFailures:
		return invalid("failures before down must be 1 to %d, not %d", uptimeMaxFailures, s.Failures)
	case retry < uptimeMinRetry || retry > uptimeMaxRetry:
		return invalid("the retry interval must be 10 to 60 seconds, not %s", retry)
	case s.SlowMs < 0 || s.SlowMs >= s.TimeoutMs:
		return invalid("slow must be 0 (slow answers count as up) or below the timeout (%s), not %d ms: an answer past the timeout fails anyway", timeout, s.SlowMs)
	}
	return nil
}

func checkSummary(s uptimeSettings) string {
	slow := "slow answers count as up"
	if s.SlowMs > 0 {
		slow = fmt.Sprintf("slower than %d ms fails", s.SlowMs)
	}
	confirm := "not confirmed from another server"
	if s.Confirm {
		confirm = "confirmed from another server"
	}
	return fmt.Sprintf("every %ds, expecting %s, timeout %s, down after %d failures retried every %ds, %s, %s",
		s.IntervalS, expectStatusString(s.ExpectStatus), time.Duration(s.TimeoutMs)*time.Millisecond, s.Failures, s.RetryS, slow, confirm)
}

func seconds(d time.Duration) string { return strconv.Itoa(int(d/time.Second)) + " seconds" }

func parseCheckURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, invalid("%q is not an http:// or https:// URL", raw)
	}
	if u.User != nil {
		return nil, invalid("uptime check URLs can't hold credentials")
	}
	standard := "80"
	if u.Scheme == "https" {
		standard = "443"
	}
	if p := u.Port(); p != "" && p != standard {
		return nil, invalid("uptime checks probe a site as visitors reach it, on ports 80 and 443; drop the port %s", p)
	}
	u.Host, u.Fragment, u.RawFragment = strings.ToLower(u.Hostname()), "", ""
	if strings.Contains(u.Host, ":") {
		u.Host = "[" + u.Host + "]"
	}
	if u.Path == "" {
		u.Path = "/"
	}
	return u, nil
}

func checkURL(raw string, ss svcScope, domains []store.Domain) (string, error) {
	u, err := parseCheckURL(raw)
	if err != nil {
		return "", err
	}
	host := u.Hostname()
	if i := slices.IndexFunc(domains, func(d store.Domain) bool { return d.Hostname == host }); i >= 0 && domains[i].VerifiedAt == nil {

		return "", invalid("%s isn't verified yet; add its TXT record (`dock domain show %s`), then add the check", host, host)
	}
	if !slices.ContainsFunc(domains, func(d store.Domain) bool { return d.Hostname == host }) {
		if len(domains) == 0 {
			return "", invalid("service %s has no domains; add one with `dock domain add` first", ss)
		}
		names := make([]string, len(domains))
		for i, d := range domains {
			names[i] = d.Hostname
		}
		return "", invalid("%s is not a domain of service %s; use one of %s", host, ss, strings.Join(names, ", "))
	}
	return u.String(), nil
}

// UpdateUptimeCheck changes a check's settings in place, keeping its
// history, and returns it with its results. The
// scheduler reloads at once: a new interval starts from now. Project
// admins only.
func (c *Core) UpdateUptimeCheck(ctx context.Context, a Actor, ref ServiceRef, id int64, req apitypes.UpdateUptimeCheckRequest) (apitypes.UptimeCheck, error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeAdmin, "changing an uptime check")
	if err != nil {
		return apitypes.UptimeCheck{}, err
	}
	missing := notFound("uptime check %d not found on service %s; `dock uptime list` lists them", id, ss)
	row, params, changed, err := c.updateCheck(ctx, id, req, uptimeMinInterval, func(r store.UptimeCheck) bool { return ofService(r, ss) }, missing)
	if err != nil || !changed {
		if err != nil {
			return apitypes.UptimeCheck{}, err
		}
		return c.uptimeCheck(ctx, ss, a.Operator, id)
	}
	c.audit(ctx, a, "uptime.update", &ss.project, &ss.env, ss.String(), fmt.Sprintf("changed uptime check %d of %s to %s", id, row.Url, checkSummary(params)))
	c.kickUptime()
	return c.uptimeCheck(ctx, ss, a.Operator, id)
}

func (c *Core) updateCheck(ctx context.Context, id int64, req apitypes.UpdateUptimeCheckRequest, floor time.Duration,
	mine func(store.UptimeCheck) bool, missing error) (store.UptimeCheck, uptimeSettings, bool, error) {
	var row store.UptimeCheck
	var params uptimeSettings
	changed := false
	err := c.store.Tx(ctx, func(q *store.Queries) error {
		var err error
		row, err = q.GetUptimeCheck(ctx, id)
		if store.IsNotFound(err) || (err == nil && !mine(row)) {
			return missing
		}
		if err != nil {
			return err
		}
		if params, err = checkUpdate(row, req, floor); err != nil {
			return err
		}
		if changed = params != uptimeSettingsOf(row); !changed {
			return nil
		}
		_, err = q.UpdateUptimeCheck(ctx, params)
		return err
	})
	return row, params, changed, err
}

func ofService(r store.UptimeCheck, ss svcScope) bool {
	return r.ServiceID != nil && *r.ServiceID == ss.svc.ID
}

func uptimeSettingsOf(r store.UptimeCheck) uptimeSettings {
	return uptimeSettings{ID: r.ID, IntervalS: r.IntervalS, ExpectStatus: r.ExpectStatus, TimeoutMs: r.TimeoutMs,
		Failures: r.Failures, RetryS: r.RetryS, SlowMs: r.SlowMs, Confirm: r.Confirm}
}

func checkUpdate(row store.UptimeCheck, req apitypes.UpdateUptimeCheckRequest, floor time.Duration) (uptimeSettings, error) {
	s := uptimeSettingsOf(row)
	if req == (apitypes.UpdateUptimeCheckRequest{}) {
		return s, invalid("nothing to change: give interval_seconds, expect_status, timeout_seconds or when it is down (failures_before_down, retry_seconds, slow_ms, confirm_elsewhere)")
	}
	var err error
	if req.ExpectStatus != nil {
		if s.ExpectStatus, err = parseExpectStatus(*req.ExpectStatus); err != nil {
			return s, err
		}
	}
	if req.IntervalSeconds != nil {
		s.IntervalS = int64(*req.IntervalSeconds)
	}
	if req.TimeoutSeconds != nil {
		s.TimeoutMs = int64(*req.TimeoutSeconds) * 1000
	}
	applyUptimeSettings(&s, req.CheckSettings)
	return s, validCheck(s, floor)
}

func (c *Core) uptimeCheck(ctx context.Context, ss svcScope, operator bool, id int64) (apitypes.UptimeCheck, error) {
	checks, err := c.uptimeChecks(ctx, ss, operator)
	if err != nil {
		return apitypes.UptimeCheck{}, err
	}
	if i := slices.IndexFunc(checks, func(u apitypes.UptimeCheck) bool { return u.ID == id }); i >= 0 {
		return checks[i], nil
	}
	return apitypes.UptimeCheck{}, notFound("uptime check %d not found on service %s; `dock uptime list` lists them", id, ss)
}

// RemoveUptimeCheck removes a service's uptime check, its history and
// open alert. Project admins only.
func (c *Core) RemoveUptimeCheck(ctx context.Context, a Actor, ref ServiceRef, id int64) error {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeAdmin, "removing an uptime check")
	if err != nil {
		return err
	}
	row, err := c.store.GetUptimeCheck(ctx, id)
	if store.IsNotFound(err) || (err == nil && !ofService(row, ss)) {
		return notFound("uptime check %d not found on service %s; `dock uptime list` lists them", id, ss)
	}
	if err != nil {
		return err
	}
	if err := c.store.DeleteUptimeCheck(ctx, id); err != nil {
		return err
	}
	c.signalAlert(ctx, alertSignal{Key: uptimeKey(id), Resolve: true, Gone: true})
	c.audit(ctx, a, "uptime.remove", &ss.project, &ss.env, ss.String(), "removed uptime check "+strconv.FormatInt(id, 10)+" of "+row.Url)
	c.kickUptime()
	return nil
}

// ListUptimeChecks returns a service's uptime checks with their results:
// state, last probe, percentages, the last day's strip, incidents and
// history. Seven queries however many checks.
func (c *Core) ListUptimeChecks(ctx context.Context, a Actor, ref ServiceRef) ([]apitypes.UptimeCheck, error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeRead, "listing uptime checks")
	if err != nil {
		return nil, err
	}
	return c.uptimeChecks(ctx, ss, a.Operator)
}

func (c *Core) uptimeChecks(ctx context.Context, ss svcScope, operator bool) ([]apitypes.UptimeCheck, error) {
	rows, err := c.store.ListServiceUptimeChecks(ctx, ss.svc.ID)
	if err != nil || len(rows) == 0 {
		return []apitypes.UptimeCheck{}, err
	}
	n := time.Now()
	day, week, month := n.Unix()-uptimeKeepMinute, n.Unix()-7*24*3600, n.Unix()-uptimeKeepHour
	totals, err := c.store.UptimeTotals(ctx, store.UptimeTotalsParams{
		ServiceID: ss.svc.ID, SinceDay: day, SinceWeek: week, SinceMonth: month, MinuteFrom: c.uptimeMinuteFrom(n),
	})
	if err != nil {
		return nil, err
	}
	series, err := c.store.UptimeSeries(ctx, store.UptimeSeriesParams{ServiceID: ss.svc.ID, Since: seriesStart(n)})
	if err != nil {
		return nil, err
	}
	incidents, err := c.store.ListUptimeIncidents(ctx, store.ListUptimeIncidentsParams{ServiceID: ss.svc.ID, PerCheck: uptimeIncidents})
	if err != nil {
		return nil, err
	}
	events, err := c.store.ListUptimeEvents(ctx, store.ListUptimeEventsParams{ServiceID: ss.svc.ID, PerCheck: uptimeHistory})
	if err != nil {
		return nil, err
	}
	return c.checkResults(ctx, rows, ss.env.ServerID, operator, n, checkHistory{totals, series, incidents, events})
}

type checkHistory struct {
	totals    []store.UptimeTotalsRow
	series    []store.UptimeSeriesRow
	incidents []store.ListUptimeIncidentsRow
	events    []store.UptimeEvent
}

func (c *Core) checkResults(ctx context.Context, rows []store.UptimeCheck, envServer int64, operator bool, n time.Time, h checkHistory) ([]apitypes.UptimeCheck, error) {
	totals, series, incidents := h.totals, h.series, h.incidents
	servers, err := c.store.ListServers(ctx)
	if err != nil {
		return nil, err
	}
	slices.SortFunc(incidents, func(x, y store.ListUptimeIncidentsRow) int { return int(y.ID - x.ID) })
	slices.SortFunc(h.events, func(x, y store.UptimeEvent) int { return y.StartedAt.Compare(x.StartedAt) })
	out := make([]apitypes.UptimeCheck, 0, len(rows))
	for _, r := range rows {
		uc := c.toUptimeCheck(r, envServer, servers, operator)
		if i := slices.IndexFunc(totals, func(t store.UptimeTotalsRow) bool { return t.CheckID == r.ID }); i >= 0 {
			t := totals[i]
			uc.Uptime24h, uc.Uptime7d, uc.Uptime30d = percent(t.UpDay, t.TotalDay), percent(t.UpWeek, t.TotalWeek), percent(t.UpMonth, t.TotalMonth)
		}
		uc.Series = uptimeSeries(func(yield func(store.UptimeSeriesRow) bool) {
			for _, s := range series {
				if s.CheckID == r.ID && !yield(s) {
					return
				}
			}
		}, n)
		key := uptimeKey(r.ID)
		for _, in := range incidents {
			if in.Key == key {
				uc.Incidents = append(uc.Incidents, apitypes.UptimeIncident{AlertID: in.ID, Message: in.Message, OpenedAt: in.OpenedAt, ResolvedAt: in.ResolvedAt})
			}
		}
		for _, e := range h.events {
			if e.CheckID != r.ID {
				continue
			}
			ev := apitypes.UptimeEvent{Kind: apitypes.UptimeEventKind(e.Kind), StartedAt: e.StartedAt, EndedAt: e.EndedAt, Count: int(e.Count),
				Error: e.Error, Server: c.serverLabel(e.Server, operator)}
			if e.Other != "" {
				ev.Other = c.serverLabel(e.Other, operator)
			}
			uc.History = append(uc.History, ev)
		}
		out = append(out, uc)
	}
	return out, nil
}

func (c *Core) toUptimeCheck(r store.UptimeCheck, envServer int64, servers []store.Server, operator bool) apitypes.UptimeCheck {
	out := apitypes.UptimeCheck{
		ID: r.ID, URL: r.Url, ExpectStatus: expectStatusString(r.ExpectStatus),
		IntervalSeconds: int(r.IntervalS), TimeoutSeconds: int(r.TimeoutMs / 1000),
		CreatedAt: r.CreatedAt, CreatedBy: r.CreatedBy, Auto: r.Auto, State: apitypes.UptimeUnknown,
		FailuresBeforeDown: int(r.Failures), RetrySeconds: int(r.RetryS), SlowMs: int(r.SlowMs), ConfirmElsewhere: r.Confirm,
		Incidents: []apitypes.UptimeIncident{}, History: []apitypes.UptimeEvent{},
	}
	c.uptime.mu.Lock()
	st := c.uptime.checks[r.ID]
	protected := st != nil && st.protected
	c.uptime.mu.Unlock()
	prober := c.uptimeProber(servers, r.ID, envServer, protected)
	out.Server = c.serverLabel(prober.Name, operator)
	switch other, ok := c.uptimeConfirmer(servers, r.ID, envServer, protected, prober.Name); {
	case protected:
		out.ConfirmUnavailable = "its domain is behind a password or a Dock login, so only the control plane probes it"
	case !ok:
		out.ConfirmUnavailable = "there is no other server to probe from"
	case r.Confirm:
		out.ConfirmFrom = c.serverLabel(other.Name, operator)
	}
	out.State, out.LastProbe = c.checkStatus(r.ID)
	if out.LastProbe != nil {
		p := *out.LastProbe
		p.Server = c.serverLabel(p.Server, operator)
		out.LastProbe = &p
	}
	return out
}

func (c *Core) checkStatus(id int64) (apitypes.UptimeState, *apitypes.UptimeProbe) {
	c.uptime.mu.Lock()
	st := c.uptime.checks[id]
	var state apitypes.UptimeState
	var last *apitypes.UptimeProbe
	if st != nil {
		state, last = st.state, st.last
	}
	c.uptime.mu.Unlock()
	if state == "" || state == apitypes.UptimeUnknown {
		state = apitypes.UptimeUnknown
		c.alerts.mu.Lock()
		if _, open := c.alerts.open[uptimeKey(id)]; open {
			state = apitypes.UptimeDown
		}
		c.alerts.mu.Unlock()
	}
	return state, last
}

func percent(up, total int64) *float64 {
	if total <= 0 {
		return nil
	}
	return ptr(100 * float64(up) / float64(total))
}

func seriesStart(now time.Time) int64 {
	cur := now.Unix() - now.Unix()%uptimeBucket
	return cur - (uptimeKeepMinute/uptimeBucket-1)*uptimeBucket
}

func uptimeSeries(rows func(yield func(store.UptimeSeriesRow) bool), now time.Time) []apitypes.UptimeBucket {
	start := seriesStart(now)
	out := make([]apitypes.UptimeBucket, uptimeKeepMinute/uptimeBucket)
	for i := range out {
		out[i].At = time.Unix(start+int64(i)*uptimeBucket, 0).UTC()
	}
	if rows == nil {
		return out
	}
	for r := range rows {
		if i := (r.Bucket - start) / uptimeBucket; i >= 0 && int(i) < len(out) {
			out[i].Up, out[i].Total = int(r.Up), int(r.Total)
		}
	}
	return out
}

func (c *Core) uptimeMinuteFrom(now time.Time) int64 {
	c.uptime.mu.Lock()
	defer c.uptime.mu.Unlock()
	if c.uptime.rolledTo > 0 {
		return c.uptime.rolledTo
	}
	from := now.Unix() - uptimeKeepMinute
	return from - from%uptimeHour + uptimeHour
}

func (c *Core) uptimeDayFrom(now time.Time) int64 {
	c.uptime.mu.Lock()
	defer c.uptime.mu.Unlock()
	if c.uptime.dayRolledTo > 0 {
		return c.uptime.dayRolledTo
	}
	return firstWholeDay(now)
}

func firstWholeDay(now time.Time) int64 {
	oldest := now.Unix() - uptimeKeepHour
	return oldest - oldest%uptimeDay + uptimeDay
}

func (c *Core) serviceUptimes(ctx context.Context, projectID int64) (map[int64]*apitypes.ServiceUptime, error) {
	rows, err := c.store.UptimeProjectSummary(ctx, store.UptimeProjectSummaryParams{ProjectID: projectID, Since: time.Now().Unix() - uptimeKeepMinute})
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	type sums struct{ up, total int64 }
	out := map[int64]*apitypes.ServiceUptime{}
	totals := map[int64]sums{}
	for _, r := range rows {
		su := out[r.ServiceID]
		if su == nil {
			su = &apitypes.ServiceUptime{State: apitypes.UptimeUnknown}
			out[r.ServiceID] = su
		}
		su.Checks++
		t := totals[r.ServiceID]
		totals[r.ServiceID] = sums{t.up + r.Up, t.total + r.Total}
		state, _ := c.checkStatus(r.ID)
		switch {
		case state == apitypes.UptimeDown:
			su.State = apitypes.UptimeDown
		case state == apitypes.UptimeUp && su.State != apitypes.UptimeDown:
			su.State = apitypes.UptimeUp
		}
	}
	for id, t := range totals {
		out[id].Uptime24h = percent(t.up, t.total)
	}
	return out, nil
}

// overridden is a probe that failed on server with err, but whose repeat
// from a second server passed: a probe problem (ADR 0055).
type overridden struct{ server, err string }

func (c *Core) recordProbe(ctx context.Context, chk store.ListUptimeScheduleRow, server string, res node.ProbeResult, at time.Time, regular bool, over *overridden) (retry bool) {
	// During a maintenance window over the check (ADR 0073), a probe is
	// shown but neither counted nor a failure.
	muted := c.checkMuted(chk.ID, chk.ServiceID)
	res.Error = sanitizeProbeError(res.Error)
	probe := &apitypes.UptimeProbe{At: at.UTC(), Up: res.Up, Status: res.Status, LatencyMS: res.Latency.Milliseconds(), Error: res.Error, Server: server}
	u := &c.uptime
	u.mu.Lock()
	st := u.checks[chk.ID]
	if st == nil {

		u.mu.Unlock()
		return false
	}
	if st.running && st.probeGen != st.gen {
		u.mu.Unlock()
		return false
	}
	before := st.state
	st.last = probe
	if muted && !res.Up {
		u.mu.Unlock()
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
	u.mu.Unlock()
	c.flushDowns(ctx, chk.ID)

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
		c.addUptimeProbes(ctx, chk.ID, up, total, latency)
	}
	key := uptimeKey(chk.ID)
	history := false
	switch step {
	case stepUp, stepBlip, stepRecovered:

		c.signalAlert(ctx, alertSignal{Key: key, Resolve: true})
		switch {
		case over != nil:
			if run == 0 {
				since = at
			}
			c.noteUptimeEvent(ctx, chk.ID, apitypes.UptimeProbeProblem, since, at, sanitizeProbeError(over.err), over.server, server)
			history = true
		case step == stepBlip:
			c.noteUptimeEvent(ctx, chk.ID, apitypes.UptimeBlip, since, at, lastErr, failedOn, "")
			history = true
		}
	case stepFailing:
		return true
	case stepDown, stepStillDown:

		if !c.runEnded(chk.ID, gen) {
			c.signalAlert(ctx, uptimeDown(chk, c.serverLabel(server, false), res.Error, since))
		}
		if c.runEnded(chk.ID, gen) {
			c.endUptimeDowns(ctx, []int64{chk.ID}, at)
			c.resolveAlertNow(ctx, key, at)
		}
	}
	if state := c.checkState(chk.ID); state != before || history {
		c.publishUptime(chk, state, probe, history)
	}
	return false
}

func (c *Core) runEnded(checkID int64, gen int) bool {
	c.uptime.mu.Lock()
	defer c.uptime.mu.Unlock()
	st := c.uptime.checks[checkID]
	return st == nil || st.gen != gen
}

func (c *Core) flushDowns(ctx context.Context, checkID int64) {
	u := &c.uptime
	u.mu.Lock()
	defer u.mu.Unlock()
	st := u.checks[checkID]
	if st == nil || st.flushing {
		return
	}
	st.flushing = true
	defer func() { st.flushing = false }()
	for len(st.downs) > 0 {
		w := st.downs[0]
		u.mu.Unlock()
		at := w.at.UTC()
		var err error
		if w.open {
			err = c.store.OpenUptimeDown(ctx, store.OpenUptimeDownParams{CheckID: checkID, StartedAt: at, Error: w.err, Server: w.server})
		} else {
			err = c.store.EndUptimeDowns(ctx, store.EndUptimeDownsParams{CheckID: checkID, EndedAt: &at})
		}
		u.mu.Lock()
		if err != nil {
			c.log.Warn("uptime: record a down's start or end; the next probe tries again", "check", checkID, "err", err)
			return
		}
		if len(st.downs) > 0 && st.downs[0] == w {
			st.downs = st.downs[1:]
		}
	}
}

func (c *Core) endUptimeDowns(ctx context.Context, ids []int64, t time.Time) bool {
	end, ok := t.UTC(), true
	for _, id := range ids {
		if err := c.store.EndUptimeDowns(ctx, store.EndUptimeDownsParams{CheckID: id, EndedAt: &end}); err != nil {
			c.log.Warn("uptime: end a down", "check", id, "err", err)
			ok = false
		}
	}
	return ok
}

func (c *Core) addUptimeProbes(ctx context.Context, checkID, up, total, latency int64) {
	if total == 0 {
		return
	}
	t := time.Now().Unix()
	err := c.store.AddUptimeProbe(ctx, store.AddUptimeProbeParams{CheckID: checkID, At: t - t%uptimeMinute, Up: up, Total: total, LatencyMsSum: latency})
	if err != nil {
		c.log.Warn("uptime: record probe", "check", checkID, "err", err)
	}
}

func (c *Core) checkState(id int64) apitypes.UptimeState {
	c.uptime.mu.Lock()
	defer c.uptime.mu.Unlock()
	if st := c.uptime.checks[id]; st != nil {
		return st.state
	}
	return ""
}

func (c *Core) noteUptimeEvent(ctx context.Context, checkID int64, kind apitypes.UptimeEventKind, since, end time.Time, errText, server, other string) {
	u := &c.uptime
	pick := func(st *checkState) *lastEvent {
		if kind == apitypes.UptimeBlip {
			return &st.blip
		}
		return &st.problem
	}
	u.mu.Lock()
	st := u.checks[checkID]
	if st == nil {
		u.mu.Unlock()
		return
	}
	last := *pick(st)
	u.mu.Unlock()
	endUTC := end.UTC()
	var err error
	if last.id != 0 && since.Sub(last.end) < uptimeEventMerge {
		err = c.store.ExtendUptimeEvent(ctx, store.ExtendUptimeEventParams{ID: last.id, EndedAt: &endUTC, Error: errText, Server: server, Other: other})
	} else {
		last.id, err = c.store.AddUptimeEvent(ctx, store.AddUptimeEventParams{CheckID: checkID, Kind: string(kind), StartedAt: since.UTC(),
			EndedAt: &endUTC, Count: 1, Error: errText, Server: server, Other: other})
	}
	if err != nil {
		c.log.Warn("uptime: record "+string(kind), "check", checkID, "err", err)
		return
	}
	last.end = end
	u.mu.Lock()
	if st := u.checks[checkID]; st != nil {
		*pick(st) = last
	}
	u.mu.Unlock()
}

func (c *Core) publishUptime(chk store.ListUptimeScheduleRow, state apitypes.UptimeState, probe *apitypes.UptimeProbe, history bool) {
	shown := *probe
	shown.Server = c.serverLabel(shown.Server, false)
	ev := apitypes.Event{Type: apitypes.EventUptime, Uptime: &apitypes.UptimeUpdate{ID: chk.ID, State: state, LastProbe: &shown, History: history}}
	if chk.ServiceID == 0 {

		c.bus.publish(busEvent{orgID: chk.OrgID, ev: ev})
		return
	}
	ss := svcScope{envScope{
		store.Project{ID: chk.ProjectID, OrgID: chk.OrgID, Name: chk.Project},
		store.Environment{ID: chk.EnvironmentID, Name: chk.Environment},
	}, store.Service{ID: chk.ServiceID, Name: chk.Service}}
	c.publish(ss, ev)
}

func uptimeDown(chk store.ListUptimeScheduleRow, server, reason string, since time.Time) alertSignal {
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

		return alertSignal{
			Key: uptimeKey(chk.ID), Kind: apitypes.AlertUptimeDown, Severity: apitypes.SeverityCritical,
			Title: where + " is down", Message: msg + " The site is outside Dock; `dock uptime list --outside` shows its check.",
			orgID: chk.OrgID,
		}
	}
	return alertSignal{
		Key: uptimeKey(chk.ID), Kind: apitypes.AlertUptimeDown, Severity: apitypes.SeverityCritical,
		Title: where + " is down", Message: msg + " Check the service's logs and status, and its domain's DNS.",
		Project: chk.Project, Environment: chk.Environment, Service: chk.Service,
		projectID: chk.ProjectID, serviceID: chk.ServiceID,
	}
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

const maxProbeError = 200

// serverLabel is how a probing server is named to actor: by name for
// operators, else "the control plane" or "another server", as an
// organization doesn't see the platform's servers (ADR 0027).
func (c *Core) serverLabel(name string, operator bool) string {
	switch {
	case operator:
		return name
	case name == c.localName():
		return "the control plane"
	}
	return "another server"
}

func (c *Core) dropUptimeChecks(ctx context.Context, ss svcScope, host string) {
	rows, err := c.store.ListServiceUptimeChecks(ctx, ss.svc.ID)
	if err != nil {
		c.log.Warn("uptime: drop checks of a removed domain", "domain", host, "err", err)
		return
	}
	dropped := false
	for _, r := range rows {
		if u, err := url.Parse(r.Url); err != nil || u.Hostname() != host {
			continue
		}
		if err := c.store.DeleteUptimeCheck(ctx, r.ID); err != nil {
			c.log.Warn("uptime: drop checks of a removed domain", "check", r.ID, "err", err)
			continue
		}
		c.signalAlert(ctx, alertSignal{Key: uptimeKey(r.ID), Resolve: true, Gone: true})
		dropped = true
	}
	if dropped {
		c.kickUptime()
	}
}
