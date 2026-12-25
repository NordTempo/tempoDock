package uptime

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/scope"
	"github.com/NordTempo/tempoDock/internal/httpkit"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Change is a check's settings changed by Update or UpdateOutside, for
// the audit log.
type Change struct {
	URL     string
	Summary string
}

// Add adds a check of a URL on one of t's verified domains, or under a
// path of another service's that goes to t, made by by;
// Added shows it.
func (s *Service) Add(ctx context.Context, t scope.Service, by string, req apitypes.AddUptimeCheckRequest) (store.UptimeCheck, error) {
	if t.Svc.ArchivedAt != nil {
		return store.UptimeCheck{}, invalid("service %s is archived; uptime checks are for live services", t)
	}
	set, err := newSettings(req, minInterval)
	if err != nil {
		return store.UptimeCheck{}, err
	}
	params := createParams(set)
	params.ServiceID, params.CreatedAt, params.CreatedBy = &t.Svc.ID, now(), by
	domains, err := s.d.Store.ListDomainsByService(ctx, t.Svc.ID)
	if err != nil {
		return store.UptimeCheck{}, err
	}
	paths, err := s.paths(ctx)
	if err != nil {
		return store.UptimeCheck{}, err
	}
	if params.Url, err = checkURL(req.URL, t, domains, paths); err != nil {
		return store.UptimeCheck{}, err
	}
	rows, err := s.insert(ctx, t, []store.CreateUptimeCheckParams{params})
	if err != nil {
		return store.UptimeCheck{}, err
	}
	return rows[0], nil
}

// Added shows a check of t that Add just made: no results yet.
func (s *Service) Added(ctx context.Context, t scope.Service, operator bool, row store.UptimeCheck) (apitypes.UptimeCheck, error) {
	servers, err := s.d.Store.ListServers(ctx)
	if err != nil {
		return apitypes.UptimeCheck{}, err
	}
	out := s.view(row, t.Env.ServerID, servers, operator)
	out.Series = series(nil, time.Now())
	return out, nil
}

