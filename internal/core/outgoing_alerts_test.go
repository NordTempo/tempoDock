package core

import (
	"strings"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/outgoing"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

// outgoingClock ticks ten minutes of the harness at a time, so a server's
// drains have no gap. Its daemon is closed: only the clock ticks.
type outgoingClock struct {
	*harness
	at time.Time
}

func (c *outgoingClock) tick(after time.Duration, sent ...node.ReleaseOutgoing) {
	c.t.Helper()
	for end := c.at.Add(after); c.at.Before(end); {
		c.at = c.at.Add(min(10*time.Minute, end.Sub(c.at)))
		if c.at.Before(end) {
			c.outgoingTick(newCollector(), c.at)
		}
	}
	c.outgoingTick(newCollector(), c.at, sent...)
}

func (c *outgoingClock) alert(kind apitypes.AlertKind, ref ServiceRef) (store.Alert, bool) {
	open := c.c.alerting.Find(func(a store.Alert) bool { return a.Kind == string(kind) && a.Service == ref.Service })
	if len(open) == 0 {
		return store.Alert{}, false
	}
	return open[0], true
}

func (c *outgoingClock) sends(ref ServiceRef, hosts ...node.OutgoingHost) node.ReleaseOutgoing {
	c.t.Helper()
	sent := c.sender(ref)
	sent.Hosts = hosts
	return sent
}

// newOutgoingClock deploys web, which it returns, and the services more.
func newOutgoingClock(t *testing.T, at time.Time, more ...string) (*outgoingClock, ServiceRef) {
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{Image: "app:1"})
	vars := map[string]string{"TENANT": "Tenant-4711-Key"}
	if _, err := h.c.SetVariables(h.ctx, testSystem, web.Env(), apitypes.SetVariablesRequest{Service: "web", Set: vars}); err != nil {
		t.Fatal(err)
	}
	h.deploy(web, "app:1")
	for _, name := range more {
		h.deploy(h.service(name, apitypes.CreateServiceRequest{Image: "app:1"}), "app:1")
	}
	h.c.Close()
	c := &outgoingClock{h, at}
	c.warmUp()
	return c, web
}

// warmUp ticks past the first hour after a start, which raises nothing.
func (c *outgoingClock) warmUp() {
	c.tick(0)
	c.tick(70 * time.Minute)
}

func (c *outgoingClock) restart() {
	c.c.outgoing = outgoing.New(outgoing.Deps{Store: c.store, Alerts: c.c.alerting, Host: outgoingHost{c.c}})
	c.warmUp()
}

// A site that refuses many requests raises one alert, which names a second
// site when it joins, outlasts a pause between crawls, and once an admin
// resolved it stays away unless another site refuses too.
func TestOutgoingRefusedAlert(t *testing.T) {
	t.Parallel()
	c, web := newOutgoingClock(t, time.Now().Truncate(time.Hour))
	market := c.sends(web, called("www.market.example", 200, 60))
	refused := func() (store.Alert, bool) { return c.alert(apitypes.AlertOutgoingRefused, web) }

	c.tick(5*time.Minute, c.sends(web, called("api.shop.example", 1000, 19), called("cdn.shop.example", 1000, 40)))
	if a, open := refused(); open {
		t.Fatalf("a few refusals raised %q", a.Title)
	}
	c.tick(20*time.Minute, market)
	first, open := refused()
	if !open || !strings.HasSuffix(first.Title, "/web is refused by www.market.example") ||
		!strings.Contains(first.Message, "www.market.example refused 60 of 200 requests") || !strings.HasSuffix(first.Command, "--host www.market.example") {
		t.Fatalf("refused: %+v", first)
	}
	c.tick(5*time.Minute, market)
	if a, _ := refused(); a.Message != first.Message {
		t.Errorf("a steady refusal rewrote the alert: %q", a.Message)
	}
	c.tick(5*time.Minute, c.sends(web, called("tenant-4711-key.api.example", 900, 900)))
	a, _ := refused()
	if a.ID != first.ID || !strings.HasSuffix(a.Title, "is refused by www.market.example and 1 more") || !strings.Contains(a.Message, ", *****.api.example refused 900 of 900 requests") || strings.Contains(a.Title+a.Message+a.Command+a.Target, "4711") {
		t.Errorf("a second site: %+v", a)
	}
	c.tick(2 * time.Hour)
	if _, open = refused(); !open {
		t.Error("resolved after two quiet hours")
	}
	c.tick(90 * time.Minute)
	if a, open = refused(); open {
		t.Errorf("open after three quiet hours: %+v", a)
	}

	c.tick(time.Hour, market)
	if a, open = refused(); !open {
		t.Fatal("a new refusal raised nothing")
	}
	c.c.alerting.ResolveNow(c.ctx, a.Key, c.at)
	c.tick(5*time.Minute, market)
	if _, open = refused(); open {
		t.Error("came back at once after it was resolved by hand")
	}
	c.tick(5*time.Minute, c.sends(web, called("api.shop.example", 100, 100)))
	if a, open = refused(); !open || !strings.Contains(a.Message, "api.shop.example refused 100 of 100") {
		t.Errorf("another site after that: %+v", a)
	}
}

