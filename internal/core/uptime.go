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
	// uptimeOrgMaxChecks caps an organization's checks, and
	// uptimeOrgProbes and uptimeMaxProbes the probes running at once per
	// organization and in all (uptimeState.inFlight).
	uptimeOrgMaxChecks    = 50
	uptimeOrgProbes       = 2
	uptimeMaxProbes       = 8
	uptimeMinInterval     = 30 * time.Second
	uptimeMaxInterval     = time.Hour
	uptimeDefaultInterval = time.Minute
	uptimeDefaultTimeout  = 10 * time.Second
	uptimeMaxTimeout      = 30 * time.Second
	// A check's failures in a row before it is down (failures), and how
	// soon it is probed again after one (retry_s), by default and at most.
	uptimeDefaultFailures = 3
	uptimeMaxFailures     = 10
	uptimeDefaultRetry    = 20 * time.Second
	uptimeMinRetry        = 10 * time.Second
	uptimeMaxRetry        = time.Minute
	// uptimeIncidents is how many of a check's alerts its results show,
	// uptimeHistory how many of its blips and probe problems.
	uptimeIncidents = 5
	uptimeHistory   = 10
	// uptimeEventMerge: a blip or probe problem that starts within this of
	// the end of the check's last one of its kind is counted into it, so
	// a flapping site adds a few rows an hour, not one a minute.
	uptimeEventMerge = 10 * time.Minute
	// uptimeKeepEvents is how long blips and probe problems are kept;
	// downs are kept as long as status pages show (uptimeKeepDay).
	uptimeKeepEvents = 7 * 24 * time.Hour
	// Results: minute rows are kept a day and summed into 30-minute
	// buckets for the strip, hour rows 30 days.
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

// uptimeState is the scheduler's kick and the checks' state in memory.
type uptimeState struct {
	// kick asks the scheduler to reload its checks.
	kick chan struct{}
	// inFlight and orgInFlight count the probes running, in all and per
	// organization (entries go at zero). A probe that would pass
	// uptimeMaxProbes or uptimeOrgProbes is skipped that round, never
	// queued: one organization's checks against a site that hangs can't
	// hold up anyone else's.
	inFlight    int
	orgInFlight map[int64]int
	// second is how long a second of a check's interval lasts: a second
	// but in tests (Options.UptimeSecond).
	second time.Duration
	// wake asks the scheduler to take retries, without a reload.
	wake chan struct{}

	mu sync.Mutex
	// checks holds each scheduled check's state, by check ID; entries
	// go when the check does (the scheduler's reload).
	checks map[int64]*checkState
	// retries are when checks that just failed are probed again, for the
	// scheduler to take (wake).
	retries map[int64]time.Time
	// rolledTo is the end of the last hour rolled into hour rows (unix
	// seconds), 0 before the first statistics tick.
	rolledTo int64
	// dayRolledTo is the first day not rolled into day rows yet, 0 before
	// the first hour is rolled.
	dayRolledTo int64
}

// checkState is what the probes of one check said.
type checkState struct {
	// running: a probe of the check hasn't finished.
	running bool
	// protected: the check is of a domain behind a password or a Dock
	// login, so the control plane probes it (uptimeEntry.access), as of
	// the last reload.
	protected bool
	// failures counts the failed probes in a row; held and heldLatency
	// are those of them on the interval (not retries), held back from
	// the statistics until the run ends.
	failures    int64
	held        int64
	heldLatency int64
	// since is when the current run of failures began, failedOn and
	// lastErr the server and error of its latest failure.
	since             time.Time
	failedOn, lastErr string
	state             apitypes.UptimeState
	last              *apitypes.UptimeProbe
	// blip and problem are the check's last blip and probe problem
	// recorded, for uptimeEventMerge.
	blip, problem lastEvent
	// downs are the starts and ends of downs not written yet, in order:
	// a write that failed is tried again (flushDowns) with its own time.
	downs []downWrite
	// flushing: a flushDowns of the check is writing, alone.
	flushing bool
	// gen counts the runs a sleep ended (resolveUptimeAlerts); probeGen
	// is gen when the running probe started: a probe from before a sleep
	// says nothing about the run after it.
	gen, probeGen int
}

// downWrite is a down's start (open, at its first failure) or end (at
// the success that ended it) to write.
type downWrite struct {
	open        bool
	at          time.Time
	err, server string
}

// lastEvent is a recorded uptime event: its row and when it ended.
type lastEvent struct {
	id  int64
	end time.Time
}

// uptimeStep is what one probe did to a check (checkState.step).
type uptimeStep int

