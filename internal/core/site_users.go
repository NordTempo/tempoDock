package core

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

// rememberOff is the retention notice of a site that doesn't remember
// visitors.
const rememberOff = "this site doesn't remember visitors, so nobody comes back; turn on Remember visitors in its settings (dock analytics site set --remember-visitors on)"

// remembers reports whether the site remembers visitors.
func (c *Core) remembers(ctx context.Context, s siteScope) (bool, error) {
	defaults, err := c.siteDefaults(ctx)
	if err != nil {
		return false, err
	}
	return *mergeSettings(defaults, siteOverrides(s.site)).RememberVisitors, nil
}

// today is the current UTC day so far, the range of a site that doesn't
// remember visitors.
func today() (from, to int64) {
	t := now().UTC()
	return t.Truncate(24 * time.Hour).UnixMilli(), t.UnixMilli() + 1
}

// SiteUsers returns the people a site saw in a range that match its
// filters, the most sessions first, at most limit.
func (c *Core) SiteUsers(ctx context.Context, a Actor, project, name string, q StatsQuery, limit int) (apitypes.SiteUsers, error) {
	s, err := c.loadSite(ctx, a, project, name, apitypes.ScopeRead, "reading a site's users")
	if err != nil {
		return apitypes.SiteUsers{}, err
	}
	query, err := c.statsQuery(ctx, s, q)
	if err != nil {
		return apitypes.SiteUsers{}, err
	}
	remember, err := c.remembers(ctx, s)
	if err != nil {
		return apitypes.SiteUsers{}, err
	}
	if !remember {
		query.From, query.To = today()
	}
	out := apitypes.SiteUsers{Site: s.site.Name, From: query.From, To: query.To, Daily: !remember, Users: []apitypes.SiteUser{}}
	if out.Notice, err = c.retentionNotice(ctx, s, query.From); err != nil {
		return out, err
	}
	cl, _ := c.analyticsClient()
	if cl == nil {
		out.StoreError = analyticsOff
		return out, nil
	}
	users, err := cl.Users(ctx, analytics.UsersQuery{Query: query, Daily: !remember, Limit: min(max(limit, 1), analytics.MaxUsers)})
	if out.StoreOnline, out.StoreError, err = storeStatus(err); err != nil || !out.StoreOnline {
		return out, err
	}
	for _, u := range users {
		out.Users = append(out.Users, apitypes.SiteUser(u))
	}
	return out, nil
}

// SiteUser returns the UTC days one person was seen on, in the last
// analytics.MaxActiveDays days of a range (today for a site that doesn't
// remember visitors).
func (c *Core) SiteUser(ctx context.Context, a Actor, project, name, id string, q StatsQuery) (apitypes.SiteUserDays, error) {
	s, err := c.loadSite(ctx, a, project, name, apitypes.ScopeRead, "reading a site's users")
	if err != nil {
		return apitypes.SiteUserDays{}, err
	}
	query, err := c.statsQuery(ctx, s, q)
	if err != nil {
		return apitypes.SiteUserDays{}, err
	}
	remember, err := c.remembers(ctx, s)
	if err != nil {
		return apitypes.SiteUserDays{}, err
	}
	if remember {
		// The last MaxActiveDays UTC dates, the one with To's last
		// moment included.
		first := analytics.PeriodStart(query.To-1, analytics.BucketDay) - (analytics.MaxActiveDays-1)*24*time.Hour.Milliseconds()
		query.From = max(query.From, first)
	} else {
		query.From, query.To = today()
	}
	out := apitypes.SiteUserDays{Site: s.site.Name, ID: id, From: query.From, To: query.To, Days: []int64{}}
	cl, _ := c.analyticsClient()
	if cl == nil {
		out.StoreError = analyticsOff
		return out, nil
	}
	days, err := cl.User(ctx, analytics.UserQuery{Site: query.Site, ID: id, Daily: !remember, From: query.From, To: query.To})
	if out.StoreOnline, out.StoreError, err = storeStatus(err); err != nil || !out.StoreOnline {
		return out, err
	}
	out.Days = append(out.Days, days...)
	return out, nil
}

// SiteRetention returns a site's cohorts by day or week ("" picks days
// up to analytics.MaxCohorts of them, weeks past that) in a range.
func (c *Core) SiteRetention(ctx context.Context, a Actor, project, name string, q StatsQuery, bucket string) (apitypes.SiteRetention, error) {
	s, err := c.loadSite(ctx, a, project, name, apitypes.ScopeRead, "reading a site's retention")
	if err != nil {
		return apitypes.SiteRetention{}, err
	}
	query, err := c.statsQuery(ctx, s, q)
	if err != nil {
		return apitypes.SiteRetention{}, err
	}
	// Periods count the UTC days or weeks the range touches, partial
	// ones included, as the store groups them.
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
	out := apitypes.SiteRetention{Site: s.site.Name, From: query.From, To: query.To, Bucket: bucket, Cohorts: []apitypes.SiteCohort{}}
	if out.Remembers, err = c.remembers(ctx, s); err != nil || !out.Remembers {
		out.Notice = rememberOff
		return out, err
	}
	if out.Notice, err = c.retentionNotice(ctx, s, query.From); err != nil {
		return out, err
	}
	cl, _ := c.analyticsClient()
	if cl == nil {
		out.StoreError = analyticsOff
		return out, nil
	}
	cohorts, err := cl.Retention(ctx, analytics.RetentionQuery{Query: query, Bucket: analytics.Bucket(bucket)})
	if out.StoreOnline, out.StoreError, err = storeStatus(err); err != nil || !out.StoreOnline {
		return out, err
	}
	for _, k := range cohorts {
		out.Cohorts = append(out.Cohorts, apitypes.SiteCohort(k))
	}
	return out, nil
}
