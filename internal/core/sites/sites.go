// Package sites reads a site's Dock Analytics (ADR 0037): its dashboard
// and breakdowns, pages and custom events, errors and Web Vitals, how
// each release of its service changed them (ADR 0119), its users,
// places, bots, sessions, replays, goals and funnels, and the servers
// that answered it, and whether its tracking script works. It also
// fetches the images and fonts its replays show, and holds what a site's settings mean: their
// defaults, how a site's own go over them, their limits and the privacy
// they add up to.
//
// Core authorizes; a Service never sees an Actor. Core loads the site the
// caller may read and hands it over as a Site; the Service asks the
// analytics store and the database and answers in apitypes. What it
// needs from the rest of Dock it asks through Deps.Host.
package sites

import (
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"slices"
	"strconv"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/NordTempo/tempoDock/internal/analytics"
	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/datapanel"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Site is a site core loaded for a caller allowed to read it: its row and
// its environment.
type Site struct {
	Row store.Site
	Env store.Environment
}

// Host is what a Service needs from the rest of Dock.
type Host interface {
	// Client is the analytics store's client, nil while analytics is off.
	Client() *analytics.Client
	// ServerLabel is how a server is named to a caller: by name to a
	// platform operator, as the control plane or another server to others.
	ServerLabel(name string, operator bool) string
	// PublicIPs are a server's public addresses, where the map places it.
	PublicIPs(srv store.Server) []string
}

// Deps is what New needs.
type Deps struct {
	Store *store.Store
	Log   *slog.Logger
	Host  Host
	// TrafficKept is how long the proxy's hourly traffic counts are kept;
	// the dashboard estimates missed visitors only within it.
	TrafficKept time.Duration
	// GoGroup starts fn in g, a panic in it being the error g returns.
	GoGroup func(g *errgroup.Group, what string, fn func() error)
	// AllowPrivate are the private ranges tracking checks and replay
	// assets may fetch from besides public addresses.
	AllowPrivate []netip.Prefix
}

// Service answers a site's analytics.
type Service struct {
	d      Deps
	checks *checks

	mu      sync.Mutex
	located map[string]analytics.Located
}

// New returns a Service.
func New(d Deps) *Service { return &Service{d: d, checks: newChecks(d.AllowPrivate)} }

// AnalyticsOff is what a view says while analytics is off.
const AnalyticsOff = "analytics is off; it starts when a hostname collects"

// StoreStatus reads a store request's error as a view shows it: online
// with no message, or offline with what to tell the user. A request the
// store refused is CodeValidation; anything else unexpected comes back.
func StoreStatus(err error) (online bool, msg string, _ error) {
	var se *analytics.StoreError
	switch {
	case err == nil:
		return true, "", nil
	case errors.As(err, &se) && se.Status == 400:
		return false, "", invalid("%s", se.Message)
	case errors.Is(err, analytics.ErrBusy):
		return false, analytics.ErrBusy.Error(), nil
	case errors.Is(err, analytics.ErrOffline), datapanel.CodeOf(err) == apitypes.CodeServerOffline:
		return false, "the analytics server is offline or starting; events wait on each server until it is back", nil
	}
	return false, "", err
}

// ReleaseLabels names releases by ID, "web r1". IDs that are 0 or no
// longer known are left out.
func (s *Service) ReleaseLabels(ctx context.Context, ids []int64) map[int64]string {
	out := map[int64]string{}
	ids = slices.DeleteFunc(slices.Clone(ids), func(id int64) bool { return id == 0 })
	if len(ids) == 0 {
		return out
	}
	slices.Sort(ids)
	names, err := s.d.Store.ReleaseNames(ctx, slices.Compact(ids))
	if err != nil {
		return out
	}
	for _, n := range names {
		out[n.ID] = n.Name + " r" + strconv.FormatInt(n.Number, 10)
	}
	return out
}

func invalid(format string, args ...any) error {
	return datapanel.Errorf(apitypes.CodeValidation, format, args...)
}

func offline(format string, args ...any) error {
	return datapanel.Errorf(apitypes.CodeServerOffline, format, args...)
}

func notFound(format string, args ...any) error {
	return datapanel.Errorf(apitypes.CodeNotFound, format, args...)
}

func conflict(format string, args ...any) error {
	return datapanel.Errorf(apitypes.CodeConflict, format, args...)
}

func now() time.Time { return time.Now().UTC() }
