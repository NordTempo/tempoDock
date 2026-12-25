// Package status is Dock's public status pages (ADR 0073) as they are
// read: each component's status, worked out from memory (its checks'
// states, its services' open crash loop and unhealthy alerts, whether
// their environment is asleep) and from its open incidents; its day bars
// over the last 90 days, from the checks' rows in uptime_stats and their
// confirmed downs; and what a published page, its incidents, history and
// feed show anyone.
//
// Core authorizes; a Service never sees an Actor. Core builds one
// Service with New. What a Service needs from the rest of Dock it asks
// through Deps.Host.
package status

import (
	"cmp"
	"context"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/uptime"
	"github.com/NordTempo/tempoDock/internal/sorted"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Deps is what a Service needs from the rest of Dock.
type Deps struct {
	Store *store.Store
	Host  Host
	// Uptime has the checks' states and where their statistics start.
	Uptime *uptime.Service
}

// Host is the part of core a Service calls back into.
type Host interface {
	// Asleep says whether an environment sleeps.
	Asleep(envID int64) bool
	// Health is what a service's open alerts make its components read:
	// a partial outage for a crash loop, degraded while unhealthy, else
	// "".
	Health(serviceID int64) apitypes.ComponentStatus
}

// Service reads status pages.
type Service struct{ d Deps }

// New is a Service on d.
func New(d Deps) *Service { return &Service{d: d} }

// Component is a page component's status worked out: its sources as
// the reader may see them, its uptime over the days shown and its day
// bars.
type Component struct {
	Row     store.StatusComponent
	Status  apitypes.ComponentStatus
	Sources []apitypes.StatusSource
	Uptime  *float64
	Days    []apitypes.StatusDay
}

// Since is the first day a page shows at at, as a Unix time.
func Since(at time.Time) int64 {
	today := at.Unix() - at.Unix()%uptime.Day
	return today - (apitypes.StatusDays-1)*uptime.Day
}

// Compute works out p's components at at, with incs (Incidents since
// Since(at)) applied. see says whether the reader sees a project's
// environment, whose sources are hidden otherwise; nil sees them all.
func (s *Service) Compute(ctx context.Context, p store.StatusPage, see func(projectID, envID int64) bool, at time.Time, incs []Incident) ([]Component, error) {
	comps, err := s.d.Store.ListStatusComponents(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	srcs, err := s.d.Store.ListStatusPageSources(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	since := Since(at)
	dayRows, err := s.d.Store.StatusPageDays(ctx, store.StatusPageDaysParams{PageID: p.ID, Since: since,
		DayFrom: s.d.Uptime.DayFrom(at), MinuteFrom: s.d.Uptime.MinuteFrom(at)})
	if err != nil {
		return nil, err
	}
	// Days are coloured and their percentages worked out from the checks'
	// confirmed downs (ADR 0073, day colours), not from probe counts:
	// blips never count, and days from before blips were held back
	// recolour at once.
	outages, err := s.d.Store.StatusPageOutages(ctx, store.StatusPageOutagesParams{PageID: p.ID, Since: new(time.Unix(since, 0))})
	if err != nil {
		return nil, err
	}
	type sums struct{ up, total int64 }
	days := map[int64]map[int64]sums{}
	for _, r := range dayRows {
		if r.Day < since {
			continue
		}
		if days[r.ComponentID] == nil {
			days[r.ComponentID] = map[int64]sums{}
		}
		d := days[r.ComponentID][r.Day]
		days[r.ComponentID][r.Day] = sums{d.up + r.Up, d.total + r.Total}
	}
	bySrc := map[int64][]store.ListStatusPageSourcesRow{}
	var order []int64
	for _, s := range srcs {
		if _, ok := bySrc[s.SourceID]; !ok {
			order = append(order, s.SourceID)
		}
		bySrc[s.SourceID] = append(bySrc[s.SourceID], s)
	}
	out := make([]Component, len(comps))
	index := make(map[int64]int, len(comps))
	for i, comp := range comps {
		out[i] = Component{Row: comp, Sources: []apitypes.StatusSource{}}
		index[comp.ID] = i
	}

	type tally struct {
		checks, down    int
		seen            map[int64]bool
		worst           apitypes.ComponentStatus
		asleep, sources int
	}
	tallies := make([]tally, len(comps))
	for _, id := range order {
		rows := bySrc[id]
		r := rows[0]
		i, ok := index[r.ComponentID]
		if !ok || r.OrgID != p.OrgID {
			continue
		}
		src := apitypes.StatusSource{}
		if r.SourceCheck != nil {
			src.Check = *r.SourceCheck
		} else {
			src.Service = r.Project + "/" + r.Environment + "/" + r.Service
		}
		t := &tallies[i]
		gone := r.ArchivedAt != nil || r.ProjectArchivedAt != nil || r.Preview
		asleep := !gone && s.d.Host.Asleep(r.EnvironmentID)
		switch {
		case r.ArchivedAt != nil || r.ProjectArchivedAt != nil:
			src.Problem = "archived"
		case r.Preview:
			src.Problem = "a preview"
		case asleep:
			src.Problem = "asleep"
		}
		for _, row := range rows {
			if row.CheckID != 0 {
				src.Checks++
			}
		}

		if see != nil && r.ProjectID != 0 && !see(r.ProjectID, r.EnvironmentID) {
			src = apitypes.StatusSource{Hidden: true, Checks: src.Checks, Problem: src.Problem}
		}
		out[i].Sources = append(out[i].Sources, src)
		if gone {
			continue
		}
		t.sources++
		if asleep {
			t.asleep++
			continue
		}
		if t.seen == nil {
			t.seen = map[int64]bool{}
		}
		for _, row := range rows {
			if row.CheckID == 0 || t.seen[row.CheckID] {
				continue
			}
			t.seen[row.CheckID] = true
			t.checks++
			if state, _ := s.d.Uptime.Status(row.CheckID); state == apitypes.UptimeDown {
				t.down++
			}
		}
		if r.SourceCheck == nil {
			t.worst = Worse(t.worst, s.d.Host.Health(r.ServiceID))
		}
	}
	dates := make([]string, apitypes.StatusDays)
	for d := range dates {
		dates[d] = time.Unix(since+int64(d)*uptime.Day, 0).UTC().Format(time.DateOnly)
	}
	for i := range out {
		t := tallies[i]
		st := apitypes.StatusOperational
		switch {
		case !out[i].Row.Auto:
		case t.sources > 0 && t.asleep == t.sources:
			st = apitypes.StatusIdle
		case t.checks > 0 && t.down == t.checks:
			st = apitypes.StatusMajorOutage
		case t.down > 0:
			st = apitypes.StatusPartialOutage
		}
		if out[i].Row.Auto && st != apitypes.StatusIdle {
			st = Worse(st, t.worst)
		}
		out[i].Status = st
	}
	spans := map[int64][]downSpan{}
	for _, o := range outages {
		end := at
		if o.EndedAt != nil {
			end = *o.EndedAt
		}

		archived := false
		for _, arch := range []*time.Time{o.ArchivedAt, o.ProjectArchivedAt} {
			if arch != nil && arch.Before(end) {
				end, archived = *arch, true
			}
		}
		if archived && !o.StartedAt.Before(end) {
			continue
		}

		spans[o.ComponentID] = append(spans[o.ComponentID], downSpan{o.StartedAt.Unix(), max(end.Unix(), o.StartedAt.Unix()+1)})
	}
	for i := range out {
		id := out[i].Row.ID
		down := dayDowntime(spans[id], since, at.Unix())
		out[i].Days = make([]apitypes.StatusDay, apitypes.StatusDays)
		var shown, up int64
		for d := range apitypes.StatusDays {
			day := since + int64(d)*uptime.Day
			out[i].Days[d] = apitypes.StatusDay{Date: dates[d]}
			if days[id][day].total == 0 && down[d] == 0 {
				continue
			}
			length := min(at.Unix()-day, uptime.Day)
			if length <= 0 {
				continue
			}
			dn := min(down[d], length)
			shown, up = shown+length, up+length-dn
			out[i].Days[d].Uptime = percent(length-dn, length)
			if dn > 0 {
				out[i].Days[d].Outage, out[i].Days[d].DownMinutes = true, int(max(dn/60, 1))
			}
		}
		out[i].Uptime = percent(up, shown)
	}
	applyIncidents(out, incs, since, at)
	return out, nil
}

type downSpan struct{ start, end int64 }

func dayDowntime(spans []downSpan, since, now int64) []int64 {
	out := make([]int64, apitypes.StatusDays)
	if len(spans) == 0 {
		return out
	}
	sorted.By(spans, func(a, b downSpan) int { return cmp.Compare(a.start, b.start) })
	add := func(sp downSpan) {
		for t := max(sp.start, since); t < min(sp.end, now); {
			d := (t - since) / uptime.Day
			if d >= int64(len(out)) {
				return
			}
			next := min(since+(d+1)*uptime.Day, sp.end, now)
			out[d] += next - t
			t = next
		}
	}
	now++
	cur := spans[0]
	for _, sp := range spans[1:] {
		if sp.start <= cur.end {
			cur.end = max(cur.end, sp.end)
			continue
		}
		add(cur)
		cur = sp
	}
	add(cur)
	return out
}

var rank = map[apitypes.ComponentStatus]int{
	"": 0, apitypes.StatusOperational: 1, apitypes.StatusIdle: 1, apitypes.StatusMaintenance: 2, apitypes.StatusDegraded: 3,
	apitypes.StatusPartialOutage: 4, apitypes.StatusMajorOutage: 5,
}

// Worse is the worse of two statuses.
func Worse(a, b apitypes.ComponentStatus) apitypes.ComponentStatus {
	if rank[b] > rank[a] {
		return b
	}
	return a
}

// PageStatus is a page's status: its worst component's, idle ones aside.
func PageStatus(comps []Component) apitypes.ComponentStatus {
	st := apitypes.StatusOperational
	for _, c := range comps {
		if c.Status != apitypes.StatusIdle {
			st = Worse(st, c.Status)
		}
	}
	return st
}

func percent(up, total int64) *float64 {
	if total <= 0 {
		return nil
	}
	return new(100 * float64(up) / float64(total))
}
