package core

import (
	"fmt"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// A site without events waits and asks for a check; its first event
// makes it active, with the event's time.
func TestSiteTrackingState(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	site, svc, rel := countingSite(h)
	var tr apitypes.SiteTracking
	eventually(t, "the store answers", func() bool {
		var err error
		tr, err = h.c.SiteTracking(h.ctx, testSystem, "shop", "shop.example.com")
		return err == nil && tr.State != apitypes.TrackingUnknown
	})
	if tr.State != apitypes.TrackingWaiting || !tr.CheckDue || tr.LastEventAt != nil {
		t.Fatalf("before any event: %+v", tr)
	}
	at := now().Add(-time.Minute)
	h.rt.AppendSpool(fmt.Appendf(nil, `{"t":%d,"s":%d,"sv":%d,"rl":%d,"h":"shop.example.com","k":1,"p":"/","v":1}`, at.UnixMilli(), site, svc, rel))
	eventually(t, "active", func() bool {
		tr, _ = h.c.SiteTracking(h.ctx, testSystem, "shop", "shop.example.com")
		return tr.State == apitypes.TrackingActive
	})
	if tr.LastEventAt == nil || tr.LastEventAt.UnixMilli() != at.UnixMilli() || tr.CheckDue {
		t.Fatalf("after an event: %+v", tr)
	}
	reader := Actor{Kind: "user", Name: "ro", UserID: 5, OrgID: 2, Scope: apitypes.ScopeRead}
	if _, err := h.c.SiteTracking(h.ctx, reader, "shop", "shop.example.com"); err == nil {
		t.Fatal("another org read a site's tracking")
	}
}
