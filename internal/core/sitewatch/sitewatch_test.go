package sitewatch

import (
	"maps"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
)

func TestErrorRate(t *testing.T) {
	var r errorRate
	const m = 1_000_000
	for i := range int64(55) {
		r.add(m-5-i, m, 2) // two a minute for the hour before
	}
	r.add(m, m, 40)
	r.add(m-90, m, 500) // a backlog from before the hour: not counted
	recent, usual := r.recent(m)
	if recent != 40 || usual != 10 || spike(recent, usual) {
		t.Errorf("recent %d, usual %d", recent, usual)
	}
	r.add(m-1, m, 20)
	if recent, usual := r.recent(m); !spike(recent, usual) {
		t.Errorf("60 against 10 usually isn't a spike")
	}
}

// An hour is judged once, a little after it ended, and not while the
// servers settle after a change.
func TestTrafficDue(t *testing.T) {
	check := time.Date(2026, 3, 2, 14, 10, 0, 0, time.UTC)
	var s Service
	s.ServersChanged(check.Add(-time.Hour))
	if _, ok := s.trafficDue(check); ok {
		t.Error("judged an hour while the servers settled")
	}
	s.alerts.checkedHour = 0
	s.ServersChanged(check.Add(-trafficQuiet))
	if hour, ok := s.trafficDue(check.Add(-time.Minute)); ok {
		t.Errorf("judged %v before it was due", hour)
	}
	if hour, ok := s.trafficDue(check); !ok || !hour.Equal(check.Add(-70*time.Minute)) {
		t.Errorf("due = %v, %v", hour, ok)
	}
	if _, ok := s.trafficDue(check.Add(time.Minute)); ok {
		t.Error("judged the same hour twice")
	}
}

func TestJudgeTraffic(t *testing.T) {
	week := func(site, now, usual int64) []analytics.TrafficRow {
		rows := []analytics.TrafficRow{{Site: site, DaysAgo: 0, Pageviews: now}}
		for d := 1; d <= trafficDays; d++ {
			rows = append(rows, analytics.TrafficRow{Site: site, DaysAgo: d, Pageviews: usual})
		}
		return rows
	}
	var rows []analytics.TrafficRow
	rows = append(rows, week(1, 10, 100)...) // dropped
	rows = append(rows, week(2, 90, 100)...) // usual
	rows = append(rows, week(3, 40, 100)...) // between: no verdict
	rows = append(rows, week(4, 0, 20)...)   // too few to judge
	got := judgeTraffic(rows, []int64{5})    // 5 has an open alert and no traffic at all
	want := map[int64]trafficVerdict{
		1: {drop: true, now: 10, usual: 100},
		2: {now: 90, usual: 100},
		4: {usual: 20},
		5: {},
	}
	if !maps.Equal(got, want) {
		t.Errorf("verdicts = %v, want %v", got, want)
	}
}