func (s *Service) insert(ctx context.Context, t scope.Service, params []store.CreateUptimeCheckParams) ([]store.UptimeCheck, error) {
	if len(params) == 0 {
		return nil, nil
	}
	var rows []store.UptimeCheck
	err := s.d.Store.Tx(ctx, func(q *store.Queries) error {
		n, full, err := room(ctx, q, t)
		if err != nil {
			return err
		}
		if n == 0 {
			return full
		}
		for _, p := range params[:min(n, len(params))] {
			row, err := q.CreateUptimeCheck(ctx, p)
			if err != nil {
				return err
			}
			rows = append(rows, row)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.Kick()
	return rows, nil
}

func room(ctx context.Context, q *store.Queries, t scope.Service) (n int, full, err error) {
	existing, err := q.ListServiceUptimeChecks(ctx, t.Svc.ID)
	if err != nil {
		return 0, nil, err
	}
	if len(existing) >= MaxChecks {
		return 0, conflict("service %s is at its limit of %d uptime checks; remove one in its Settings", t, MaxChecks), nil
	}
	n, full, err = orgRoom(ctx, q, t.Project.OrgID)
	return min(n, MaxChecks-len(existing)), full, err
}

func orgRoom(ctx context.Context, q *store.Queries, org int64) (n int, full, err error) {
	rows, err := q.ListUptimeSchedule(ctx)
	if err != nil {
		return 0, nil, err
	}
	n = orgMaxChecks
	for _, r := range rows {
		if r.OrgID == org {
			n--
		}
	}
	if n <= 0 {
		return 0, conflict("this organization is at its limit of %d uptime checks; remove one in a service's Settings or on Status pages", orgMaxChecks), nil
	}
	return n, nil, nil
}

func uncheckedHosts(domains []store.Domain, existing []store.UptimeCheck) []string {
	checked := map[string]bool{}
	for _, r := range existing {
		if u, err := url.Parse(r.Url); err == nil {
			checked[u.Hostname()] = true
		}
	}
	hosts := []string{}
	for _, d := range domains {
		if d.VerifiedAt != nil && !d.Private && d.RedirectTo == "" && !strings.HasPrefix(d.Hostname, "*.") && !checked[d.Hostname] {
			hosts = append(hosts, d.Hostname)
		}
	}
	return hosts
}

func (s *Service) unchecked(ctx context.Context, t scope.Service) ([]string, error) {
	domains, err := s.d.Store.ListDomainsByService(ctx, t.Svc.ID)
	if err != nil {
		return nil, err
	}
	existing, err := s.d.Store.ListServiceUptimeChecks(ctx, t.Svc.ID)
	if err != nil {
		return nil, err
	}
	return uncheckedHosts(domains, existing), nil
}

func (s *Service) insertHosts(ctx context.Context, t scope.Service, hosts []string, by string) ([]store.UptimeCheck, error) {
	params := make([]store.CreateUptimeCheckParams, len(hosts))
	for i, host := range hosts {
		p := createParams(defaultSettings())
		p.ServiceID, p.Url, p.CreatedAt, p.CreatedBy, p.Auto = &t.Svc.ID, "https://"+host+"/", now(), by, true
		params[i] = p
	}
	return s.insert(ctx, t, params)
}

// Unchecked is t's verified domains without a check (those that don't
// redirect; a wildcard names no page to check, and no probe reaches a
// private address) and the limit that keeps
// them from getting one, if any.
func (s *Service) Unchecked(ctx context.Context, t scope.Service) (apitypes.UncheckedDomains, error) {
	hosts, err := s.unchecked(ctx, t)
	if err != nil {
		return apitypes.UncheckedDomains{}, err
	}
	_, full, err := room(ctx, s.d.Store.Queries, t)
	if err != nil {
		return apitypes.UncheckedDomains{}, err
	}
	out := apitypes.UncheckedDomains{Hostnames: hosts}
	if full != nil {
		out.Full = full.Error()
	}
	return out, nil
}

// CheckDomains adds an auto check (ADR 0059) for each of t's verified
// domains without a check, as many as fit, made by by, and returns the
// checks it added: GET https://<host>/ with the default settings.
// Unchecked says which are left. It fails when none fit.
func (s *Service) CheckDomains(ctx context.Context, t scope.Service, by string) ([]store.UptimeCheck, error) {
	if t.Svc.ArchivedAt != nil {
		return nil, invalid("service %s is archived; uptime checks are for live services", t)
	}
	hosts, err := s.unchecked(ctx, t)
	if err != nil {
		return nil, err
	}
	return s.insertHosts(ctx, t, hosts, by)
}

// AutoChecks adds Dock's own checks (ADR 0059) of a live service's
// verified domains (only host, unless empty) that have none, made by by,
// and returns those it added: call it when a domain is verified and when
// the service's first release goes live. A preview's domains are left out,
// as is one whose DNS names no public address, since a probe couldn't
// reach it (a LAN or tailnet install). Best effort: failures and a full
// organization are logged, and Unchecked says which domains have none.
func (s *Service) AutoChecks(ctx context.Context, t scope.Service, host, by string) []store.UptimeCheck {
	if t.Svc.ArchivedAt != nil || t.Svc.StoppedAt != nil {
		return nil
	}
	if _, err := s.d.Store.GetActiveRelease(ctx, t.Svc.ID); err != nil {
		return nil
	}
	rows, err := s.autoChecks(ctx, t, host, by)
	if err != nil {
		s.d.Log.Warn("uptime: add checks of domains", "service", t.String(), "err", err)
	}
	return rows
}

func (s *Service) autoChecks(ctx context.Context, t scope.Service, host, by string) ([]store.UptimeCheck, error) {
	if _, err := s.d.Store.GetPreviewByEnvironment(ctx, t.Env.ID); !store.IsNotFound(err) {
		return nil, err
	}
	hosts, err := s.unchecked(ctx, t)
	if err != nil {
		return nil, err
	}
	hosts = slices.DeleteFunc(hosts, func(h string) bool {
		if host != "" && h != host {
			return true
		}
		lctx, cancel := context.WithTimeout(ctx, lookupTimeout)
		defer cancel()
		addrs, err := s.d.Host.LookupIP(lctx, h)
		return err != nil || !slices.ContainsFunc(addrs, httpkit.IsPublicAddr)
	})
	return s.insertHosts(ctx, t, hosts, by)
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

type settings = store.UpdateUptimeCheckParams

func defaultSettings() settings {
	return settings{
		ExpectStatus: 200, IntervalS: int64(defaultInterval / time.Second), TimeoutMs: defaultTimeout.Milliseconds(),
		Failures: DefaultFailures, RetryS: int64(DefaultRetry / time.Second), Confirm: true,
	}
}

func createParams(s settings) store.CreateUptimeCheckParams {
	return store.CreateUptimeCheckParams{ExpectStatus: s.ExpectStatus, IntervalS: s.IntervalS, TimeoutMs: s.TimeoutMs,
		Failures: s.Failures, RetryS: s.RetryS, SlowMs: s.SlowMs, Confirm: s.Confirm}
}

func newSettings(req apitypes.AddUptimeCheckRequest, floor time.Duration) (settings, error) {
	s := defaultSettings()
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
	applySettings(&s, req.CheckSettings)
	return s, validCheck(s, floor)
}

func applySettings(s *settings, req apitypes.CheckSettings) {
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

func validCheck(s settings, floor time.Duration) error {
	interval, timeout := time.Duration(s.IntervalS)*time.Second, time.Duration(s.TimeoutMs)*time.Millisecond
	retry := time.Duration(s.RetryS) * time.Second
	switch {
	case interval < floor || interval > maxInterval:
		return invalid("the interval must be %d seconds to 1 hour, not %s", int(floor/time.Second), interval)
	case timeout < time.Second || timeout > maxTimeout:
		return invalid("the timeout must be 1 to 30 seconds, not %s", timeout)
	case timeout >= interval:
		return invalid("the timeout (%s) must be shorter than the interval (%s)", timeout, interval)
	case s.Failures < 1 || s.Failures > maxFailures:
		return invalid("failures before down must be 1 to %d, not %d", maxFailures, s.Failures)
	case retry < minRetry || retry > maxRetry:
		return invalid("the retry interval must be 10 to 60 seconds, not %s", retry)
	case s.SlowMs < 0 || s.SlowMs >= s.TimeoutMs:
		return invalid("slow must be 0 (slow answers count as up) or below the timeout (%s), not %d ms: an answer past the timeout fails anyway", timeout, s.SlowMs)
	}
	return nil
}

func checkSummary(s settings) string {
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

func checkURL(raw string, t scope.Service, domains []store.Domain, paths hostPaths) (string, error) {
	u, err := parseCheckURL(raw)
	if err != nil {
		return "", err
	}
	host := u.Hostname()
	if i := slices.IndexFunc(domains, func(d store.Domain) bool { return d.Hostname == host }); i >= 0 && domains[i].VerifiedAt == nil {

		return "", invalid("%s isn't verified yet; add its TXT record (`dock domain show %s`), then add the check", host, host)
	}
	if slices.ContainsFunc(domains, func(d store.Domain) bool { return d.Hostname == host }) {
		return u.String(), nil
	}
	p, onPath := paths.answering(u)
	if onPath && p.ServiceID == t.Svc.ID {
		if p.Down {
			return "", invalid("%s%s is down, as the service %s belongs to is archived", host, p.Path, host)
		}
		return u.String(), nil
	}
	names := paths.to(t.Svc.ID)
	for _, d := range domains {
		names = append(names, d.Hostname)
	}
	slices.Sort(names)
	switch {
	case len(names) == 0:
		return "", invalid("service %s has no domains; add one with `dock domain add` first", t)
	case paths.on(host, t.Svc.ID):
		return "", invalid("%s%s doesn't go to service %s; use a URL under one of %s", host, u.Path, t, strings.Join(names, ", "))
	}
	return "", invalid("%s is not a domain of service %s; use one of %s", host, t, strings.Join(names, ", "))
}

// Update changes one of t's checks in place, keeping its history. The
// scheduler reloads at once: a new interval starts from now. changed is
// false when the settings were already so.
func (s *Service) Update(ctx context.Context, t scope.Service, id int64, req apitypes.UpdateUptimeCheckRequest) (ch Change, changed bool, err error) {
	missing := notFound("uptime check %d not found on service %s; `dock uptime list` lists them", id, t)
	return s.update(ctx, id, req, minInterval, func(r store.UptimeCheck) bool { return ofService(r, t) }, missing)
}

func (s *Service) update(ctx context.Context, id int64, req apitypes.UpdateUptimeCheckRequest, floor time.Duration,
	mine func(store.UptimeCheck) bool, missing error) (Change, bool, error) {
	var row store.UptimeCheck
	var params settings
	changed := false
	err := s.d.Store.Tx(ctx, func(q *store.Queries) error {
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
		if changed = params != settingsOf(row); !changed {
			return nil
		}
		_, err = q.UpdateUptimeCheck(ctx, params)
		return err
	})
	if err != nil || !changed {
		return Change{}, false, err
	}
	s.Kick()
	return Change{URL: row.Url, Summary: checkSummary(params)}, true, nil
}

func ofService(r store.UptimeCheck, t scope.Service) bool {
	return r.ServiceID != nil && *r.ServiceID == t.Svc.ID
}

func settingsOf(r store.UptimeCheck) settings {
	return settings{ID: r.ID, IntervalS: r.IntervalS, ExpectStatus: r.ExpectStatus, TimeoutMs: r.TimeoutMs,
		Failures: r.Failures, RetryS: r.RetryS, SlowMs: r.SlowMs, Confirm: r.Confirm}
}

func checkUpdate(row store.UptimeCheck, req apitypes.UpdateUptimeCheckRequest, floor time.Duration) (settings, error) {
	s := settingsOf(row)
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
	applySettings(&s, req.CheckSettings)
	return s, validCheck(s, floor)
}

// Check is one of t's checks with its results.
func (s *Service) Check(ctx context.Context, t scope.Service, operator bool, id int64) (apitypes.UptimeCheck, error) {
	checks, err := s.Checks(ctx, t, operator)
	if err != nil {
		return apitypes.UptimeCheck{}, err
	}
	if i := slices.IndexFunc(checks, func(u apitypes.UptimeCheck) bool { return u.ID == id }); i >= 0 {
		return checks[i], nil
	}
	return apitypes.UptimeCheck{}, notFound("uptime check %d not found on service %s; `dock uptime list` lists them", id, t)
}

// Remove removes one of t's checks, its history and open alert, and
// returns its URL.
func (s *Service) Remove(ctx context.Context, t scope.Service, id int64) (string, error) {
	row, err := s.d.Store.GetUptimeCheck(ctx, id)
	if store.IsNotFound(err) || (err == nil && !ofService(row, t)) {
		return "", notFound("uptime check %d not found on service %s; `dock uptime list` lists them", id, t)
	}
	if err != nil {
		return "", err
	}
	if err := s.d.Store.DeleteUptimeCheck(ctx, id); err != nil {
		return "", err
	}
	s.d.Alerts.ResolveNow(ctx, Key(id), time.Now())
	s.Kick()
	return row.Url, nil
}

// DropHost removes a service's checks of host, a domain it no longer has.
func (s *Service) DropHost(ctx context.Context, serviceID int64, host string) {
	s.drop(ctx, serviceID, func(u *url.URL) bool { return u.Hostname() == host })
}

// DropPath removes a service's checks under a path of host that no longer
// goes to it, but those another of its paths there still takes. Call it
// once the path is gone, and not for the domain's own service.
func (s *Service) DropPath(ctx context.Context, serviceID int64, host, path string) {
	paths, err := s.paths(ctx)
	if err != nil {
		s.d.Log.Warn("uptime: drop checks of a removed path", "domain", host, "path", path, "err", err)
		return
	}
	s.drop(ctx, serviceID, func(u *url.URL) bool {
		p, ok := paths.answering(u)
		return u.Hostname() == host && node.PathTakes(path, u.Path) && (!ok || p.ServiceID != serviceID)
	})
}

func (s *Service) drop(ctx context.Context, serviceID int64, stray func(*url.URL) bool) {
	rows, err := s.d.Store.ListServiceUptimeChecks(ctx, serviceID)
	if err != nil {
		s.d.Log.Warn("uptime: drop checks of a removed domain", "service", serviceID, "err", err)
		return
	}
	dropped := false
	for _, r := range rows {
		if u, err := url.Parse(r.Url); err != nil || !stray(u) {
			continue
		}
		if err := s.d.Store.DeleteUptimeCheck(ctx, r.ID); err != nil {
			s.d.Log.Warn("uptime: drop checks of a removed domain", "check", r.ID, "err", err)
			continue
		}
		s.d.Alerts.ResolveNow(ctx, Key(r.ID), time.Now())
		dropped = true
	}
	if dropped {
		s.Kick()
	}
}
