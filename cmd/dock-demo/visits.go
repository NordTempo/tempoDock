package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
)

// visitsFor names where the shop's visits happened.
type visitsFor struct {
	Site, Service, Release int64
	Host                   string
}

// weighted is one choice of a weighted pick.
type weighted[T any] struct {
	v T
	w int
}

// pick chooses one of xs, as likely as its weight.
func pick[T any](r *rand.Rand, xs []weighted[T]) T {
	total := 0
	for _, x := range xs {
		total += x.w
	}
	n := r.IntN(total)
	for _, x := range xs {
		if n -= x.w; n < 0 {
			return x.v
		}
	}
	return xs[len(xs)-1].v
}

type referrer struct{ host, channel string }

// place is a city, its region and its coordinates.
type place struct {
	country, region, city string
	lat, lon              float64
}
type agent struct{ browser, os, device string }

// The shop's traffic: what visitors open, where they come from, where
// they are and what they use.
var (
	paths = []weighted[string]{
		{"/", 30}, {"/products", 18}, {"/products/:id", 22}, {"/cart", 9}, {"/checkout", 6}, {"/blog/launch", 5}, {"/pricing", 7}, {"/about", 3},
	}
	referrers = []weighted[referrer]{
		{referrer{"", "direct"}, 35}, {referrer{"google.com", "search"}, 30}, {referrer{"news.ycombinator.com", "social"}, 10},
		{referrer{"twitter.com", "social"}, 8}, {referrer{"duckduckgo.com", "search"}, 5}, {referrer{"github.com", "referral"}, 6},
		{referrer{"newsletter", "email"}, 6},
	}
	places = []weighted[place]{
		{place{"NO", "Oslo", "Oslo", 59.91, 10.75}, 22}, {place{"NO", "Vestland", "Bergen", 60.39, 5.32}, 7},
		{place{"NO", "Trøndelag", "Trondheim", 63.43, 10.39}, 4}, {place{"NO", "Rogaland", "Stavanger", 58.97, 5.73}, 3},
		{place{"NO", "Troms", "Tromsø", 69.65, 18.96}, 1}, {place{"SE", "Stockholm", "Stockholm", 59.33, 18.07}, 9},
		{place{"SE", "Västra Götaland", "Gothenburg", 57.71, 11.97}, 3}, {place{"DK", "Capital Region", "Copenhagen", 55.68, 12.57}, 5},
		{place{"DE", "Berlin", "Berlin", 52.52, 13.4}, 9}, {place{"DE", "Bavaria", "Munich", 48.14, 11.58}, 4},
		{place{"DE", "Hamburg", "Hamburg", 53.55, 10}, 2}, {place{"US", "New York", "New York", 40.71, -74.01}, 10},
		{place{"US", "California", "San Francisco", 37.77, -122.42}, 6}, {place{"US", "Washington", "Seattle", 47.61, -122.33}, 3},
		{place{"US", "Texas", "Austin", 30.27, -97.74}, 2}, {place{"CA", "Ontario", "Toronto", 43.65, -79.38}, 2},
		{place{"GB", "England", "London", 51.51, -0.13}, 8}, {place{"GB", "Scotland", "Edinburgh", 55.95, -3.19}, 2},
		{place{"NL", "North Holland", "Amsterdam", 52.37, 4.9}, 6}, {place{"FR", "Île-de-France", "Paris", 48.86, 2.35}, 6},
		{place{"ES", "Madrid", "Madrid", 40.42, -3.7}, 2}, {place{"JP", "Tokyo", "Tokyo", 35.68, 139.69}, 2},
		{place{"AU", "New South Wales", "Sydney", -33.87, 151.21}, 1}, {place{"BR", "São Paulo", "São Paulo", -23.55, -46.63}, 1},
		{place{"IN", "Karnataka", "Bengaluru", 12.97, 77.59}, 2},
	}
	agents = []weighted[agent]{
		{agent{"Chrome", "Mac OS", "desktop"}, 40}, {agent{"Safari", "iOS", "mobile"}, 25}, {agent{"Firefox", "Linux", "desktop"}, 10},
		{agent{"Chrome", "Android", "mobile"}, 15}, {agent{"Edge", "Windows", "desktop"}, 10},
	}
	// frontendErrors are the shop's three recurring browser errors.
	frontendErrors = []struct {
		msg, typ, frame, path string
		group                 uint64
	}{
		{"Cannot read properties of undefined (reading 'price')", "TypeError", "CartTotal (/assets/cart.js)", "/checkout", 101},
		{"Failed to fetch", "TypeError", "loadProducts (/assets/products.js)", "/products", 102},
		{"Stripe is not defined", "ReferenceError", "pay (/assets/checkout.js)", "/checkout", 103},
	}
)