const (
	// stepUp: it answered, and was not down.
	stepUp uptimeStep = iota
	// stepBlip: it answered after failures that never made it down.
	stepBlip
	// stepRecovered: it answered after being down.
	stepRecovered
	// stepFailing: it failed, not often enough to be down: retry soon.
	stepFailing
	// stepDown: it failed for the failures-th time in a row: down now.
	stepDown
	// stepStillDown: it failed while down.
	stepStillDown
)

// step moves a check's state by one probe: up or not, on the interval
// (regular) or a retry, at at, with failures failed probes in a row
// making it down. held is the failed probes on the interval held back
// that the step releases (stepBlip: as up, stepDown: as down), run the
// failures of the run a blip ended.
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

// newUptimeState is the state of a Core without checks loaded yet.
func newUptimeState() uptimeState {
	return uptimeState{kick: make(chan struct{}, 1), wake: make(chan struct{}, 1), orgInFlight: map[int64]int{}, second: time.Second, checks: map[int64]*checkState{}}
}

// kickUptime has the scheduler reload its checks: one was added,
// changed or removed, or a service archived.
func (c *Core) kickUptime() {
	select {
	case c.uptime.kick <- struct{}{}:
	default:
	}
}

// uptimeKey is the alert key of a check.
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

// insertUptimeChecks adds checks to a service within its and its
// organization's caps, audits each and kicks the scheduler. With skip a
// check past a cap is left out; without, it is refused.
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
		return // not deployed yet: its first release adds them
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

// parseExpectStatus turns "200", "2xx" or "3xx" ("" is 200) into
// node.ProbeRequest's ExpectStatus.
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

// expectStatusString is parseExpectStatus's inverse.
func expectStatusString(v int64) string {
	if v == node.ExpectClass2xx || v == node.ExpectClass3xx {
		return strconv.FormatInt(v, 10) + "xx"
	}
	return strconv.FormatInt(v, 10)
}

// uptimeSettings is a check's settings as stored (ID aside).
type uptimeSettings = store.UpdateUptimeCheckParams

// defaultUptimeSettings are a new check's settings by default.
func defaultUptimeSettings() uptimeSettings {
	return uptimeSettings{
		ExpectStatus: 200, IntervalS: int64(uptimeDefaultInterval / time.Second), TimeoutMs: uptimeDefaultTimeout.Milliseconds(),
		Failures: uptimeDefaultFailures, RetryS: int64(uptimeDefaultRetry / time.Second), Confirm: true,
	}
}

// createParams is a new check's row with settings s; the caller sets
// whose it is, its URL and who adds it.
func createParams(s uptimeSettings) store.CreateUptimeCheckParams {
	return store.CreateUptimeCheckParams{ExpectStatus: s.ExpectStatus, IntervalS: s.IntervalS, TimeoutMs: s.TimeoutMs,
		Failures: s.Failures, RetryS: s.RetryS, SlowMs: s.SlowMs, Confirm: s.Confirm}
}

// newUptimeSettings is a new check's settings from req, defaults for what
// it leaves out, validated (validCheck) with an interval of at least
// floor.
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

// applyUptimeSettings sets what req gives of when a check is down.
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

// validCheck refuses settings out of range: an interval of floor to an
// hour, a timeout of 1 to 30 seconds and shorter than it, 1 to 10
// failures before down, a retry after 10 to 60 seconds and a slow
// threshold below the timeout.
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

// checkSummary is a check's settings in words, for the audit log.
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

// seconds says a whole number of seconds in words: "30 seconds".
func seconds(d time.Duration) string { return strconv.Itoa(int(d/time.Second)) + " seconds" }

// parseCheckURL validates a check's URL and returns it parsed and
// normalized (lower-case host, no port or fragment, path at least "/"): http or
// https, no credentials, no port other than the scheme's.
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
		u.Host = "[" + u.Host + "]" // an IPv6 address stays bracketed
	}
	if u.Path == "" {
		u.Path = "/"
	}
	return u, nil
}

