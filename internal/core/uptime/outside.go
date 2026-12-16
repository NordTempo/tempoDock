package uptime

import (
	"cmp"
	"context"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/httpkit"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Outside uptime checks (ADR 0055, 2026-11-28 amendment): an
// organization's checks of sites outside Dock, for status page
// components. They have no service and no domain to verify, so the
// guards are the prober's (public addresses on ports 80 and 443 only),
// an interval of at least a minute, the organization's cap of 50 checks
// and organization admins (core's). They share the scheduler, the
// history and uptime_down alerts (to the organization's channels) with
// service checks.

const outsideMinInterval = time.Minute

func outsideNotFound(id int64) error {
	return notFound("outside uptime check %d not found; `dock uptime list --outside` lists the organization's", id)
}

func outsideHost(host string) error {
	if ip, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
		if !httpkit.IsPublicAddr(ip) {
			return invalid("%s is not a public address; outside uptime checks probe public sites only", host)
		}
		return nil
	}
	if !strings.Contains(strings.TrimSuffix(host, "."), ".") {
		return invalid("%s is not a public hostname; outside uptime checks probe public sites only", host)
	}
	return nil
}

// AddOutside adds an outside check to org, made by by; OutsideCheck
// shows it.
func (s *Service) AddOutside(ctx context.Context, org int64, by string, req apitypes.AddUptimeCheckRequest) (store.UptimeCheck, error) {
	u, err := parseCheckURL(req.URL)
	if err != nil {
		return store.UptimeCheck{}, err
	}
	if err := outsideHost(u.Hostname()); err != nil {
		return store.UptimeCheck{}, err
	}
	set, err := newSettings(req, outsideMinInterval)
	if err != nil {
		return store.UptimeCheck{}, err
	}
	params := createParams(set)
	params.OrgID, params.Url, params.CreatedAt, params.CreatedBy = &org, u.String(), now(), by
	var row store.UptimeCheck
	err = s.d.Store.Tx(ctx, func(q *store.Queries) error {
		n, err := q.CountOrgUptimeChecks(ctx, org)
		if err != nil {
			return err
		}
		if n >= orgMaxChecks {
			return conflict("this organization has %d uptime checks already, the most it may have; remove one with `dock uptime remove`", orgMaxChecks)
		}
		existing, err := q.ListOutsideUptimeChecks(ctx, org)
		if err != nil {
			return err
		}
		if i := slices.IndexFunc(existing, func(r store.UptimeCheck) bool { return r.Url == params.Url }); i >= 0 {
			return conflict("outside uptime check %d probes %s already; components can share it", existing[i].ID, params.Url)
		}
		row, err = q.CreateUptimeCheck(ctx, params)
		return err
	})
	if err != nil {
		return store.UptimeCheck{}, err
	}
	s.Kick()
	return row, nil
}

// OutsideChecks are org's outside checks with their results and the
// status page components that show them.
func (s *Service) OutsideChecks(ctx context.Context, org int64, operator bool) ([]apitypes.UptimeCheck, error) {
	rows, err := s.d.Store.ListOutsideUptimeChecks(ctx, org)
	if err != nil || len(rows) == 0 {
		return []apitypes.UptimeCheck{}, err
	}
	n := time.Now()
	totals, err := s.d.Store.OutsideUptimeTotals(ctx, store.OutsideUptimeTotalsParams{
		OrgID: org, SinceDay: n.Unix() - KeepMinute, SinceWeek: n.Unix() - 7*24*3600, SinceMonth: n.Unix() - keepHour, MinuteFrom: s.MinuteFrom(n),
	})
	if err != nil {
		return nil, err
	}
	series, err := s.d.Store.OutsideUptimeSeries(ctx, store.OutsideUptimeSeriesParams{OrgID: org, Since: seriesStart(n)})
	if err != nil {
		return nil, err
	}
	incidents, err := s.d.Store.ListOutsideUptimeIncidents(ctx, store.ListOutsideUptimeIncidentsParams{OrgID: org, PerCheck: keptIncidents})
	if err != nil {
		return nil, err
	}
	events, err := s.d.Store.ListOutsideUptimeEvents(ctx, store.ListOutsideUptimeEventsParams{OrgID: org, PerCheck: keptHistory})
	if err != nil {
		return nil, err
	}
	uses, err := s.d.Store.ListOutsideUptimeUses(ctx, org)
	if err != nil {
		return nil, err
	}
	slices.SortFunc(uses, func(x, y store.ListOutsideUptimeUsesRow) int {
		return cmp.Or(cmp.Compare(x.Page, y.Page), cmp.Compare(x.Component, y.Component))
	})
	t := make([]store.UptimeTotalsRow, len(totals))
	for i, r := range totals {
		t[i] = store.UptimeTotalsRow(r)
	}
	ser := make([]store.UptimeSeriesRow, len(series))
	for i, r := range series {
		ser[i] = store.UptimeSeriesRow(r)
	}
	in := make([]store.ListUptimeIncidentsRow, len(incidents))
	for i, r := range incidents {
		in[i] = store.ListUptimeIncidentsRow(r)
	}
	out, err := s.results(ctx, rows, 0, operator, n, history{t, ser, in, events})
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i].UsedBy = []apitypes.UptimeCheckUse{}
		for _, u := range uses {
			if u.CheckID != nil && *u.CheckID == out[i].ID {
				out[i].UsedBy = append(out[i].UsedBy, apitypes.UptimeCheckUse{Page: u.Page, Component: u.Component})
			}
		}
	}
	return out, nil
}

// OutsideCheck is one of org's outside checks with its results.
func (s *Service) OutsideCheck(ctx context.Context, org int64, operator bool, id int64) (apitypes.UptimeCheck, error) {
	checks, err := s.OutsideChecks(ctx, org, operator)
	if err != nil {
		return apitypes.UptimeCheck{}, err
	}
	if i := slices.IndexFunc(checks, func(u apitypes.UptimeCheck) bool { return u.ID == id }); i >= 0 {
		return checks[i], nil
	}
	return apitypes.UptimeCheck{}, outsideNotFound(id)
}

// UpdateOutside changes one of org's outside checks in place, keeping
// its history. changed is false when the settings were already so.
func (s *Service) UpdateOutside(ctx context.Context, org, id int64, req apitypes.UpdateUptimeCheckRequest) (ch Change, changed bool, err error) {
	return s.update(ctx, id, req, outsideMinInterval,
		func(r store.UptimeCheck) bool { return r.OrgID != nil && *r.OrgID == org }, outsideNotFound(id))
}

// RemoveOutside removes one of org's outside checks, its history, its
// open alert and the status page components' sources that name it, and
// returns its URL and those components ("page/component").
func (s *Service) RemoveOutside(ctx context.Context, org, id int64) (url string, dropped []string, err error) {
	row, err := s.d.Store.GetUptimeCheck(ctx, id)
	if store.IsNotFound(err) || (err == nil && (row.OrgID == nil || *row.OrgID != org)) {
		return "", nil, outsideNotFound(id)
	}
	if err != nil {
		return "", nil, err
	}
	uses, err := s.d.Store.ListOutsideUptimeUses(ctx, org)
	if err != nil {
		return "", nil, err
	}
	for _, u := range uses {
		if u.CheckID != nil && *u.CheckID == id {
			dropped = append(dropped, u.Page+"/"+u.Component)
		}
	}

	if err := s.d.Store.DeleteUptimeCheck(ctx, id); err != nil {
		return "", nil, err
	}
	s.d.Alerts.ResolveNow(ctx, Key(id), time.Now())
	s.Kick()
	return row.Url, dropped, nil
}
