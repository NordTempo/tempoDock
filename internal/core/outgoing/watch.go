package outgoing

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/sorted"
	"github.com/NordTempo/tempoDock/internal/store"
)

const (
	refusedSeconds = 3 * fine
	refusedLeast   = 20
	refusedShare   = 20

	daySeconds = 24 * hourSeconds
	jumpLeast  = 1000
	jumpTimes  = 3

	drainGap = 2 * fine
)

// site is a host in an alert, "" for all of them together; says is its
// part of the message, given the host as readers see it.
type site struct {
	host   string
	amount int64
	says   func(name string) string
}

type trouble struct {
	alertKey
	sites []site
}

// watch looks for sites that began to refuse requests and for services
// that suddenly make many more, once per five minutes: looked is false
// for the minutes at in between. It finds none in the first hour after a
// start, whose counts may be of a longer time.
func (s *Service) watch(ctx context.Context, at int64) (found []trouble, looked bool, err error) {
	until := at + 60
	until -= until % fine
	if until == s.watched {
		return nil, false, nil
	}
	if hold := at + hourSeconds + fine; s.from == 0 || s.from > hold {
		s.from = hold
	}
	rows, err := s.d.Store.RecentOutgoing(ctx, store.RecentOutgoingParams{Lately: until - refusedSeconds, Since: until - hourSeconds, Until: until})
	if err != nil {
		return nil, false, err
	}
	for len(rows) > 0 {
		id := rows[0].ServiceID
		n := slices.IndexFunc(rows, func(r store.RecentOutgoingRow) bool { return r.ServiceID != id })
		if n < 0 {
			n = len(rows)
		}
		if max(s.from, s.late[id]) <= at {
			jumps, err := s.jumps(ctx, id, rows[:n], until)
			if err != nil {
				return nil, false, err
			}
			for _, t := range []trouble{
				{alertKey{id, apitypes.AlertOutgoingRefused}, refusals(rows[:n])},
				{alertKey{id, apitypes.AlertOutgoingJump}, jumps},
			} {
				if len(t.sites) > 0 {
					found = append(found, t)
				}
			}
		}
		rows = rows[n:]
	}
	s.watched = until
	return found, true, nil
}

// Drained notes that a server's counts were drained in the minute at. After
// more than ten minutes without (its link was down, or Dock) they are of a
// longer time than they are stored under, and raise no alert for an hour.
// Call it before their Add.
func (s *Service) Drained(server, at int64) (late bool) {
	last, ok := s.drained[server]
	s.drained[server] = at
	return !ok || at-last > drainGap
}

func refusals(rows []store.RecentOutgoingRow) []site {
	var out []site
	for _, r := range rows {
		if r.Host != "" && r.LatelyRefused >= refusedLeast && r.LatelyRefused*refusedShare >= r.Lately {
			out = append(out, site{r.Host, r.LatelyRefused, func(name string) string {
				return fmt.Sprintf("%s refused %s of %s requests", name, commas(r.LatelyRefused), commas(r.Lately))
			}})
		}
	}
	return mostFirst(out)
}

func jumpTo(host string, requests, usual int64) site {
	return site{host, requests, func(name string) string {
		line := commas(requests) + " requests"
		if name != "" {
			line += " to " + name
		}
		if usual == 0 {
			return line + " (none the week before)"
		}
		return line + " (at most " + commas(usual) + " an hour the week before)"
	}}
}

func mostFirst(sites []site) []site {
	sorted.By(sites, func(a, b site) int {
		return cmp.Or(cmp.Compare(b.amount, a.amount), cmp.Compare(a.host, b.host))
	})
	return sites
}

func (s *Service) jumps(ctx context.Context, service int64, rows []store.RecentOutgoingRow, until int64) ([]site, error) {
	var total int64
	for _, r := range rows {
		total += r.Requests
	}
	if total < jumpLeast {
		return nil, nil
	}
	u, err := s.usual(ctx, service, until)
	if err != nil || !u.known {
		return nil, err
	}
	var out []site
	for _, r := range rows {
		most, named := u.hosts[r.Host]
		if !named {
			most = u.hosts[""]
		}
		if r.Host != "" && jumped(r.Requests, most) {
			out = append(out, jumpTo(r.Host, r.Requests, most))
		}
	}
	if len(out) == 0 && jumped(total, u.total) {
		out = append(out, jumpTo("", total, u.total))
	}
	return mostFirst(out), nil
}

func jumped(requests, usual int64) bool {
	return requests >= jumpLeast && requests >= jumpTimes*usual
}

type usual struct {
	hour, total int64
	hosts       map[string]int64

	known bool
}

// usual is the busiest hour of the week that ended a day before until, of
// a service and of each host; not known for a service that has sent traces
// for less than two days.
func (s *Service) usual(ctx context.Context, service, until int64) (usual, error) {
	hour := until - until%hourSeconds
	if u, ok := s.usuals[service]; ok && u.hour == hour {
		return u, nil
	}
	u := usual{hour: hour, hosts: map[string]int64{}}
	traced, err := s.d.Store.GetOutgoingTraced(ctx, service)
	if err != nil && !store.IsNotFound(err) {
		return u, err
	}
	if err == nil && traced.Since <= hour-2*daySeconds {
		week := store.UsualOutgoingParams{ServiceID: service, Since: hour - 8*daySeconds, Until: hour - daySeconds}
		rows, err := s.d.Store.UsualOutgoing(ctx, week)
		if err != nil {
			return u, err
		}
		for _, r := range rows {
			u.hosts[r.Host] = r.Most
		}
		u.known = true
		if u.total, err = s.d.Store.UsualOutgoingTotal(ctx, store.UsualOutgoingTotalParams(week)); err != nil {
			return u, err
		}
	}
	s.usuals[service] = u
	return u, nil
}