// checkURL validates a service check's URL and returns it normalized
// (parseCheckURL), with a host that is one of the service's verified
// domains.
func checkURL(raw string, ss svcScope, domains []store.Domain) (string, error) {
	u, err := parseCheckURL(raw)
	if err != nil {
		return "", err
	}
	host := u.Hostname()
	if i := slices.IndexFunc(domains, func(d store.Domain) bool { return d.Hostname == host }); i >= 0 && domains[i].VerifiedAt == nil {
		// Its DNS may point anywhere until it is proven the service's.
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

// updateCheck changes check id by req (checkUpdate, an interval of at
// least floor) in one transaction, read and write, so two changes at
// once never undo each other. mine says whether the row is the caller's;
// missing is the error when it isn't, or is gone. It returns the row as
// it was, the settings and whether they changed.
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

// ofService reports whether r is one of ss's checks.
func ofService(r store.UptimeCheck, ss svcScope) bool {
	return r.ServiceID != nil && *r.ServiceID == ss.svc.ID
}

// settingsOf is a check's settings as stored.
func uptimeSettingsOf(r store.UptimeCheck) uptimeSettings {
	return uptimeSettings{ID: r.ID, IntervalS: r.IntervalS, ExpectStatus: r.ExpectStatus, TimeoutMs: r.TimeoutMs,
		Failures: r.Failures, RetryS: r.RetryS, SlowMs: r.SlowMs, Confirm: r.Confirm}
}

// checkUpdate is row's settings with req's changes, validated
// (validCheck).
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

// uptimeCheck is one of a service's checks with its results.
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

// uptimeChecks is ListUptimeChecks after its permission check.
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

// checkHistory is what checkResults reads checks' results from.
type checkHistory struct {
	totals    []store.UptimeTotalsRow
	series    []store.UptimeSeriesRow
	incidents []store.ListUptimeIncidentsRow
	events    []store.UptimeEvent
}

// checkResults puts checks together with their results: percentages
// from totals, the strip from series, and incidents and events, newest
// first. envServer is where their service runs, 0 for outside checks.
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

// toUptimeCheck is a check without its history: settings, state, last
// probe and the server that probes it.
// Servers are named for operators only (serverLabel).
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

// checkStatus is a check's state and last probe from memory. A check
// not probed since the daemon started is down while its alert is open.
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

// percent is up of total as a percentage, nil without probes.
func percent(up, total int64) *float64 {
	if total <= 0 {
		return nil
	}
	return ptr(100 * float64(up) / float64(total))
}

// seriesStart is the first 30-minute bucket of the strip ending at now.
func seriesStart(now time.Time) int64 {
	cur := now.Unix() - now.Unix()%uptimeBucket
	return cur - (uptimeKeepMinute/uptimeBucket-1)*uptimeBucket
}

// uptimeSeries lays a check's bucket rows out on the 48 buckets of the
// last day, oldest first.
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

// uptimeMinuteFrom is where minute rows take over from hour rows in
// percentages: the end of the last hour rolled up, or before the first
// rollup the oldest whole hour minute rows still cover.
func (c *Core) uptimeMinuteFrom(now time.Time) int64 {
	c.uptime.mu.Lock()
	defer c.uptime.mu.Unlock()
	if c.uptime.rolledTo > 0 {
		return c.uptime.rolledTo
	}
	from := now.Unix() - uptimeKeepMinute
	return from - from%uptimeHour + uptimeHour
}

// uptimeDayFrom is where hour rows take over from day rows in status
// pages' history: the first day not rolled into day rows, or before the
// first rollup the first day hour rows still cover whole.
func (c *Core) uptimeDayFrom(now time.Time) int64 {
	c.uptime.mu.Lock()
	defer c.uptime.mu.Unlock()
	if c.uptime.dayRolledTo > 0 {
		return c.uptime.dayRolledTo
	}
	return firstWholeDay(now)
}

// firstWholeDay is the first UTC day whose hour rows are all still kept.
func firstWholeDay(now time.Time) int64 {
	oldest := now.Unix() - uptimeKeepHour
	return oldest - oldest%uptimeDay + uptimeDay
}

// serviceUptimes sums up a project's checks per service for the
// overview: one query.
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

// recordProbe stores one probe's result, moves the check's state
// (checkState.step) and raises or resolves its alert. regular says the
// probe was on the check's interval, not a retry: only those count in
// the statistics, a failed one once its run ends. over, when set, says
// res is a second server's passing repeat of a probe that failed: the
// run ends as a probe problem instead of a blip. A change of state, a
// blip or a probe problem is published as an uptime event. It reports
// whether the check should be probed again soon (it failed but isn't
// down yet).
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
		// Removed while it was probed.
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
		// Down, or unknown after a restart while a down was open.
		st.downs = append(st.downs, downWrite{at: at})
	}
	u.mu.Unlock()
	c.flushDowns(ctx, chk.ID)

	if step != stepFailing { // a failing probe is held (step)
		var up, total, latency int64
		if regular && !muted { // a muted probe isn't counted; held ones are
			total, latency = 1, res.Latency.Milliseconds()
			if res.Up {
				up = 1
			}
		}
		total, latency = total+held, latency+heldLatency
		if step == stepBlip {
			up += held // a blip's failures count as up
		}
		c.addUptimeProbes(ctx, chk.ID, up, total, latency)
	}
	key := uptimeKey(chk.ID)
	history := false
	switch step {
	case stepUp, stepBlip, stepRecovered:
		// Through the alert engine, like every alert: its channels get the
		// opening and the resolution.
		c.signalAlert(ctx, alertSignal{Key: key, Resolve: true})
		switch {
		case over != nil:
			if run == 0 {
				since = at // the one failure was the one repeated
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
		// Raise the alert, then look again: an archive (the check gone,
		// loadUptime) or a sleep (gen, resolveUptimeAlerts) since the
		// state was read ended this run's down and alert, perhaps before
		// the down or the alert above went in: end them too. One that
		// comes after this look ends them itself.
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

// runEnded reports whether the run of failures a probe recorded in (gen,
// checkState.gen when it did) was ended since: the check is gone, or a
// sleep reset it.
func (c *Core) runEnded(checkID int64, gen int) bool {
	c.uptime.mu.Lock()
	defer c.uptime.mu.Unlock()
	st := c.uptime.checks[checkID]
	return st == nil || st.gen != gen
}

// flushDowns writes a check's pending down starts and ends
// (checkState.downs) in order, and stops at the first that fails: the
// next probe tries it again, with the time it had, before anything
// after it. Every probe calls it; with nothing pending it is a map
// lookup. One call writes a check's queue at a time: another finds it
// busy and leaves what it queued to that one, so no write is made twice.
func (c *Core) flushDowns(ctx context.Context, checkID int64) {
	u := &c.uptime
	u.mu.Lock()
	defer u.mu.Unlock()
	st := u.checks[checkID]
	if st == nil || st.flushing {
		return
	}
	st.flushing = true
	defer func() { st.flushing = false }() // under u.mu, as the loop ends
	for len(st.downs) > 0 {
		w := st.downs[0]
		u.mu.Unlock() // no store write under u.mu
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

// endUptimeDowns ends the open downs of checks at t: each answered
// again, or isn't probed any more (archived, asleep). It reports whether
// every write went through; failures are logged.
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

// addUptimeProbes adds probes to a check's row of the current minute:
// the minute a run of failures ended for those held back, which an
// hour's rollup can't have taken yet.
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

// checkState is a check's state in memory, "" when it is gone.
func (c *Core) checkState(id int64) apitypes.UptimeState {
	c.uptime.mu.Lock()
	defer c.uptime.mu.Unlock()
	if st := c.uptime.checks[id]; st != nil {
		return st.state
	}
	return ""
}

// noteUptimeEvent records a blip or probe problem of a check from since
// to end: counted into the check's last one of its kind when that ended
// within uptimeEventMerge, else a new row. Best effort.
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

// publishUptime sends a check's state, last probe and whether its
// history changed as an uptime event: to its service's watchers, or its
// organization's for an outside check. Everyone watching gets it, so
// servers go unnamed.
func (c *Core) publishUptime(chk store.ListUptimeScheduleRow, state apitypes.UptimeState, probe *apitypes.UptimeProbe, history bool) {
	shown := *probe
	shown.Server = c.serverLabel(shown.Server, false)
	ev := apitypes.Event{Type: apitypes.EventUptime, Uptime: &apitypes.UptimeUpdate{ID: chk.ID, State: state, LastProbe: &shown, History: history}}
	if chk.ServiceID == 0 {
		// An outside check: the organization's.
		c.bus.publish(busEvent{orgID: chk.OrgID, ev: ev})
		return
	}
	ss := svcScope{envScope{
		store.Project{ID: chk.ProjectID, OrgID: chk.OrgID, Name: chk.Project},
		store.Environment{ID: chk.EnvironmentID, Name: chk.Environment},
	}, store.Service{ID: chk.ServiceID, Name: chk.Service}}
	c.publish(ss, ev)
}

// uptimeDown is the alert for a check that failed its failures times
// in a row.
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
		// An outside check (no service): the organization's alert.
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

// sanitizeProbeError makes a node's probe error safe to store, show and
// send in alerts: at most maxProbeError bytes, without control
// characters. Nodes run code the control plane doesn't, so what they
// report is never trusted as is.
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

// maxProbeError caps a probe's error text.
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

// dropUptimeChecks removes a service's checks on host, a domain it no
// longer has (RemoveDomain): the hostname could become anyone's, and its
// DNS point anywhere. Their open alerts resolve. Best effort.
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
