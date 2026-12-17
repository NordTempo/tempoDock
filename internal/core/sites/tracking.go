package sites

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/NordTempo/tempoDock/internal/analytics"
	"github.com/NordTempo/tempoDock/internal/analytics/ingest"
	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/datapanel"
	"github.com/NordTempo/tempoDock/internal/egress"
	"github.com/NordTempo/tempoDock/internal/httpkit"
	"github.com/NordTempo/tempoDock/internal/version"
)

const (
	trackingActive = 24 * time.Hour

	stoppedPerDay = 10

	siteCheckEvery = time.Minute

	siteCheckFresh = 10 * time.Minute

	siteChecksKept = 64

	siteCheckHosts = 5

	siteCheckTimeout = 5 * time.Second

	siteCheckBody = 512 << 10
)

type checks struct {
	scheme string
	mu     sync.Mutex
	byID   map[int64]apitypes.SiteCheck
	guard  egress.Guard
	client *http.Client

	assets chan struct{}
}

func newChecks(allow []netip.Prefix) *checks {
	s := &checks{scheme: "https", byID: map[int64]apitypes.SiteCheck{}, assets: make(chan struct{}, siteAssetsAtOnce)}
	s.guard.What, s.guard.Private, s.guard.Allow = "tracking checks", true, allow
	s.client = &http.Client{
		Timeout:       siteCheckTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			DialContext:         (&net.Dialer{Timeout: siteCheckTimeout, Control: s.guard.Control}).DialContext,
			TLSHandshakeTimeout: siteCheckTimeout,
			DisableKeepAlives:   true,
		},
	}
	return s
}

// AllowLoopback lets tracking checks and replay assets fetch this
// server's own addresses, which they never may in production. For tests
// whose sites listen on 127.0.0.1.
func (s *Service) AllowLoopback(allow bool) { s.checks.guard.AllowLoopback(allow) }

func (s *checks) get(site int64) (apitypes.SiteCheck, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ch, ok := s.byID[site]
	return ch, ok
}

func (s *checks) put(site int64, ch apitypes.SiteCheck) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.byID[site] = ch
	for len(s.byID) > siteChecksKept {
		var oldest int64
		var at time.Time
		for id, c := range s.byID {
			if oldest == 0 || c.At.Before(at) {
				oldest, at = id, c.At
			}
		}
		delete(s.byID, oldest)
	}
}

// Tracking says whether a site's tracking script works. Two store
// queries; no request leaves the server.
func (s *Service) Tracking(ctx context.Context, site Site) (apitypes.SiteTracking, error) {
	siteID := site.Row.ID
	out := apitypes.SiteTracking{State: apitypes.TrackingUnknown}
	if ch, ok := s.checks.get(siteID); ok {
		out.Check = &ch
	}
	cl := s.d.Host.Client()
	if cl == nil {
		out.StoreError = AnalyticsOff
		return out, nil
	}
	t := now()
	live, err := cl.Live(ctx, analytics.LiveQuery{Site: siteID, Since: t.Add(-trackingActive).UnixMilli()})
	if err != nil {
		return trackingStoreError(out, err)
	}
	if len(live.Recent) > 0 {
		last := time.UnixMilli(live.Recent[0].Time)
		out.State, out.LastEventAt = apitypes.TrackingActive, &last
		return out, nil
	}
	days, err := cl.Series(ctx, analytics.SeriesQuery{Site: siteID, From: t.AddDate(0, 0, -30).UnixMilli(), To: t.UnixMilli(), Bucket: analytics.Bucket("day")})
	if err != nil {
		return trackingStoreError(out, err)
	}
	var week, month int64
	weekFrom := t.Add(-trackingActive).AddDate(0, 0, -7).UnixMilli()
	for _, d := range days {
		month += d.Pageviews
		if d.T >= weekFrom {
			week += d.Pageviews
		}
		if d.Pageviews > 0 {
			last := time.UnixMilli(d.T)
			out.LastEventAt = &last
		}
	}
	switch {
	case week >= 7*stoppedPerDay:
		out.State = apitypes.TrackingStopped
	case month > 0:
		out.State = apitypes.TrackingQuiet
	default:
		out.State = apitypes.TrackingWaiting
	}
	if out.Check != nil {
		if problem := checkProblem(*out.Check); problem != "" {
			out.State = problem
		}
	}
	out.CheckDue = out.Check == nil || now().Sub(out.Check.At) > siteCheckFresh
	return out, nil
}

func trackingStoreError(out apitypes.SiteTracking, err error) (apitypes.SiteTracking, error) {
	st, err := StoreAnswer(apitypes.SiteStats{}, err)
	if err != nil {
		return out, err
	}
	out.StoreError = st.StoreError
	return out, nil
}

func checkProblem(ch apitypes.SiteCheck) apitypes.TrackingState {
	var first apitypes.TrackingState
	for _, h := range ch.Hosts {
		passed := len(h.Steps) > 0
		for _, st := range h.Steps {
			if st.Result != apitypes.CheckOK {
				passed = false
			}
			if st.Result == apitypes.CheckFail && first == "" {
				first = st.Problem
			}
		}
		if passed {
			return ""
		}
	}
	return first
}

