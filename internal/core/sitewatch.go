package core

import (
	"context"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/sitewatch"
	"github.com/NordTempo/tempoDock/internal/store"
)

var liveRefreshEvery = 2 * time.Second

type sitewatchHost struct{ c *Core }

var _ sitewatch.Host = sitewatchHost{}

func (h sitewatchHost) Client() *analytics.Client {
	cl, _ := h.c.analyticsClient()
	return cl
}

// Ignored says whether the error group is an issue of the site's service
// ignored now. Dock Analytics forgets a group once its errors age out and
// then reports it as new again; the issue remembers.
func (h sitewatchHost) Ignored(ctx context.Context, ne analytics.NewError) bool {
	site, err := h.c.store.GetSite(ctx, ne.Site)
	if err != nil || site.ServiceID == nil {
		return false
	}
	i, err := h.c.store.GetErrorIssueByFingerprint(ctx, store.GetErrorIssueByFingerprintParams{ServiceID: *site.ServiceID, Fingerprint: frontendPrefix + ne.Group})
	return err == nil && i.IgnoredAt != nil && !ignoreEnds(i.IgnoredUntil, i.IgnoredUntilCount, i.Count, time.Now())
}

func (h sitewatchHost) ReleaseLabels(ctx context.Context, ids []int64) map[int64]string {
	return h.c.sites.ReleaseLabels(ctx, ids)
}

// SiteLive streams a site's live view: now, and again whenever it
// changes (new events, or visitors dropping out of the last five
// minutes). It costs nothing while nobody watches.
func (c *Core) SiteLive(ctx context.Context, a Actor, project, name string) (Stream[apitypes.SiteLive], error) {
	s, err := c.loadSite(ctx, a, project, name, apitypes.ScopeRead, "watching a site live")
	if err != nil {
		return nil, err
	}
	leave, err := c.sitewatch.Watch(ctx, s.site.ID)
	if err != nil {
		return nil, err
	}
	return held(c, a, counted(c, a, func(ctx context.Context, ready func(), send func(...apitypes.SiteLive) error) error {
		defer leave()
		ready()
		return c.sitewatch.Follow(ctx, s.site.ID, send)
	})), nil
}
