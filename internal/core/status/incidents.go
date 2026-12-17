package status

import (
	"context"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/alerts"
	"github.com/NordTempo/tempoDock/internal/core/uptime"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Incident is an incident or maintenance window of a page, as pages
// show it. AlertProject is the project of the alert it was opened for,
// 0 for none or an org-wide one.
type Incident struct {
	Row store.StatusIncident

	Alert        *apitypes.IncidentAlert
	AlertProject int64
	Impacts      []Impact
	Updates      []store.StatusUpdate
}

// Impact is what an incident does to one component.
type Impact struct {
	Component int64
	Name      string
	Impact    apitypes.ComponentStatus
}

// Published says whether anyone may see the incident: it isn't a draft.
func (i Incident) Published() bool { return i.Row.State != string(apitypes.IncidentDraft) }

// Incidents are a page's incidents and maintenance windows open since
// since or later, with their impacts and updates.
func (s *Service) Incidents(ctx context.Context, pageID int64, since time.Time) ([]Incident, error) {
	rows, err := s.d.Store.ListStatusIncidents(ctx, store.ListStatusIncidentsParams{PageID: pageID, Since: &since})
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}
	impacts, err := s.d.Store.ListStatusImpacts(ctx, store.ListStatusImpactsParams{PageID: pageID, Since: &since})
	if err != nil {
		return nil, err
	}
	updates, err := s.d.Store.ListStatusUpdates(ctx, store.ListStatusUpdatesParams{PageID: pageID, Since: &since})
	if err != nil {
		return nil, err
	}
	out := make([]Incident, len(rows))
	index := make(map[int64]int, len(rows))
	for i, r := range rows {
		out[i] = Incident{Row: r.StatusIncident}
		if r.AlertKind != "" {
			out[i].Alert = &apitypes.IncidentAlert{Kind: apitypes.AlertKind(r.AlertKind), Title: r.AlertTitle}
			if r.AlertProjectID != nil {
				out[i].AlertProject = *r.AlertProjectID
			}
			if r.AlertService != "" {
				out[i].Alert.Service = r.AlertProject + "/" + r.AlertEnvironment + "/" + r.AlertService
			}
		}
		index[r.StatusIncident.ID] = i
	}
	for _, im := range impacts {
		if i, ok := index[im.IncidentID]; ok {
			out[i].Impacts = append(out[i].Impacts, Impact{im.ComponentID, im.Name, apitypes.ComponentStatus(im.Impact)})
		}
	}
	for _, u := range updates {
		if i, ok := index[u.IncidentID]; ok {
			out[i].Updates = append(out[i].Updates, u)
		}
	}
	return out, nil
}

// Incident is row with its impacts, updates and the alert it was opened
// for.
func (s *Service) Incident(ctx context.Context, row store.StatusIncident) (Incident, error) {
	out := Incident{Row: row}
	impacts, err := s.d.Store.ListIncidentImpacts(ctx, row.ID)
	if err != nil {
		return out, err
	}
	for _, im := range impacts {
		out.Impacts = append(out.Impacts, Impact{im.ComponentID, im.Name, apitypes.ComponentStatus(im.Impact)})
	}
	if out.Updates, err = s.d.Store.ListIncidentUpdates(ctx, row.ID); err != nil {
		return out, err
	}
	if row.AlertID != nil {
		switch a, err := s.d.Store.GetAlert(ctx, *row.AlertID); {
		case err == nil:
			out.Alert = &apitypes.IncidentAlert{Kind: apitypes.AlertKind(a.Kind), Title: a.Title}
			out.AlertProject = alerts.ProjectOf(a)
			if a.Service != "" {
				out.Alert.Service = a.Project + "/" + a.Environment + "/" + a.Service
			}
		case !store.IsNotFound(err):
			return out, err
		}
	}
	return out, nil
}

func applyIncidents(out []Component, incs []Incident, since int64, at time.Time) {
	index := make(map[int64]int, len(out))
	for i, cc := range out {
		index[cc.Row.ID] = i
	}
	var maint []Incident
	for _, inc := range incs {
		if inc.Row.Kind == string(apitypes.KindMaintenance) {
			maint = append(maint, inc)
			continue
		}
		if !inc.Published() {
			continue
		}
		open := inc.Row.ResolvedAt == nil
		end := at.Unix()
		if !open {
			end = inc.Row.ResolvedAt.Unix()
		}
		if end < since {
			continue
		}
		first := max(0, (inc.Row.StartsAt.Unix()-since)/uptime.Day)
		last := min(apitypes.StatusDays-1, (end-since)/uptime.Day)
		for _, im := range inc.Impacts {
			i, ok := index[im.Component]
			if !ok {
				continue
			}
			if open {
				out[i].Status = Worse(out[i].Status, im.Impact)
			}
			for d := first; d <= last; d++ {
				day := &out[i].Days[d]
				if rank[im.Impact] > rank[day.Impact] {
					day.Impact, day.Incident = im.Impact, inc.Row.Title
				}
			}
		}
	}

	for _, w := range maint {
		var end int64
		switch apitypes.IncidentState(w.Row.State) {
		case apitypes.MaintenanceInProgress:
			end = at.Unix()
		case apitypes.MaintenanceCompleted:
			end = w.Row.ResolvedAt.Unix()
		default:
			continue
		}
		if end < since {
			continue
		}
		first := max(0, (w.Row.StartsAt.Unix()-since)/uptime.Day)
		last := min(apitypes.StatusDays-1, (end-since)/uptime.Day)
		for _, im := range w.Impacts {
			i, ok := index[im.Component]
			if !ok {
				continue
			}
			if w.Row.State == string(apitypes.MaintenanceInProgress) {
				out[i].Status = apitypes.StatusMaintenance
			}
			for d := first; d <= last; d++ {
				out[i].Days[d].Maintenance = true
			}
		}
	}
}

// Impacts are ims as the API shows them.
func Impacts(ims []Impact) []apitypes.StatusImpact {
	out := make([]apitypes.StatusImpact, len(ims))
	for i, im := range ims {
		out[i] = apitypes.StatusImpact{Component: im.Name, Impact: im.Impact}
	}
	return out
}

// Public is inc as anyone sees it, its updates newest first.
func Public(inc Incident) apitypes.PublicIncident {
	r := inc.Row
	out := apitypes.PublicIncident{ID: r.PublicID, Title: r.Title, Kind: apitypes.IncidentKind(r.Kind), EndsAt: r.EndsAt, State: apitypes.IncidentState(r.State),
		Components: Impacts(inc.Impacts), StartedAt: r.StartsAt, ResolvedAt: r.ResolvedAt,
		Updates: make([]apitypes.PublicUpdate, len(inc.Updates))}
	for i, u := range inc.Updates {
		out.Updates[len(inc.Updates)-1-i] = apitypes.PublicUpdate{State: apitypes.IncidentState(u.State), Message: u.Body, At: u.At, Edited: u.EditedAt != nil}
	}
	return out
}