// After a restart an open alert stays as it is and one an admin resolved
// stays away, while one that resolved by itself comes back with the next
// refusal.
func TestOutgoingAlertAfterARestart(t *testing.T) {
	t.Parallel()
	c, web := newOutgoingClock(t, time.Now().Truncate(time.Hour))
	market := c.sends(web, called("www.market.example", 200, 60))
	refused := func() (store.Alert, bool) { return c.alert(apitypes.AlertOutgoingRefused, web) }

	c.tick(5*time.Minute, market)
	first, _ := refused()
	c.restart()
	c.tick(5*time.Minute, market)
	if a, open := refused(); !open || a.ID != first.ID || a.Message != first.Message {
		t.Errorf("open before the restart: %+v, was %+v", a, first)
	}
	c.c.alerting.ResolveNow(c.ctx, first.Key, c.at)
	c.restart()
	c.tick(5*time.Minute, market)
	if a, open := refused(); open {
		t.Errorf("resolved by hand before the restart: %+v", a)
	}
	c.tick(5*time.Minute, c.sends(web, called("api.shop.example", 100, 100)))
	if _, open := refused(); !open {
		t.Error("another site raised nothing")
	}
	c.tick(4 * time.Hour)
	if a, open := refused(); open {
		t.Fatalf("open after three quiet hours: %+v", a)
	}
	c.restart()
	c.tick(5*time.Minute, market)
	if _, open := refused(); !open {
		t.Error("a refusal after an alert that resolved by itself raised nothing")
	}
}

// A site whose joining couldn't be stored joins at the next look.
func TestOutgoingAlertRetriesAJoin(t *testing.T) {
	t.Parallel()
	c, web := newOutgoingClock(t, time.Now().Truncate(time.Hour))
	both := c.sends(web, called("www.market.example", 200, 60), called("api.shop.example", 100, 100))
	c.tick(5*time.Minute, c.sends(web, called("www.market.example", 200, 60)))
	exec := func(q string) {
		t.Helper()
		if _, err := c.store.DB.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	exec("CREATE TRIGGER broken BEFORE UPDATE ON alerts BEGIN SELECT raise(ABORT, 'disk full'); END")
	c.tick(5*time.Minute, both)
	exec("DROP TRIGGER broken")
	c.tick(5*time.Minute, both)
	if a, _ := c.alert(apitypes.AlertOutgoingRefused, web); !strings.Contains(a.Message, "api.shop.example refused") {
		t.Errorf("the second site never joined: %q", a.Message)
	}
}

// Calls far above the week before raise an alert, once there is a week to
// compare with; a rise that lasts becomes usual.
func TestOutgoingJumpAlert(t *testing.T) {
	t.Parallel()
	c, web := newOutgoingClock(t, time.Now().Truncate(time.Hour).Add(-4*24*time.Hour))
	calls := func(n uint64) node.ReleaseOutgoing { return c.sends(web, called("api.shop.example", n, 0)) }
	jump := func() (store.Alert, bool) { return c.alert(apitypes.AlertOutgoingJump, web) }

	c.tick(5*time.Minute, calls(5000))
	if a, open := jump(); open {
		t.Fatalf("the first hour raised %q", a.Title)
	}
	day := 24 * time.Hour
	c.tick(3*day, calls(14_900))
	if a, open := jump(); open {
		t.Fatalf("under three times the usual raised %q", a.Title)
	}
	c.tick(2*time.Hour, calls(15_000))
	a, open := jump()
	if !open || !strings.HasSuffix(a.Title, "/web calls api.shop.example far more than usual") ||
		!strings.Contains(a.Message, "15,000 requests to api.shop.example (at most 5,000 an hour the week before)") {
		t.Fatalf("jump: %+v", a)
	}
	c.tick(day)
	if _, open = jump(); open {
		t.Error("still open a day after the jump")
	}
	c.tick(2*time.Hour, calls(15_000))
	if a, open = jump(); open {
		t.Errorf("what was usual a day ago raised %+v", a)
	}

	later := &outgoingClock{c.harness, c.at.Add(20 * day)}
	later.restart()
	later.tick(5*time.Minute, calls(50_000))
	if a, open = jump(); open {
		t.Errorf("tracing that was off for weeks raised %+v", a)
	}
}

// A service that called nobody all week alerts too, one whose variables
// can't be read keeps no other's alert back, and what a server counted
// while its link was down raises none.
func TestOutgoingAlertOfAQuietService(t *testing.T) {
	t.Parallel()
	c, web := newOutgoingClock(t, time.Now().Truncate(time.Hour).Add(-3*24*time.Hour), "broken")
	broken := ServiceRef{web.Project, web.Environment, "broken"}
	sent := []node.ReleaseOutgoing{c.sends(broken, called("api.shop.example", 100, 100)), c.sends(web, called("api.shop.example", 50_000, 0))}
	c.tick(5*time.Minute, c.sends(web))
	c.tick(2*24*time.Hour + 2*time.Hour)

	if _, err := c.store.DB.Exec("UPDATE releases SET config = x'00' WHERE id = ?", sent[0].Release); err != nil {
		t.Fatal(err)
	}
	late := &outgoingClock{c.harness, c.at.Add(3 * time.Hour)}
	late.tick(0, sent...)
	if a, open := c.alert(apitypes.AlertOutgoingJump, web); open {
		t.Errorf("a backlog of three hours raised %+v", a)
	}
	late.tick(2*time.Hour, sent...)
	if a, open := c.alert(apitypes.AlertOutgoingJump, web); !open || !strings.Contains(a.Message, "50,000 requests to api.shop.example (none the week before)") {
		t.Errorf("a service that was quiet all week: %+v", a)
	}
}
