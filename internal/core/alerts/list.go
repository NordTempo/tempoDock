package alerts

import (
	"encoding/json"
	"math"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/sorted"
	"github.com/NordTempo/tempoDock/internal/store"
)

// MaxList is the most alerts one page lists.
const MaxList = 500

// Visible returns the open alerts sees lets through, worst and newest
// first.
func (s *Service) Visible(sees func(store.Alert) bool) []apitypes.Alert {
	s.mu.Lock()
	out := make([]apitypes.Alert, 0, len(s.open))
	for _, r := range s.open {
		if sees(r) {
			out = append(out, ToAPI(r))
		}
	}
	s.mu.Unlock()
	Sort(out)
	return out
}

// Page reads rows newest first, before beforeID, until limit of them (at
// most MaxList) are seen or none are left: a page short of limit is the
// last, however many rows the actor may not see.
func Page(limit int, beforeID int64, sees func(store.Alert) bool, read func(before, n int64) ([]store.Alert, error)) ([]apitypes.Alert, error) {
	if limit <= 0 || limit > MaxList {
		limit = MaxList
	}
	if beforeID <= 0 {
		beforeID = math.MaxInt64
	}
	out := make([]apitypes.Alert, 0, limit)
	for len(out) < limit {
		rows, err := read(beforeID, int64(limit))
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			if sees(r) && len(out) < limit {
				out = append(out, ToAPI(r))
			}
		}
		if len(rows) < limit {
			break
		}
		beforeID = rows[len(rows)-1].ID
	}
	return out, nil
}

// Sort orders alerts worst and newest first.
func Sort(as []apitypes.Alert) {
	sorted.By(as, func(x, y apitypes.Alert) int {
		if d := SeverityRank(y.Severity) - SeverityRank(x.Severity); d != 0 {
			return d
		}
		return int(y.ID - x.ID)
	})
}

// SeverityRank orders severities: critical above the rest.
func SeverityRank(s apitypes.AlertSeverity) int {
	if s == apitypes.SeverityCritical {
		return 2
	}
	return 1
}

// ToAPI is an alert row as the API shows it.
func ToAPI(a store.Alert) apitypes.Alert {
	out := apitypes.Alert{
		ID: a.ID, Kind: apitypes.AlertKind(a.Kind), Severity: apitypes.AlertSeverity(a.Severity), Title: a.Title, Message: a.Message,
		Project: a.Project, Environment: a.Environment, Service: a.Service, Server: a.Server, Command: a.Command,
		OpenedAt: a.OpenedAt, UpdatedAt: a.UpdatedAt, ResolvedAt: a.ResolvedAt, Platform: a.OrgID == nil, Count: max(a.Count, 1),
		ClearedAt: a.ClearedAt,
	}
	if a.Target != "" {
		var t apitypes.AlertTarget
		if json.Unmarshal([]byte(a.Target), &t) == nil {
			out.Target = &t
		}
	}
	return out
}

// TargetJSON is t as an alert row keeps it, "" for none.
func TargetJSON(t *apitypes.AlertTarget) string {
	if t == nil {
		return ""
	}
	b, _ := json.Marshal(t)
	return string(b)
}

// OrgOf is the org an alert belongs to, 0 for the platform.
func OrgOf(a store.Alert) int64 {
	if a.OrgID == nil {
		return 0
	}
	return *a.OrgID
}

// ProjectOf is the project an alert names, 0 for none.
func ProjectOf(a store.Alert) int64 {
	if a.ProjectID == nil {
		return 0
	}
	return *a.ProjectID
}
