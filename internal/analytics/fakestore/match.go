package fakestore

import (
	"strings"

	"github.com/NordTempo/tempoDock/internal/analytics"
)

func matches(e analytics.Event, q analytics.Query) bool {
	if e.Site != q.Site || e.Time < q.From || e.Time >= q.To {
		return false
	}
	for _, f := range q.Filters {
		v, known := value(e, f.Dimension)
		if !known {
			continue
		}
		var ok bool
		switch f.Op {
		case analytics.OpIs:
			ok = v == f.Value
		case analytics.OpIsNot:
			ok = v != f.Value
		case analytics.OpContains:
			ok = strings.Contains(strings.ToLower(v), strings.ToLower(f.Value))
		}
		if !ok {
			return false
		}
	}
	return true
}

func reaches(e analytics.Event, g analytics.GoalSpec) bool {
	switch g.Kind {
	case analytics.GoalPage:
		if e.Kind != analytics.KindPageview {
			return false
		}
		if pre, post, ok := strings.Cut(g.Match, "*"); ok {
			return strings.HasPrefix(e.Path, pre) && strings.HasSuffix(e.Path, post)
		}
		return e.Path == g.Match
	case analytics.GoalEvent:
		return e.Kind == analytics.KindEvent && e.Name == g.Match
	}
	return false
}

func applies(e analytics.Event, d analytics.Dimension) bool {
	switch d {
	case analytics.DimPage:
		return e.Kind == analytics.KindPageview
	case analytics.DimEvent:
		return e.Kind == analytics.KindEvent
	case analytics.DimOutbound:
		return e.Kind == analytics.KindOutbound
	default:
		return true
	}
}

func value(e analytics.Event, d analytics.Dimension) (v string, known bool) {
	switch d {
	case analytics.DimPage:
		return e.Path, true
	case analytics.DimEvent, analytics.DimOutbound:
		return e.Name, true
	case analytics.DimHostname:
		return e.Hostname, true
	case analytics.DimReferrer:
		return e.Referrer, true
	case analytics.DimChannel:
		return e.Channel, true
	case analytics.DimCountry:
		return e.Country, true
	case analytics.DimRegion:
		return e.Region, true
	case analytics.DimCity:
		return e.City, true
	case analytics.DimBrowser:
		return e.Browser, true
	case analytics.DimOS:
		return e.OS, true
	case analytics.DimDevice:
		return e.Device, true
	case analytics.DimLanguage:
		return e.Language, true
	case analytics.DimService:
		return id(e.Service), true
	case analytics.DimRelease:
		return id(e.Release), true
	default:
		return "", false
	}
}
