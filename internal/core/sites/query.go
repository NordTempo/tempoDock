package sites

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/store"
)

// StatsQuery is what a site's dashboard asks for: a named range ending
// now (24h, 7d, 30d, 90d, 12m), or From and To (Unix ms) for a custom
// one, and filters. Compare is what the dashboard's overview is
// compared with: "previous" (or empty), "year" or "none"; other views
// leave it.
type StatsQuery struct {
	Range    string
	From, To int64
	Filters  []analytics.Filter
	Compare  string
}

var compares = map[string]analytics.Compare{
	"": analytics.ComparePrevious, "previous": analytics.ComparePrevious,
	"year": analytics.CompareYear, "none": analytics.CompareNone,
}

// ParseFilters reads filters written as dimension:op:value
// ("country:is:NO"), as the API, CLI and MCP tools take them.
func ParseFilters(fs []string) ([]analytics.Filter, error) {
	out := make([]analytics.Filter, 0, len(fs))
	for _, f := range fs {
		dim, rest, ok1 := strings.Cut(f, ":")
		op, value, ok2 := strings.Cut(rest, ":")
		if !ok1 || !ok2 {
			return nil, invalid("filter %q must look like country:is:NO (dimension:op:value, op is, is_not or contains)", f)
		}
		out = append(out, analytics.Filter{Dimension: analytics.Dimension(dim), Op: analytics.FilterOp(op), Value: value})
	}
	return out, nil
}

var statsRanges = map[string]time.Duration{
	"24h": 24 * time.Hour, "7d": 7 * 24 * time.Hour, "30d": 30 * 24 * time.Hour,
	"90d": 90 * 24 * time.Hour, "12m": 365 * 24 * time.Hour,
}

// Span is q's range at t, in Unix ms: From and To if given, else the
// named range (30d if none) ending at t.
func (q StatsQuery) Span(t time.Time) (from, to int64, err error) {
	if q.From != 0 || q.To != 0 {
		if q.To <= q.From {
			return 0, 0, invalid("the range is empty: from must be before to")
		}
		return q.From, q.To, nil
	}
	name := q.Range
	if name == "" {
		name = "30d"
	}
	d, ok := statsRanges[name]
	if !ok {
		return 0, 0, invalid("range %q isn't one of 24h, 7d, 30d, 90d, 12m; or give from and to", q.Range)
	}
	return t.Add(-d).UnixMilli(), t.UnixMilli(), nil
}

// CheckFilters checks filters against the dimensions and operators the
// store knows.
func CheckFilters(fs []analytics.Filter) error {
	if len(fs) > analytics.MaxFilters {
		return invalid("at most %d filters", analytics.MaxFilters)
	}
	for _, f := range fs {
		known := false
		for _, d := range analytics.Dimensions {
			known = known || d == f.Dimension
		}
		if !known {
			return invalid("%q isn't a dimension; use one of %s", f.Dimension, dimensionList())
		}
		switch f.Op {
		case analytics.OpIs, analytics.OpIsNot, analytics.OpContains:
		default:
			return invalid("filter operator %q isn't is, is_not or contains", f.Op)
		}
	}
	return nil
}

// ServiceFilters turns service filters by name into filters by ID, the
// names looked up in site's environment.
func (s *Service) ServiceFilters(ctx context.Context, site Site, fs []analytics.Filter) ([]analytics.Filter, error) {
	out := slices.Clone(fs)
	for i, f := range out {
		if f.Dimension != analytics.DimService {
			continue
		}
		if f.Op == analytics.OpContains {
			return nil, invalid("service filters take is or is_not with a service's name, like service:is:web")
		}
		if _, err := strconv.ParseInt(f.Value, 10, 64); err == nil {
			continue
		}
		svc, err := s.d.Store.GetServiceByName(ctx, store.GetServiceByNameParams{EnvironmentID: site.Env.ID, Name: f.Value})
		if store.IsNotFound(err) {
			return nil, invalid("service %q isn't in %s; filter by one of the environment's services", f.Value, site.Env.Name)
		}
		if err != nil {
			return nil, err
		}
		out[i].Value = strconv.FormatInt(svc.ID, 10)
	}
	return out, nil
}

func dimensionList() string {
	names := make([]string, len(analytics.Dimensions))
	for i, d := range analytics.Dimensions {
		names[i] = string(d)
	}
	return strings.Join(names, ", ")
}

// Query checks q's filters and range and returns the store query for
// site, with service filters by name turned into IDs.
func (s *Service) Query(ctx context.Context, site Site, q StatsQuery) (analytics.Query, error) {
	if err := CheckFilters(q.Filters); err != nil {
		return analytics.Query{}, err
	}
	filters, err := s.ServiceFilters(ctx, site, q.Filters)
	if err != nil {
		return analytics.Query{}, err
	}
	from, to, err := q.Span(now())
	if err != nil {
		return analytics.Query{}, err
	}
	return analytics.Query{Site: site.Row.ID, From: from, To: to, Filters: filters}, nil
}

// BucketFor is the series' bucket for q's range: hours up to two days,
// else days.
func BucketFor(q analytics.Query) string {
	if q.To-q.From <= 2*24*time.Hour.Milliseconds() {
		return "hour"
	}
	return "day"
}

// CountPoints is ps as the API shows them.
func CountPoints(ps []analytics.CountPoint) []apitypes.CountPoint {
	out := make([]apitypes.CountPoint, len(ps))
	for i, p := range ps {
		out[i] = apitypes.CountPoint(p)
	}
	return out
}

// RetentionNotice says, if a view from from on reaches past the site's
// event retention, that it sees only the retained days.
func (s *Service) RetentionNotice(ctx context.Context, site Site, from int64) (string, error) {
	days, cutoff, err := s.EventRetention(ctx, site)
	if err != nil || from >= cutoff {
		return "", err
	}
	return fmt.Sprintf("this view only sees the last %d days, the site's event retention", days), nil
}

// EventRetention is how many days of the site's raw events the store
// keeps, and the Unix ms they reach back to now.
func (s *Service) EventRetention(ctx context.Context, site Site) (int, int64, error) {
	set, err := s.d.Host.Settings(ctx, site.Row)
	if err != nil {
		return 0, 0, err
	}
	days := *set.EventRetentionDays
	return days, now().AddDate(0, 0, -days).UnixMilli(), nil
}
