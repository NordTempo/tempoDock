package ingest

import (
	"fmt"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
)

// TestBeaconNeedsAPage leaves out a beacon from an address that loaded no
// page on its hostname from Dock's proxy, and keeps the visits that did,
// for as long as their beacons keep coming.
func TestBeaconNeedsAPage(t *testing.T) {
	const host, visitor, forger = "shop.example.com", "203.0.113.77", "198.51.100.9"
	view := `{"k":1,"u":"https://shop.example.com/","w":1512,"h":982}`
	for name, c := range map[string]struct {
		served  map[string]time.Duration // address: how long before the beacon its page was served
		ip      string
		body    string
		noPage  bool
		dropped bool // not even counted
	}{
		"a visit":                                 {served: map[string]time.Duration{visitor: time.Second}, ip: visitor, body: view},
		"a forged page view":                      {served: map[string]time.Duration{visitor: time.Second}, ip: forger, body: view, noPage: true},
		"a forged custom event":                   {served: map[string]time.Duration{visitor: time.Second}, ip: forger, body: `{"k":2,"n":"signup","u":"https://shop.example.com/"}`, dropped: true},
		"a page from the browser's cache":         {served: map[string]time.Duration{visitor: time.Second}, ip: forger, body: `{"k":1,"u":"https://shop.example.com/","c":1}`},
		"a hostname whose pages Dock doesn't see": {ip: forger, body: view},
		"another address in the visitor's /64":    {served: map[string]time.Duration{"2001:db8:1:2::1": time.Second}, ip: "2001:db8:1:2::9", body: view},
		"a page two hours ago":                    {served: map[string]time.Duration{visitor: 2*time.Hour + time.Minute}, ip: visitor, body: view, noPage: true},
		"the page logged after the beacon":        {served: map[string]time.Duration{visitor: -time.Second}, ip: visitor, body: view},
		"another Cloudflare edge address":         {served: map[string]time.Duration{"172.70.1.1": time.Second}, ip: "162.158.4.4", body: view},
		"another Cloudflare edge address, IPv6":   {served: map[string]time.Duration{"2a06:98c0:3600::1": time.Second}, ip: "2a06:98c1::5", body: view},
	} {
		in, sp := newIngest(t)
		for ip, ago := range c.served {
			in.PageServed("Shop.example.com", ip, now.Add(-ago))
		}
		post(in, host, c.body, chromeMac, c.ip)
		evs := spooled(t, sp)
		switch {
		case c.dropped && len(evs) != 0:
			t.Errorf("%s: kept %+v", name, evs)
		case c.dropped:
		case len(evs) != 1:
			t.Errorf("%s: kept %d events", name, len(evs))
		case c.noPage && (evs[0].Kind != analytics.KindBot || evs[0].Reason != analytics.BotNoPage):
			t.Errorf("%s: got %+v, want a bot hit without a page", name, evs[0])
		case !c.noPage && evs[0].Kind != analytics.KindPageview:
			t.Errorf("%s: got %+v, want a page view", name, evs[0])
		}
	}
}

// TestBeaconsRenewTheVisit keeps a single-page app's route changes while
// each comes within the visit gap of the last, long after its one page
// request.
func TestBeaconsRenewTheVisit(t *testing.T) {
	in, sp := newIngest(t)
	in.PageServed("shop.example.com", "203.0.113.77", now)
	for i := range 4 {
		in.Now = func() time.Time { return now.Add(time.Duration(i) * 25 * time.Minute) }
		post(in, "shop.example.com", `{"k":1,"u":"https://shop.example.com/route","w":1512,"h":982}`, chromeMac, "203.0.113.77")
	}
	for i, e := range spooled(t, sp) {
		if e.Kind != analytics.KindPageview {
			t.Errorf("route change %d: got %+v, want a page view", i, e)
		}
	}
}

// TestCachedPageKeepsItsVisit keeps the route changes of a page the
// browser had from its cache, which no page request precedes.
func TestCachedPageKeepsItsVisit(t *testing.T) {
	for name, first := range map[string]string{
		"a page view": `{"k":1,"u":"https://shop.example.com/","w":1512,"h":982,"c":1}`,
		// Left out as idle, but the visitor engages later: the page was
		// still loaded.
		"an idle page view": `{"k":1,"u":"https://shop.example.com/","w":1512,"h":982,"c":1,"a":64,"g":0}`,
	} {
		in, sp := newIngest(t)
		in.PageServed("shop.example.com", "198.51.100.1", now)
		post(in, "shop.example.com", first, chromeMac, "203.0.113.77")
		post(in, "shop.example.com", `{"k":1,"u":"https://shop.example.com/route","w":1512,"h":982,"g":1}`, chromeMac, "203.0.113.77")
		if evs := spooled(t, sp); evs[len(evs)-1].Kind != analytics.KindPageview {
			t.Errorf("%s: the route change got %+v, want a page view", name, evs[len(evs)-1])
		}
	}
}

// TestFullTableLetsBeaconsThrough lets a beacon through when its
// address's bucket had to forget a visit still in its window, rather than
// take a forgotten visitor for a forger.
func TestFullTableLetsBeaconsThrough(t *testing.T) {
	var p pageTable
	p.served("shop.example.com", "192.0.2.1", now, true)
	h := hostKey("shop.example.com", p.seed)
	bucket := func(ip string) uint64 { return visitKey(h, addrKey(ip)) % visitBuckets }
	var same []string
	for i := 0; len(same) < 3; i++ {
		ip := fmt.Sprintf("10.%d.%d.%d", i>>16, i>>8&255, i&255)
		if len(same) == 0 || bucket(ip) == bucket(same[0]) {
			same = append(same, ip)
		}
	}
	p.served("shop.example.com", same[0], now, true)
	if p.loaded("shop.example.com", same[1], now) {
		t.Fatal("an address that loaded no page passed")
	}
	p.served("shop.example.com", same[1], now.Add(time.Second), true)
	p.served("shop.example.com", same[2], now.Add(2*time.Second), true)
	if !p.loaded("shop.example.com", same[0], now.Add(3*time.Second)) {
		t.Error("a forgotten visitor was taken for a forger")
	}
}
