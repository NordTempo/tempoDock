package status

import (
	"context"
	"slices"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/datapanel"
	"github.com/NordTempo/tempoDock/internal/store"
)

const (
	historyMax = 500
	feedMax    = 50
)

func notFound() error { return datapanel.Errorf(apitypes.CodeNotFound, "no status page here") }

// PublicIncident is the published incident with public ID id of the
// published page with ID page, as anyone sees it, and the page's title.
// CodeNotFound for anything else.
func (s *Service) PublicIncident(ctx context.Context, page int64, id string) (apitypes.PublicIncident, string, error) {
	gone := notFound()
	row, err := s.d.Store.GetStatusIncident(ctx, id)
	switch {
	case store.IsNotFound(err):
		return apitypes.PublicIncident{}, "", gone
	case err != nil:
		return apitypes.PublicIncident{}, "", err
	case row.StatusPage.ID != page || !row.StatusPage.Published || row.StatusIncident.State == string(apitypes.IncidentDraft):
		return apitypes.PublicIncident{}, "", gone
	}
	inc, err := s.Incident(ctx, row.StatusIncident)
	if err != nil {
		return apitypes.PublicIncident{}, "", err
	}
	return Public(inc), row.StatusPage.Title, nil
}

// History is every published incident of the published page with ID
// page, newest first, up to historyMax.
func (s *Service) History(ctx context.Context, page int64) (apitypes.PublicStatusHistory, error) {
	p, err := s.published(ctx, page)
	if err != nil {
		return apitypes.PublicStatusHistory{}, err
	}
	rows, err := s.d.Store.ListStatusHistory(ctx, store.ListStatusHistoryParams{PageID: p.ID, Max: historyMax + 1})
	if err != nil {
		return apitypes.PublicStatusHistory{}, err
	}
	out := apitypes.PublicStatusHistory{Title: p.Title, More: len(rows) > historyMax}
	for _, r := range rows[:min(len(rows), historyMax)] {
		out.Incidents = append(out.Incidents, apitypes.PublicIncident{ID: r.PublicID, Title: r.Title,
			State: apitypes.IncidentState(r.State), StartedAt: r.StartsAt, ResolvedAt: r.ResolvedAt})
	}
	return out, nil
}

// Feed is the newest posted updates of the published page with ID
// page, for its Atom feed.
func (s *Service) Feed(ctx context.Context, page int64) (apitypes.PublicStatusFeed, error) {
	p, err := s.published(ctx, page)
	if err != nil {
		return apitypes.PublicStatusFeed{}, err
	}
	rows, err := s.d.Store.ListStatusFeed(ctx, store.ListStatusFeedParams{PageID: p.ID, Max: feedMax})
	if err != nil {
		return apitypes.PublicStatusFeed{}, err
	}
	out := apitypes.PublicStatusFeed{Title: p.Title, Updated: p.CreatedAt}
	for _, r := range rows {
		e := apitypes.PublicFeedEntry{Incident: r.PublicID, Title: r.Title, Update: r.ID,
			State: apitypes.IncidentState(r.State), Message: r.Body, At: r.At, Edited: r.EditedAt != nil}
		out.Entries = append(out.Entries, e)
		updated := r.At
		if r.EditedAt != nil {
			updated = *r.EditedAt
		}
		if updated.After(out.Updated) {
			out.Updated = updated
		}
	}
	return out, nil
}

func (s *Service) published(ctx context.Context, id int64) (store.StatusPage, error) {
	p, err := s.d.Store.GetStatusPageByID(ctx, id)
	if store.IsNotFound(err) || (err == nil && !p.Published) {
		return p, notFound()
	}
	return p, err
}

// PublicPage is what the published page with ID id shows anyone:
// public names, statuses and percentages, nothing else. CodeNotFound
// once it isn't published (any more). Anyone may ask; api.StatusPages
// caches the answer.
func (s *Service) PublicPage(ctx context.Context, id int64) (apitypes.PublicStatusPage, error) {
	p, err := s.published(ctx, id)
	if err != nil {
		return apitypes.PublicStatusPage{}, err
	}
	t := time.Now().UTC()
	incs, err := s.Incidents(ctx, p.ID, time.Unix(Since(t), 0))
	if err != nil {
		return apitypes.PublicStatusPage{}, err
	}
	comps, err := s.Compute(ctx, p, nil, t, incs)
	if err != nil {
		return apitypes.PublicStatusPage{}, err
	}
	out := apitypes.PublicStatusPage{Title: p.Title, Status: PageStatus(comps), ShowUptime: p.ShowUptime, GeneratedAt: t}
	recent := t.AddDate(0, 0, -apitypes.StatusRecentDays)
	for _, inc := range incs {
		maint := inc.Row.Kind == string(apitypes.KindMaintenance)
		switch {
		case !inc.Published() || inc.Row.State == string(apitypes.MaintenanceCancelled):
		case maint && inc.Row.ResolvedAt == nil:
			out.Maintenance = append(out.Maintenance, Public(inc))
		case inc.Row.ResolvedAt == nil:
			out.Open = append(out.Open, Public(inc))
		case inc.Row.ResolvedAt.After(recent):
			out.Recent = append(out.Recent, Public(inc))
		}
	}

	slices.Reverse(out.Maintenance)
	for _, cc := range comps {
		if n := len(out.Groups); n == 0 || out.Groups[n-1].Name != cc.Row.Grp {
			out.Groups = append(out.Groups, apitypes.PublicStatusGroup{Name: cc.Row.Grp})
		}
		pc := apitypes.PublicStatusComponent{Name: cc.Row.Name, Description: cc.Row.Description, Status: cc.Status, Days: cc.Days}
		if p.ShowUptime {
			pc.Uptime = cc.Uptime
		} else {
			pc.Days = make([]apitypes.StatusDay, len(cc.Days))
			for i, d := range cc.Days {

				pc.Days[i] = apitypes.StatusDay{Date: d.Date, Uptime: roundedDay(d.Uptime), Impact: d.Impact, Incident: d.Incident, Maintenance: d.Maintenance,
					Outage: d.Outage, DownMinutes: d.DownMinutes}
			}
		}
		g := &out.Groups[len(out.Groups)-1]
		g.Components = append(g.Components, pc)
	}
	return out, nil
}

func roundedDay(p *float64) *float64 {
	if p == nil {
		return nil
	}
	v := 99.0
	if *p >= 100 {
		v = 100
	}
	return &v
}
