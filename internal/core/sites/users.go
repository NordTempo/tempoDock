package sites

import (
	"context"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// Users and retention (ADR 0122): who a site saw and who came back. A
// site that remembers visitors has a person per UTC year; one that
// doesn't lists today's daily visitors and has no retention. Read with
// project read permission, like the rest of a site's analytics, from raw
// events, so no further back than the site's event retention.

const rememberOff = "this site doesn't remember visitors, so nobody comes back; turn on Remember visitors in its settings (dock analytics site set --remember-visitors on)"

func (s *Service) remembers(ctx context.Context, site Site) (bool, error) {
	set, err := s.d.Host.Settings(ctx, site.Row)
	if err != nil {
		return false, err
	}
	return *set.RememberVisitors, nil
}

func today() (from, to int64) {
	t := now().UTC()
	return t.Truncate(24 * time.Hour).UnixMilli(), t.UnixMilli() + 1
}

// Users returns the people a site saw in a range that match its
// filters, the most sessions first, at most limit.
func (s *Service) Users(ctx context.Context, site Site, q StatsQuery, limit int) (apitypes.SiteUsers, error) {
	query, err := s.Query(ctx, site, q)
	if err != nil {
		return apitypes.SiteUsers{}, err
	}
	remember, err := s.remembers(ctx, site)
	if err != nil {
		return apitypes.SiteUsers{}, err
	}
	if !remember {
		query.From, query.To = today()
	}
	out := apitypes.SiteUsers{Site: site.Row.Name, From: query.From, To: query.To, Daily: !remember, Users: []apitypes.SiteUser{}}
	if out.Notice, err = s.RetentionNotice(ctx, site, query.From); err != nil {
		return out, err
	}
	cl := s.d.Host.Client()
	if cl == nil {
		out.StoreError = AnalyticsOff
		return out, nil
	}
	users, err := cl.Users(ctx, analytics.UsersQuery{Query: query, Daily: !remember, Limit: min(max(limit, 1), analytics.MaxUsers)})
	if out.StoreOnline, out.StoreError, err = StoreStatus(err); err != nil || !out.StoreOnline {
		return out, err
	}
	for _, u := range users {
		out.Users = append(out.Users, apitypes.SiteUser(u))
	}
	return out, nil
}

// User returns the UTC days one person was seen on, in the last
// analytics.MaxActiveDays days of a range (today for a site that doesn't
// remember visitors).
func (s *Service) User(ctx context.Context, site Site, id string, q StatsQuery) (apitypes.SiteUserDays, error) {
	query, err := s.Query(ctx, site, q)
	if err != nil {
		return apitypes.SiteUserDays{}, err
	}
	remember, err := s.remembers(ctx, site)
	if err != nil {
		return apitypes.SiteUserDays{}, err
	}
	if remember {
		first := analytics.PeriodStart(query.To-1, analytics.BucketDay) - (analytics.MaxActiveDays-1)*24*time.Hour.Milliseconds()
		query.From = max(query.From, first)
	} else {
		query.From, query.To = today()
	}
	out := apitypes.SiteUserDays{Site: site.Row.Name, ID: id, From: query.From, To: query.To, Days: []int64{}}
	cl := s.d.Host.Client()
	if cl == nil {
		out.StoreError = AnalyticsOff
		return out, nil
	}
	days, err := cl.User(ctx, analytics.UserQuery{Site: query.Site, ID: id, Daily: !remember, From: query.From, To: query.To})
	if out.StoreOnline, out.StoreError, err = StoreStatus(err); err != nil || !out.StoreOnline {
		return out, err
	}
	out.Days = append(out.Days, days...)
	return out, nil
}

// Retention returns a site's cohorts by day or week ("" picks days
// up to analytics.MaxCohorts of them, weeks past that) in a range.
func (s *Service) Retention(ctx context.Context, site Site, q StatsQuery, bucket string) (apitypes.SiteRetention, error) {
	query, err := s.Query(ctx, site, q)
	if err != nil {
		return apitypes.SiteRetention{}, err
	}

	periods := func(b string) int64 { return analytics.Periods(query.From, query.To, analytics.Bucket(b)) }
	switch bucket {
	case "":
		bucket = "day"
		if periods(bucket) > analytics.MaxCohorts {
			bucket = "week"
		}
	case "day", "week":
	default:
		return apitypes.SiteRetention{}, invalid("unknown bucket %q; use day or week", bucket)
	}
	if periods(bucket) > analytics.MaxCohorts {
		return apitypes.SiteRetention{}, invalid("retention shows at most %d %ss; pick a shorter range", analytics.MaxCohorts, bucket)
	}
	out := apitypes.SiteRetention{Site: site.Row.Name, From: query.From, To: query.To, Bucket: bucket, Cohorts: []apitypes.SiteCohort{}}
	if out.Remembers, err = s.remembers(ctx, site); err != nil || !out.Remembers {
		out.Notice = rememberOff
		return out, err
	}
	if out.Notice, err = s.RetentionNotice(ctx, site, query.From); err != nil {
		return out, err
	}
	cl := s.d.Host.Client()
	if cl == nil {
		out.StoreError = AnalyticsOff
		return out, nil
	}
	cohorts, err := cl.Retention(ctx, analytics.RetentionQuery{Query: query, Bucket: analytics.Bucket(bucket)})
	if out.StoreOnline, out.StoreError, err = StoreStatus(err); err != nil || !out.StoreOnline {
		return out, err
	}
	for _, k := range cohorts {
		out.Cohorts = append(out.Cohorts, apitypes.SiteCohort(k))
	}
	return out, nil
}