// writeVisits writes the last 24 hours of the shop's visits before now
// to path, as the ingest's JSON lines (DOCK_FAKE_SPOOL): about 4,200
// pageviews by 900 visitors, add-to-cart and purchase events, web vitals
// and a few dozen frontend errors, and the visits of 600 earlier people
// in the 8 weeks before, a fifth of the day's visitors among them
// (returning). The same seed gives the same visits.
func writeVisits(path string, at visitsFor, now time.Time) error {
	r := rand.New(rand.NewPCG(7, 7))
	end := now.UnixMilli()
	visitors := make([]uint64, 900)
	for i := range visitors {
		visitors[i] = r.Uint64() >> 1
	}
	var out []analytics.Event
	for range 4200 {
		// Busier towards now.
		t := end - int64(math.Pow(r.Float64(), 1.3)*24*3600*1000)
		ref, pl, ag := pick(r, referrers), pick(r, places), pick(r, agents)
		e := analytics.Event{
			Time: t, Site: at.Site, Service: at.Service, Release: at.Release, Hostname: at.Host,
			Kind: analytics.KindPageview, Path: pick(r, paths), Visitor: visitors[r.IntN(len(visitors))],
			Browser: ag.browser, OS: ag.os, Device: ag.device, Language: "en",
			Country: pl.country, Region: pl.region, City: pl.city, Lat: pl.lat, Lon: pl.lon, Channel: ref.channel, Referrer: ref.host,
		}
		if ref.channel == "email" {
			e.UTMSource, e.UTMMedium, e.UTMCampaign = "newsletter", "email", "november"
		}
		// The wait for the page's first byte grows with the distance to the
		// demo's server in Frankfurt (deploy/demo: 203.0.113.10).
		e.FirstByte = uint32(max(15, 25+distanceKm(pl.lat, pl.lon, 50.11, 8.68)/45+r.NormFloat64()*12))
		out = append(out, e)
		if e.Path == "/cart" && r.Float64() < 0.5 {
			ev := e
			ev.Time, ev.Kind, ev.Name = t+2000, analytics.KindEvent, "add_to_cart"
			ev.Props = fmt.Sprintf(`{"plan":%q}`, []string{"basic", "pro"}[r.IntN(2)])
			out = append(out, ev)
		}
		if e.Path == "/checkout" && r.Float64() < 0.4 {
			ev := e
			ev.Time, ev.Kind, ev.Name = t+5000, analytics.KindEvent, "purchase"
			out = append(out, ev)
		}
		if r.Float64() < 0.15 {
			ev := e
			ev.Time, ev.Kind = t+800, analytics.KindVitals
			ev.Vitals = &analytics.Vitals{
				LCP: max(300, 1900+r.NormFloat64()*600), INP: max(20, 140+r.NormFloat64()*60), CLS: math.Abs(0.05 + r.NormFloat64()*0.04),
				FCP: max(200, 900+r.NormFloat64()*250), TTFB: max(30, 220+r.NormFloat64()*80),
			}
			out = append(out, ev)
		}
	}
	for range 46 {
		fe := frontendErrors[r.IntN(len(frontendErrors))]
		fn, file, _ := strings.Cut(strings.TrimSuffix(fe.frame, ")"), " (")
		out = append(out, analytics.Event{
			Time: end - r.Int64N(20*3600*1000), Site: at.Site, Service: at.Service, Release: at.Release, Hostname: at.Host,
			Kind: analytics.KindError, Name: fe.msg, Path: fe.path, Visitor: visitors[r.IntN(len(visitors))],
			Browser: "Chrome", OS: "Mac OS", Device: "desktop", Country: "NO",
			Error: &analytics.ErrorInfo{
				Type: fe.typ, Frame: fe.frame, Group: fe.group,
				Stack: fmt.Sprintf("%s: %s\n    at %s (%s:12:7)\n    at render (/assets/app.js:88:3)", fe.typ, fe.msg, fn, file),
			},
		})
	}
	// Page loads left out as bots' (the Bots view): a crawler with a
	// browser's engine, an automated browser and scrapers without the
	// headers browsers send.
	for _, b := range []struct {
		name   string
		reason analytics.BotReason
		n      int
	}{
		{"headless-chrome", analytics.BotUserAgent, 120}, {"gptbot", analytics.BotUserAgent, 40},
		{"", analytics.BotAutomation, 75}, {"", analytics.BotHeaders, 30}, {"", analytics.BotSigns, 12},
	} {
		for range b.n {
			out = append(out, analytics.Event{Time: end - r.Int64N(24*3600*1000), Site: at.Site, Service: at.Service,
				Kind: analytics.KindBot, Name: b.name, Reason: b.reason})
		}
	}
	out = append(out, returning(at, visitors, out, end)...)
	slices.SortFunc(out, func(a, b analytics.Event) int { return int(a.Time - b.Time) })

	f, err := os.Create(path)
	if err != nil {
		return err
	}
	w := bufio.NewWriter(f)
	enc := json.NewEncoder(w)
	for _, e := range out {
		if err := enc.Encode(e); err != nil {
			_ = f.Close()
			return err
		}
	}
	if err := w.Flush(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// distanceKm is the great-circle distance between two points, in km.
func distanceKm(lat1, lon1, lat2, lon2 float64) float64 {
	rad := math.Pi / 180
	dLat, dLon := (lat2-lat1)*rad, (lon2-lon1)*rad
	a := math.Sin(dLat/2)*math.Sin(dLat/2) + math.Cos(lat1*rad)*math.Cos(lat2*rad)*math.Sin(dLon/2)*math.Sin(dLon/2)
	return 6371 * 2 * math.Atan2(math.Sqrt(a), math.Sqrt(1-a))
}

// returning gives the day's visitors a person each, as a site that
// remembers visitors does (ADR 0122), and writes the visits 600 earlier
// people made over the 8 weeks before: a first visit, then each later day
// with a chance that fades, for the Users and Retention views. A fifth of
// the day's visitors are earlier people back. Its own random source keeps
// the day's visits as they were.
func returning(at visitsFor, visitors []uint64, day []analytics.Event, end int64) []analytics.Event {
	r := rand.New(rand.NewPCG(8, 8))
	const dayMs = 24 * 3600 * 1000
	const earlier = 600
	person := make(map[uint64]uint64, len(visitors))
	for i, v := range visitors {
		person[v] = uint64(len(visitors)) + 1 + uint64(i)
		if r.Float64() < 0.2 {
			person[v] = 1 + r.Uint64N(earlier)
		}
	}
	for i := range day {
		day[i].Person = person[day[i].Visitor]
	}
	var out []analytics.Event
	for i := range earlier {
		ref, pl, ag := pick(r, referrers), pick(r, places), pick(r, agents)
		first := 1 + r.IntN(56)
		for d := first; d >= 1; d-- {
			if d != first && r.Float64() > 0.06+0.3/float64(first-d+1) {
				continue
			}
			t := end - int64(d)*dayMs + r.Int64N(dayMs)
			for k := range 1 + r.IntN(3) {
				out = append(out, analytics.Event{
					Time: t + int64(k)*40_000, Site: at.Site, Service: at.Service, Release: at.Release, Hostname: at.Host,
					Kind: analytics.KindPageview, Path: pick(r, paths), Visitor: uint64(i)<<20 | uint64(d), Person: uint64(i) + 1,
					Browser: ag.browser, OS: ag.os, Device: ag.device, Language: "en",
					Country: pl.country, Region: pl.region, City: pl.city, Lat: pl.lat, Lon: pl.lon, Channel: ref.channel, Referrer: ref.host,
				})
			}
		}
	}
	return out
}
