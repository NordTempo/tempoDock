package sitewatch

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/datapanel"
)

// Live visitors (ADR 0037): only while someone watches a site. The store
// is the one source of a live view: the first watcher loads the site's
// visitors of the last LiveWindow and its latest events, and the view is
// loaded again whenever the forwarders pass the site's events (at most
// every Deps.RefreshEvery) and every liveRecount without them, so
// visitors who left drop out. Forwarded only notes which watched sites
// got events, decoding batches only while anyone watches any site. The
// last watcher leaving drops the site's state and its timer.

// LiveWindow is how far back a live view counts a visitor.
const LiveWindow = 5 * time.Minute

const liveRecount = 30 * time.Second

var errPanicked = errors.New("loading the live view panicked")

type liveSites struct {
	mu    sync.Mutex
	sites map[int64]*liveSite

	watched atomic.Int32
}

type liveSite struct {
	watchers int
	view     apitypes.SiteLive

	changed chan struct{}

	timer *time.Timer
	due   time.Time
	last  time.Time

	loading, dirty bool
}

// Watch starts following site's live view, loading it now if nobody
// watched it yet. Call leave when done; the last to leave stops it.
func (s *Service) Watch(ctx context.Context, site int64) (leave func(), err error) {
	l := &s.live
	leave = func() { s.unwatch(site) }
	l.mu.Lock()
	ls, ok := l.sites[site]
	if ok {
		ls.watchers++
		l.mu.Unlock()
		return leave, nil
	}
	l.mu.Unlock()

	cl := s.d.Host.Client()
	if cl == nil {
		return nil, datapanel.Errorf(apitypes.CodeServerOffline, "analytics is off; it starts when a hostname collects")
	}
	snap, err := cl.Live(ctx, analytics.LiveQuery{Site: site, Since: now().Add(-LiveWindow).UnixMilli()})
	if err != nil {
		return nil, datapanel.Errorf(apitypes.CodeServerOffline, "the analytics server is offline or busy; live visitors come back with it")
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	if l.sites == nil {
		l.sites = map[int64]*liveSite{}
	}
	if ls, ok := l.sites[site]; ok {
		ls.watchers++
		return leave, nil
	}
	t := now()
	ls = &liveSite{watchers: 1, view: toLiveView(snap), changed: make(chan struct{}), last: t, due: t.Add(s.d.RefreshEvery)}
	ls.timer = time.AfterFunc(s.d.RefreshEvery, func() {
		s.d.Safely("reloading a site's live view", func() { s.reload(site, ls) })
	})
	l.sites[site] = ls
	l.watched.Add(1)
	return leave, nil
}

// Watched says whether anyone watches any site.
func (s *Service) Watched() bool { return s.live.watched.Load() != 0 }

// Follow sends site's live view now, and again whenever it changes (new
// events, or visitors dropping out of the LiveWindow), until ctx ends or
// send fails. Call it between Watch and its leave.
func (s *Service) Follow(ctx context.Context, site int64, send func(...apitypes.SiteLive) error) error {
	var last apitypes.SiteLive
	first := true
	for {
		view, changed := s.view(site)
		if changed == nil {
			return nil
		}
		if first || view.Visitors != last.Visitors || len(view.Recent) != len(last.Recent) ||
			(len(view.Recent) > 0 && len(last.Recent) > 0 && view.Recent[0] != last.Recent[0]) {
			if err := send(view); err != nil {
				return err
			}
			first, last = false, view
		}
		select {
		case <-ctx.Done():
			return nil
		case <-changed:
		}
	}
}

func (s *Service) unwatch(site int64) {
	l := &s.live
	l.mu.Lock()
	defer l.mu.Unlock()
	ls, ok := l.sites[site]
	if !ok {
		return
	}
	if ls.watchers--; ls.watchers > 0 {
		return
	}
	ls.timer.Stop()
	delete(l.sites, site)
	l.watched.Add(-1)
}

func (s *Service) reload(site int64, ls *liveSite) {
	l := &s.live
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.sites[site] != ls || ls.loading || s.d.Ctx.Err() != nil {
		return
	}
	cl := s.d.Host.Client()
	if cl == nil {
		ls.arm(liveRecount)
		return
	}
	ls.loading, ls.dirty = true, false
	s.d.Go("loading a site's live view", func() {
		ctx, cancel := context.WithTimeout(s.d.Ctx, 10*time.Second)
		var view apitypes.SiteLive
		err := errPanicked
		s.d.Safely("loading a site's live view", func() {
			snap, lerr := cl.Live(ctx, analytics.LiveQuery{Site: site, Since: now().Add(-LiveWindow).UnixMilli()})
			if lerr != nil {
				err = lerr
				return
			}
			view, err = toLiveView(snap), nil
		})
		cancel()
		l.mu.Lock()
		defer l.mu.Unlock()
		ls.loading = false
		if l.sites[site] != ls {
			return
		}
		if err == nil {
			ls.view = view
			ls.notify()
		}
		ls.last = now()
		if ls.dirty {
			ls.arm(s.d.RefreshEvery)
		} else {
			ls.arm(liveRecount)
		}
	})
}

// arm sets the next load; the caller holds liveSites.mu.
func (ls *liveSite) arm(d time.Duration) {
	ls.due = now().Add(d)
	ls.timer.Reset(d)
}

func (ls *liveSite) notify() {
	close(ls.changed)
	ls.changed = make(chan struct{})
}

func (s *Service) observe(lines []byte) {
	l := &s.live
	if l.watched.Load() == 0 {
		return
	}
	var sites []int64
	for line := range bytes.SplitSeq(lines, []byte{'\n'}) {
		var e struct {
			Site int64 `json:"s"`
		}
		if len(line) == 0 || json.Unmarshal(line, &e) != nil || slices.Contains(sites, e.Site) {
			continue
		}
		sites = append(sites, e.Site)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, site := range sites {
		ls, ok := l.sites[site]
		switch {
		case !ok:
		case ls.loading:
			ls.dirty = true
		default:
			t := now()
			at := ls.last.Add(s.d.RefreshEvery)
			if at.Before(t) {
				at = t
			}
			if at.Before(ls.due) {
				ls.due = at
				ls.timer.Reset(at.Sub(t))
			}
		}
	}
}

func toLiveView(snap analytics.Live) apitypes.SiteLive {
	out := apitypes.SiteLive{Visitors: len(snap.Visitors), Recent: make([]apitypes.LiveVisit, 0, len(snap.Recent))}
	for _, e := range snap.Recent {
		out.Recent = append(out.Recent, apitypes.LiveVisit{
			At: time.UnixMilli(e.Time).UTC(), Kind: kindName(e.Kind), Path: e.Path, Name: e.Name, Hostname: e.Hostname,
			Referrer: e.Referrer, Country: e.Country, City: e.City, Browser: e.Browser, OS: e.OS, Device: e.Device,
		})
	}
	return out
}

func (s *Service) view(site int64) (apitypes.SiteLive, <-chan struct{}) {
	l := &s.live
	l.mu.Lock()
	defer l.mu.Unlock()
	ls, ok := l.sites[site]
	if !ok {
		return apitypes.SiteLive{Recent: []apitypes.LiveVisit{}}, nil
	}
	return ls.view, ls.changed
}

func kindName(k analytics.Kind) string {
	switch k {
	case analytics.KindEvent:
		return "event"
	case analytics.KindOutbound:
		return "outbound"
	default:
		return "pageview"
	}
}