// CheckTracking checks a site's pages now (at most once a minute per
// site; a newer check is returned as is) and returns the site's tracking
// with it. It reads public pages, as any visitor could.
func (s *Service) CheckTracking(ctx context.Context, site Site) (apitypes.SiteTracking, error) {
	if ch, ok := s.checks.get(site.Row.ID); !ok || now().Sub(ch.At) >= siteCheckEvery {
		names, err := s.hostnames(ctx, site)
		if err != nil {
			return apitypes.SiteTracking{}, err
		}
		s.checks.put(site.Row.ID, s.checkSite(ctx, names))
	}
	return s.Tracking(ctx, site)
}

// hostnames are the site's hostnames in its own environment.
func (s *Service) hostnames(ctx context.Context, site Site) ([]string, error) {
	hosts, err := s.d.Store.ListSiteHostnames(ctx, []int64{site.Row.ID})
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(hosts))
	for _, h := range hosts {
		if h.EnvironmentID == site.Row.EnvironmentID {
			names = append(names, h.Hostname)
		}
	}
	return names, nil
}

func (s *Service) checkSite(ctx context.Context, hosts []string) apitypes.SiteCheck {
	out := apitypes.SiteCheck{At: now(), Hosts: make([]apitypes.SiteCheckHost, min(len(hosts), siteCheckHosts))}
	var g errgroup.Group
	for i := range out.Hosts {
		out.Hosts[i] = apitypes.SiteCheckHost{Hostname: hosts[i], Steps: []apitypes.SiteCheckStep{
			{Result: apitypes.CheckFail, Text: "the check failed on a bug in Dock; try again, and report it if it stays"},
		}}
		s.d.GoGroup(&g, "checking a site's hostname", func() error {
			out.Hosts[i] = s.checkSiteHost(ctx, hosts[i], hosts)
			return nil
		})
	}
	_ = g.Wait()
	return out
}

var (
	scriptTagRe = regexp.MustCompile(`(?is)<script\b([^>]*)>`)
	srcRe       = regexp.MustCompile(`(?is)(?:^|\s)src\s*=\s*["']?([^"'\s>]+)`)
	nonceRe     = regexp.MustCompile(`(?is)(?:^|\s)nonce\s*=\s*["']?([^"'\s>]+)`)
)

func (s *Service) checkSiteHost(ctx context.Context, host string, siteHosts []string) apitypes.SiteCheckHost {
	out := apitypes.SiteCheckHost{Hostname: host}
	step := func(r apitypes.CheckResult, problem apitypes.TrackingState, fix, format string, args ...any) {
		out.Steps = append(out.Steps, apitypes.SiteCheckStep{Result: r, Problem: problem, Text: fmt.Sprintf(format, args...), Fix: fix})
	}
	page := s.checks.scheme + "://" + host + "/"
	resp, err := s.fetch(ctx, page, true)
	if err == nil && resp.status/100 == 3 {
		to, _ := url.Parse(resp.header.Get("Location"))
		next, bare := "", ""
		if to != nil {
			u := resolveRef(page, to)
			next, bare = strings.ToLower(u.Host), strings.ToLower(u.Hostname())
		}
		switch {
		case next == "" || next == host || bare == host:
			if to != nil {
				resp, err = s.fetch(ctx, resolveRef(page, to).String(), true)
			}
		case slices.Contains(siteHosts, next) || slices.Contains(siteHosts, bare):
			step(apitypes.CheckOK, "", "", "redirects to %s, checked on its own", next)
			return out
		default:
			step(apitypes.CheckFail, apitypes.TrackingWrongHost, "",
				"redirects to %s, which isn't a domain of this site's service: visitors land there and count for its service's site, if it has one", next)
			return out
		}
	}
	if err != nil {
		step(apitypes.CheckSkip, "", "", "can't reach %s from this server: %s", host, err)
		return out
	}
	if resp.status/100 != 2 {
		step(apitypes.CheckSkip, "", "", "the page answers %d, so it can't be read", resp.status)
		return out
	}
	step(apitypes.CheckOK, "", "", "the page answers %d", resp.status)

	found, nonce := false, ""
	for _, m := range scriptTagRe.FindAllSubmatch(resp.body, -1) {
		sm := srcRe.FindSubmatch(m[1])
		if sm == nil || !strings.Contains(string(sm[1]), ingest.ScriptPath) {
			continue
		}
		src := string(sm[1])
		if n := nonceRe.FindSubmatch(m[1]); n != nil {
			nonce = string(n[1])
		}
		found = true
		if u, err := url.Parse(src); err == nil && u.Host != "" && !strings.EqualFold(u.Hostname(), host) {
			step(apitypes.CheckFail, apitypes.TrackingWrongHost, `<script src="`+ingest.ScriptPath+`" defer></script>`,
				"the script tag loads it from %s; use the relative address so each hostname serves its own", u.Hostname())
		} else if strings.Contains(string(m[1]), "data-dock-auto") {
			step(apitypes.CheckOK, "", "", "Dock adds the script tag to the page")
		} else {
			step(apitypes.CheckOK, "", "", "the page has the script tag")
		}
		break
	}
	if !found {
		step(apitypes.CheckFail, apitypes.TrackingNoScript, `<script src="`+ingest.ScriptPath+`" defer></script>`,
			"no Dock script tag in the page's HTML. Dock adds it to a page with a <head> unless the site's auto_script is off, the page is marked no-transform or its Content-Security-Policy blocks the script, or the server's Caddy isn't Dock's (an update installs it); otherwise add it to the page's <head> (an app that adds it from JavaScript shows active once events arrive)")
	}
	if csp := resp.header.Get("Content-Security-Policy"); csp != "" {
		switch d, strict := cspBlocks(csp, nonce); {
		case d == "":
		case strict:
			step(apitypes.CheckFail, apitypes.TrackingBlocked, "give the script tag the page's nonce (nonce=\"...\"), or take 'strict-dynamic' out of "+d,
				"the page's Content-Security-Policy has 'strict-dynamic' in %s, which lets in only script tags with its nonce or hash", d)
		default:
			step(apitypes.CheckFail, apitypes.TrackingBlocked, "add 'self' to "+d,
				"the page's Content-Security-Policy leaves 'self' out of %s, so the browser blocks the script", d)
		}
	}

	resp, err = s.fetch(ctx, s.checks.scheme+"://"+host+ingest.ScriptPath, false)
	switch {
	case err != nil:
		step(apitypes.CheckSkip, "", "", "can't fetch %s: %s", ingest.ScriptPath, err)
	case resp.header.Get(ingest.ScriptHeader) == "":
		step(apitypes.CheckFail, apitypes.TrackingWrongHost, "",
			"%s on %s isn't Dock's script (%d): the domain isn't routed to Dock yet, a proxy in front doesn't pass /_dock/a/, or the server's routes missed analytics, which `dock analytics enable` for its service applies again", ingest.ScriptPath, host, resp.status)
	default:
		step(apitypes.CheckOK, "", "", "%s is Dock's script", ingest.ScriptPath)
	}
	return out
}

