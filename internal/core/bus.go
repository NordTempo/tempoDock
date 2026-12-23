package core

import (
	"cmp"
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/alerts"
)

type busEvent struct {
	orgID     int64
	projectID int64
	envID     int64
	serviceID int64

	serverStats bool
	noServers   bool
	ev          apitypes.Event

	alert *alerts.Signal

	secrets secretsView
	// adminsOnly limits the event to those who approve there (admins
	// before ADR 0080) and, when set, the token with ID requester (access
	// requests).
	adminsOnly bool
	requester  int64

	envKind uint8

	asker int64
}

type secretsView uint8

const (
	secretsNone secretsView = iota
	secretsRevealed
	secretsMasked
)

func (e busEvent) seenBy(a Actor) bool {
	switch {
	case !e.adminsOnly, e.requester != 0 && a.TokenID == e.requester:
		return true
	case e.asker != 0:
		return a.decider() && a.UserID == e.asker
	}
	return a.approves(e.projectID, e.envID, e.envKind)
}

// LiveEvent is an event as delivered to subscribers. Every subscriber that
// receives an event shares one LiveEvent, so its JSON is encoded once
// however many clients it is streamed to. It is one pointer, so a
// subscription's buffer of subscriptionBuffer events costs 2 KB, not 40.
type LiveEvent struct{ *liveEvent }

type liveEvent struct {
	apitypes.Event
	projectID int64
	serviceID int64

	signal *alerts.Signal

	barrier chan struct{}
	once    sync.Once
	json    []byte
	err     error
}

func newLiveEvent(ev apitypes.Event) LiveEvent {
	return LiveEvent{&liveEvent{Event: ev}}
}

// JSON returns the event encoded as JSON, encoding it on first use. The
// bytes are shared by every subscriber; don't modify them.
func (e LiveEvent) JSON() ([]byte, error) {
	e.once.Do(func() { e.json, e.err = json.Marshal(e.Event) })
	return e.json, e.err
}

type bus struct {
	mu   sync.RWMutex
	subs map[*subscription]struct{}

	names    map[int64]string
	envNames map[int64]string
	// statusGen counts events that may change what a status page says
	// (uptime, alert and sleep events) and the pages' own changes
	// (ADR 0073): a page rendered under an older count is stale.
	statusGen atomic.Int64
}

type subscription struct {
	ch     chan LiveEvent
	notify chan struct{}
	match  func(busEvent) bool

	reveal func(busEvent) bool
	lagged atomic.Bool
	bus    *bus
	once   sync.Once
}

const subscriptionBuffer = 256

func newBus() *bus {
	return &bus{subs: map[*subscription]struct{}{}, names: map[int64]string{}, envNames: map[int64]string{}}
}

func (b *bus) subscribe(match func(busEvent) bool) *subscription {
	return b.subscribeAs(nil, match)
}

func (s *subscription) reveals(e busEvent) bool {
	return s.reveal != nil && s.reveal(e)
}

func (b *bus) subscribeAs(reveal func(busEvent) bool, match func(busEvent) bool) *subscription {
	s := &subscription{ch: make(chan LiveEvent, subscriptionBuffer), match: match, reveal: reveal, bus: b}
	b.mu.Lock()
	b.subs[s] = struct{}{}
	b.mu.Unlock()
	return s
}

// notifyOn is a subscription that signals on its notify channel (one
// pending signal at most) instead of carrying events, for a loop that
// only needs to know that a matching event happened.
func (b *bus) notifyOn(match func(busEvent) bool) *subscription {
	s := &subscription{notify: make(chan struct{}, 1), match: match, bus: b}
	b.mu.Lock()
	b.subs[s] = struct{}{}
	b.mu.Unlock()
	return s
}

func (b *bus) publish(e busEvent) {
	if e.ev.Time.IsZero() {
		e.ev.Time = time.Now().UTC()
	}
	switch e.ev.Type {
	case apitypes.EventUptime, apitypes.EventAlert, apitypes.EventSleep:
		b.statusGen.Add(1)
	default:
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	e.ev = currentProjectEvent(e.ev, b.names[e.projectID])
	e.ev = currentEnvironmentEvent(e.ev, b.envNames[e.envID])
	live := newLiveEvent(e.ev)
	live.signal, live.projectID, live.serviceID = e.alert, e.projectID, e.serviceID
	for s := range b.subs {
		if e.secrets != secretsNone && (e.secrets == secretsRevealed) != s.reveals(e) || !s.match(e) {
			continue
		}
		if s.notify != nil {
			select {
			case s.notify <- struct{}{}:
			default:
			}
			continue
		}
		select {
		case s.ch <- live:
		default:
			s.lagged.Store(true)
		}
	}
}

func (s *subscription) takeLagged() bool { return s.lagged.Swap(false) }

func (s *subscription) drain(first LiveEvent) []LiveEvent {
	batch := make([]LiveEvent, 0, 1+len(s.ch))
	add := func(ev LiveEvent) {
		if s.takeLagged() {
			batch = append(batch, newLiveEvent(apitypes.Event{Type: apitypes.EventLagged, Time: now()}))
		}
		batch = append(batch, ev)
	}
	add(first)
	for range cap(s.ch) {
		select {
		case ev := <-s.ch:
			add(ev)
		default:
			return batch
		}
	}
	return batch
}

func (s *subscription) close() {
	s.once.Do(func() {
		s.bus.mu.Lock()
		delete(s.bus.subs, s)
		s.bus.mu.Unlock()
	})
}

func (b *bus) renameProject(id int64, name string) {
	b.mu.Lock()
	b.names[id] = name
	b.mu.Unlock()
}

func (b *bus) projectName(id int64, fallback string) string {
	b.mu.RLock()
	name := b.names[id]
	b.mu.RUnlock()
	if name != "" {
		return name
	}
	return fallback
}

func (b *bus) renameEnvironment(id int64, name string) {
	b.mu.Lock()
	b.envNames[id] = name
	b.mu.Unlock()
}

func (b *bus) environmentName(id int64, fallback string) string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return cmp.Or(b.envNames[id], fallback)
}

func (b *bus) renamedEnvironments() bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return len(b.envNames) > 0
}

func currentEnvironmentEvent(ev apitypes.Event, name string) apitypes.Event {
	if name == "" || name == ev.Environment {
		return ev
	}
	ev.Environment = name
	if ev.Release != nil {
		r := *ev.Release
		r.Environment = name
		ev.Release = &r
	}
	if ev.Domain != nil {
		d := *ev.Domain
		d.Environment = name
		ev.Domain = &d
	}
	if ev.Audit != nil {
		a := *ev.Audit
		a.Environment = name
		ev.Audit = &a
	}
	return ev
}

func currentProjectEvent(ev apitypes.Event, name string) apitypes.Event {
	if name == "" || name == ev.Project || ev.Alert != nil && ev.Alert.ResolvedAt != nil {
		return ev
	}
	ev.Project = name
	if ev.Release != nil {
		r := *ev.Release
		r.Project = name
		ev.Release = &r
	}
	if ev.Domain != nil {
		d := *ev.Domain
		d.Project = name
		ev.Domain = &d
	}
	if ev.Alert != nil {
		a := *ev.Alert
		a.Title = strings.Replace(a.Title, a.Project+"/", name+"/", 1)
		a.Project = name
		ev.Alert = &a
	}
	if ev.Audit != nil {
		a := *ev.Audit
		a.Project = name
		ev.Audit = &a
	}
	return ev
}
