package status

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/alerts"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Maintenance is the maintenance windows scheduled or in progress, held
// in memory so the minute tick looks at them with one time comparison
// and muting costs a map lookup. While a window is in progress, what
// its components are built from is muted: alerts about those services
// and checks are recorded but sent to no channel, and their uptime
// probes never count as down. Its zero value holds no windows; Load
// reads them.
type Maintenance struct {
	mu      sync.Mutex
	windows []window

	next time.Time

	services, checks map[int64]int64
}

type window struct {
	id               int64
	state            apitypes.IncidentState
	start, end       time.Time
	services, checks []int64
}

// Load reads the windows scheduled or in progress from st, replacing
// those held.
func (m *Maintenance) Load(ctx context.Context, st *store.Store) error {
	rows, err := st.ListMaintenanceWindows(ctx)
	if err != nil {
		return err
	}
	var windows []window
	for _, r := range rows {
		if n := len(windows); n == 0 || windows[n-1].id != r.ID {
			end := r.StartsAt
			if r.EndsAt != nil {
				end = *r.EndsAt
			}
			windows = append(windows, window{id: r.ID, state: apitypes.IncidentState(r.State), start: r.StartsAt, end: end})
		}
		w := &windows[len(windows)-1]
		if r.ServiceID != nil {
			w.services = append(w.services, *r.ServiceID)
		}
		if r.CheckID != nil {
			w.checks = append(w.checks, *r.CheckID)
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.windows, m.next = windows, time.Time{}
	m.services, m.checks = map[int64]int64{}, map[int64]int64{}
	for _, w := range windows {
		at := w.start
		if w.state == apitypes.MaintenanceInProgress {
			at = w.end
			for _, id := range w.services {
				m.services[id] = w.id
			}
			for _, id := range w.checks {
				m.checks[id] = w.id
			}
		}
		if m.next.IsZero() || at.Before(m.next) {
			m.next = at
		}
	}
	return nil
}

// MutedBy is the window in progress that mutes alert signal s, 0 for
// none.
func (m *Maintenance) MutedBy(s alerts.Signal) int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.services) == 0 && len(m.checks) == 0 {
		return 0
	}
	if id, ok := m.services[s.ServiceID]; ok && s.ServiceID != 0 {
		return id
	}
	if s.Kind == apitypes.AlertUptimeDown {
		var check int64
		if _, err := fmt.Sscanf(s.Key, "uptime:%d", &check); err == nil {
			return m.checks[check]
		}
	}
	return 0
}

// Muted says whether a window in progress mutes an uptime check, by
// itself or by its service.
func (m *Maintenance) Muted(check, service int64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.services) == 0 && len(m.checks) == 0 {
		return false
	}
	_, byCheck := m.checks[check]
	_, byService := m.services[service]
	return byCheck || byService
}

// Due are the windows to start and to complete at now; false when no
// window's boundary has come, so there is nothing to do.
func (m *Maintenance) Due(now time.Time) (start, end []int64, due bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.next.IsZero() || now.Before(m.next) {
		return nil, nil, false
	}
	for _, w := range m.windows {
		switch {
		case w.state == apitypes.MaintenanceScheduled && !now.Before(w.start):
			start = append(start, w.id)
		case w.state == apitypes.MaintenanceInProgress && !now.Before(w.end):
			end = append(end, w.id)
		}
	}
	return start, end, true
}

// Running says whether a window is in progress.
func (m *Maintenance) Running() func(window int64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	running := map[int64]bool{}
	for _, w := range m.windows {
		if w.state == apitypes.MaintenanceInProgress {
			running[w.id] = true
		}
	}
	return func(window int64) bool { return running[window] }
}

// Idle says whether no window is scheduled or in progress.
func (m *Maintenance) Idle() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.windows) == 0 && m.next.IsZero()
}