func resolveRef(base string, ref *url.URL) *url.URL {
	b, _ := url.Parse(base)
	return b.ResolveReference(ref)
}

type sitePage struct {
	status int
	header http.Header
	body   []byte
}

func (s *Service) fetch(ctx context.Context, target string, read bool) (sitePage, error) {
	ctx, cancel := context.WithTimeout(ctx, siteCheckTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return sitePage{}, err
	}
	req.Header.Set("User-Agent", "dock-tracking-check/"+version.Version)
	req.Header.Set("Accept", "text/html,*/*")
	resp, err := s.checks.client.Do(req)
	if err != nil {
		if ne, ok := errors.AsType[net.Error](err); ok && ne.Timeout() {
			return sitePage{}, fmt.Errorf("no answer within %s", siteCheckTimeout)
		}
		return sitePage{}, errors.New(s.errorLine(err))
	}
	defer func() { _ = resp.Body.Close() }()
	out := sitePage{status: resp.StatusCode, header: resp.Header}
	if read {
		out.body, _ = io.ReadAll(io.LimitReader(resp.Body, siteCheckBody))
	}
	return out, nil
}

func cspBlocks(csp, nonce string) (directive string, strict bool) {
	dirs := map[string][]string{}
	for part := range strings.SplitSeq(csp, ";") {
		f := strings.Fields(strings.TrimSpace(part))
		if len(f) > 0 {
			dirs[strings.ToLower(f[0])] = f[1:]
		}
	}

	allows := func(vals []string, nonce string, script bool) (ok, byStrict bool) {
		host, strict := false, false
		for _, v := range vals {
			switch strings.ToLower(v) {
			case "'self'", "*", "https:":
				host = true
			case "'strict-dynamic'":
				strict = script
			}
			if nonce != "" && v == "'nonce-"+nonce+"'" {
				return true, false
			}
		}
		return host && !strict, strict
	}

	for _, c := range []struct {
		dirs   []string
		script bool
	}{{[]string{"script-src-elem", "script-src", "default-src"}, true}, {[]string{"connect-src", "default-src"}, false}} {
		for _, name := range c.dirs {
			if vals, ok := dirs[name]; ok {
				n := ""
				if c.script {
					n = nonce
				}
				if ok, byStrict := allows(vals, n, c.script); !ok {
					return name, byStrict
				}
				break
			}
		}
	}
	return "", false
}

// errorLine is err as one line a user can act on: the guard's refusal,
// an error Dock wrote, or what went wrong on the network.
func (s *Service) errorLine(err error) string {
	if r, ok := errors.AsType[egress.Refused](err); ok {
		return string(r)
	}
	if datapanel.CodeOf(err) != apitypes.CodeInternal {
		return err.Error()
	}
	if text := httpkit.NetErrorText(err, 0); text != "" {
		return text
	}
	s.d.Log.Error("summarized as an internal error", "err", err)
	return "internal error; see the daemon log"
}
